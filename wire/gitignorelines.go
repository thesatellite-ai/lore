package wire

// gitignorelines.go — lore's local files and the project's .gitignore
// (STORE_SERVER_SPEC 7.4). A writing command adds the lines a project's
// .gitignore lacks (wire/host GitignoreHook → EnsureGitignore); a read
// never edits that tracked file (owner report 2026-11-11: `lore task list`
// in a v0.1.17 repo rewrote .gitignore): it keeps the files out of git
// status through the clone's own .git/info/exclude (EnsureLocalExclude,
// on a write that may touch no tracked file); a read writes nothing in
// .git at all (C-8: a CI clone's read-only checks left info/exclude
// changed) and creates no file itself (the repo cache lives under the lore
// home): `lore doctor` names what is missing and the command that adds it.
//
//	MissingGitignoreLines: a line counts as listed when .gitignore holds
//	   it or a rule git shares with the team ignores it; this clone's
//	   .git/info/exclude does not count (it reaches nobody else)
//	   ; a private project (git ignores the whole .lore/, by any rule,
//	   info/exclude included) misses none (devco:D-856, gitignoreprivate.go)

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/gitfast"
)

// GitignoreLines are the lore paths every project's .gitignore lists: the
// v0.1.17 lore.db files (kept so both binaries write the same block), the
// machine-local state and backups, and the core's repo cache and lock.
var GitignoreLines = []string{
	".lore/lore.db",
	".lore/lore.db-shm",
	".lore/lore.db-wal",
	// restore/repair kept the replaced DB as lore.db.broken.<stamp>: a
	// whole database with private rows, never to be committed.
	".lore/lore.db.broken.*",
	".lore/state/",
	".lore/backups/",
	".lore/lore-cache.db",
	".lore/lore-cache.db-shm",
	".lore/lore-cache.db-wal",
	".lore/lock",
	// a write killed mid-way (an agent session stopped) leaves a
	// .tmp-<random> file beside the row it was writing until the next
	// locked write sweeps it: never a row, never to be committed by a
	// quick `git add -A`
	DataTmpLine,
}

// DataTmpLine ignores rowfs's in-flight tmp files anywhere under the
// committed data folder. A repo gets it only while it holds .lore/data
// (gitignoreOnlyWithData): a client repo without data has no such files.
const DataTmpLine = ".lore/data/**/.tmp-*"

// gitignoreOnlyWithData are the GitignoreLines that apply only to a repo
// that keeps its own rows (HoldsLoreData).
var gitignoreOnlyWithData = map[string]bool{DataTmpLine: true}

// gitignoreOnlyIfThere are the GitignoreLines a project's .gitignore only
// needs while the file is in the work tree (B4-7): the repo cache moved to
// the lore home, so this lore never makes .lore/lore-cache.db* (an older
// build's copy gets its line while it is there); the lock exists once a
// write ran here. Adding them to every .gitignore named files no command
// creates. .lore/lock stays on every list: each write here takes it, and
// the hook adds the lines before the write, so a line added only once the
// lock exists would leave it in git status after the first write.
var gitignoreOnlyIfThere = map[string]bool{
	".lore/lore-cache.db":     true,
	".lore/lore-cache.db-shm": true,
	".lore/lore-cache.db-wal": true,
}

// gitignoreFile is the project's ignore file the lines belong in.
const gitignoreFile = ".gitignore"

// localExcludePath is git's per-clone ignore file, asked of git (a
// worktree or a moved git dir keeps it elsewhere than .git/info).
const localExcludePath = "info/exclude"

// localExcludeHeader introduces the lines EnsureLocalExclude adds.
const localExcludeHeader = "\n# lore: local files a read kept out of git status; `lore doctor --fix` adds them to .gitignore\n"

// localExcludeMode is the mode of an exclude file lore creates (git's own
// files in .git are 0644).
const localExcludeMode = 0o644

// MissingGitignoreLines lists the GitignoreLines that root's .gitignore
// does not hold and no shared ignore rule covers (see the file comment);
// a gitignoreOnlyIfThere line only while its file is there.
// Any git failure counts the line as missing (the doctor finding then
// says so; adding a line twice is harmless).
func MissingGitignoreLines(ctx context.Context, root string) []string {
	lines, _ := missingGitignoreLines(ctx, root)
	return lines
}

// missingGitignoreLines is MissingGitignoreLines with, for each line it
// returns, whether git ignores it already through the clone's own
// info/exclude (an earlier read added it there).
func missingGitignoreLines(ctx context.Context, root string) ([]string, map[string]bool) {
	if LoreDirIgnored(ctx, root) {
		return nil, nil // devco:D-856: git ignores all of .lore/ here; a line would only change the tracked .gitignore
	}
	existing := ""
	// through an os.Root, as the append does: a .gitignore committed as a
	// link out of the repository is not followed
	if r, err := os.OpenRoot(root); err == nil {
		if b, rerr := r.ReadFile(gitignoreFile); rerr == nil {
			existing = string(b)
		}
		_ = r.Close() // read-only handle
	}
	var asked []string
	for _, line := range GitignoreLines {
		if gitignoreOnlyIfThere[line] && !localPathExists(root, line) {
			continue
		}
		if gitignoreOnlyWithData[line] && !HoldsLoreData(root) {
			continue
		}
		if !strings.Contains(existing, line) {
			asked = append(asked, line)
		}
	}
	sources := ignoreSources(ctx, root, asked)
	var out []string
	local := map[string]bool{}
	for _, line := range asked {
		source, ignored := sources[line]
		if ignored && !strings.HasSuffix(filepath.ToSlash(source), localExcludePath) {
			continue // a rule other than the clone's own info/exclude ignores it
		}
		out = append(out, line)
		local[line] = ignored
	}
	return out, local
}

// sharedIgnores reports whether a rule other than the clone's own
// info/exclude ignores path in root (a folder pattern is probed with a
// path inside it).
func sharedIgnores(ctx context.Context, root, path string) bool {
	source, ok := ignoreSources(ctx, root, []string{path})[path]
	return ok && !strings.HasSuffix(filepath.ToSlash(source), localExcludePath)
}

// ignoreProbe is the path check-ignore is asked about for a GitignoreLines
// entry: a folder pattern is probed with a path inside it (check-ignore
// needs one).
func ignoreProbe(line string) string {
	probe := strings.TrimSuffix(line, "/")
	if strings.HasSuffix(line, "/") {
		probe += "/x"
	}
	return probe
}

// ignoreSources is, for each GitignoreLines entry of lines git ignores in
// root, the file of the rule that ignores it, asked of git in ONE `git
// check-ignore -v -n --stdin` (devco:D-1128, bug hunt H-390: one call per
// line, twice, was ~15 git processes in every lore sync and render). A
// line git does not ignore is absent; when the one call fails each line
// is asked on its own, as before (any failure there: not ignored).
func ignoreSources(ctx context.Context, root string, lines []string) map[string]string {
	out := map[string]string{}
	if len(lines) == 0 {
		return out
	}
	var in strings.Builder
	for _, line := range lines {
		in.WriteString(ignoreProbe(line) + "\x00")
	}
	raw, err := gitRun{dir: root, args: []string{"check-ignore", "-v", "-n", "-z", "--stdin"}, stdin: []byte(in.String())}.output(ctx)
	if err == nil {
		// -z -v: source, line number, pattern and path, each NUL-ended;
		// a path no rule ignores (-n) has an empty source
		f := strings.Split(string(raw), "\x00")
		byProbe := map[string]string{}
		for i := 0; i+3 < len(f); i += 4 {
			if f[i] != "" {
				byProbe[f[i+3]] = f[i]
			}
		}
		for _, line := range lines {
			if source, ok := byProbe[ignoreProbe(line)]; ok {
				out[line] = source
			}
		}
		return out
	}
	var ee *gitfast.ExitError
	var xe *exec.ExitError
	if (errors.As(err, &ee) && ee.Code == 1) || (errors.As(err, &xe) && xe.ExitCode() == 1) {
		return out // exit 1: git ignores none of them
	}
	for _, line := range lines {
		o, lerr := gitRun{dir: root, args: []string{"check-ignore", "-v", "--", ignoreProbe(line)}}.output(ctx)
		if lerr != nil {
			continue // exit 1: not ignored
		}
		source, _, _ := strings.Cut(strings.TrimSpace(string(o)), ":")
		out[line] = source
	}
	return out
}

// EnsureLocalExclude appends to the clone's info/exclude every
// GitignoreLines entry git does not ignore yet, and returns them: a read
// keeps lore's cache and lock out of git status without editing the
// tracked .gitignore. Nothing missing: the file is not touched.
func EnsureLocalExclude(ctx context.Context, root string) ([]string, error) {
	return ensureLocalExclude(ctx, root)
}

// localPathExists reports whether a GitignoreLines entry names something
// on disk under root (a glob entry: any match; a folder entry: the folder).
func localPathExists(root, line string) bool {
	p := filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(line, "/")))
	if strings.ContainsAny(line, "*?[") {
		m, err := filepath.Glob(p)
		return err == nil && len(m) > 0
	}
	_, err := os.Lstat(p)
	return err == nil
}

// ensureLocalExclude is EnsureLocalExclude.
func ensureLocalExclude(ctx context.Context, root string) ([]string, error) {
	var add []string
	missing, local := missingGitignoreLines(ctx, root)
	for _, line := range missing {
		if local[line] {
			continue // already excluded here (an earlier read)
		}
		add = append(add, line)
	}
	if len(add) == 0 {
		return nil, nil
	}
	out, err := gitRun{dir: root, args: []string{"rev-parse", "--path-format=absolute", "--git-path", localExcludePath}}.output(ctx)
	if err != nil {
		return nil, err
	}
	path := filepath.Clean(strings.TrimSpace(string(out)))
	if err = os.MkdirAll(filepath.Dir(path), cacheDirMode); err != nil {
		return nil, err
	}
	cur, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var b strings.Builder
	if len(cur) > 0 && !strings.HasSuffix(string(cur), "\n") {
		b.WriteString("\n")
	}
	b.WriteString(localExcludeHeader)
	for _, line := range add {
		b.WriteString(line + "\n")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, localExcludeMode)
	if err != nil {
		return nil, err
	}
	_, werr := f.WriteString(b.String())
	return add, errors.Join(werr, f.Close())
}

// HoldsLoreData reports whether the project at root keeps rows of its own
// (its .lore/data folder, rowfs's layout). A repo without it (a client
// repo whose notes live in a store folder) gets no tracked file of its
// changed by lore: no .gitignore lines, no .gitattributes block (plain
// files sweep 3.8); lore's local files stay out of git status through
// .git/info/exclude.
func HoldsLoreData(root string) bool {
	fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(rowfs.LayoutRepo.DataPath(rowfs.FolderRoot))))
	return err == nil && fi.IsDir()
}
