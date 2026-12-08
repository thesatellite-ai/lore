package wire

// leak_addedlines.go — the commit and push leak checks read only what a
// commit adds (devco:D-720 commit, devco:D-728 push). The check used to read every staged file whole, so any
// change to an already-committed CLAUDE.md in a client repo was refused:
// its old hand-written text matched notes that had since moved into the
// store, though the commit added none of it.
//
//	staged files (stagedFiles) ─▶ git diff --cached -U0 against the same
//	   history bases ─▶ per file, the line numbers the commit adds (none
//	   for a file whose hunks only remove lines, a mode-only change or a
//	   pure rename: issue #156)
//	─▶ addedLinesOnly: every other line blanked (line numbers kept, so a
//	   finding still names file:line); lore's own files (.lore/…) and any
//	   file the diff does not describe (binary, quoted path) stay whole
//	─▶ LeakCheckDocs (F16) over the narrowed docs
//
//	pre-push: the commits the push sends (wire/host live_prepush.go)
//	   ─▶ git diff-tree --stdin -U0 per commit and parent ─▶ PushAddedLines
//	   (per blob id) ─▶ per doc set, path → lines ─▶ WithAddedLines ─▶
//	   LeakCheckDocs narrows with the same addedLinesOnly
//
// The secret check still reads the whole staged file: it has its own
// history rule (hooksecrets_history.go) and must see a value split across
// an old and a new line.

import (
	"context"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/errs"
)

// stagedAddedLines is, per staged path, the 1-based line numbers of the
// staged file the commit adds or changes, against the same history bases
// stagedFiles reads (an amend counts the lines of the commit it
// replaces). A path missing from the map was not described by the diff.
func stagedAddedLines(ctx context.Context, root string) (map[string]map[int]bool, error) {
	ch, err := stagedChanges(ctx, root)
	return ch.added, err
}

// lineChanges is what a commit's diff says of each path: the lines it adds
// (stagedAddedLines) and, per added line, the text each base's hunk
// replaced there (WithReplacedLines; "" for a line the hunk only adds).
type lineChanges struct {
	added map[string]map[int]bool
	was   map[string]map[int][]string
}

// stagedChanges is stagedAddedLines with the replaced text of each added
// line, read from the same `git diff --cached -U0` per history base (no
// extra git process).
func stagedChanges(ctx context.Context, root string) (lineChanges, error) {
	top := gitTop(ctx, root)
	if top == "" {
		return lineChanges{}, nil
	}
	env := hookIndexEnv(top)
	against := historyBases(ctx, top)
	if len(against) == 0 || (len(against) == 1 && against[0] == "HEAD") {
		against = []string{""}
	}
	added := map[string]map[int]bool{}
	was := map[string]map[int][]string{}
	for _, base := range against {
		args := []string{"-c", "core.quotePath=false", "diff", "--cached", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--find-renames", "--diff-filter=ACMR"}
		if base != "" {
			args = append(args, base)
		}
		out, err := gitRun{dir: top, env: env, args: args}.output(ctx)
		if err != nil {
			return lineChanges{}, errs.Wrap(errs.Internal, "list the lines the commit adds", err)
		}
		for _, f := range parseAddedFiles(string(out)) {
			addLines(added, f.path, f.lines)
			addWas(was, f.path, f.lines, f.was)
		}
	}
	return lineChanges{added: added, was: was}, nil
}

// addWas appends, for each of lines, the text its hunk replaced (from
// was; "" when the hunk only adds) to m[key].
func addWas(m map[string]map[int][]string, key string, lines map[int]bool, was map[int]string) {
	if len(lines) == 0 {
		return
	}
	if m[key] == nil {
		m[key] = map[int][]string{}
	}
	for n := range lines {
		m[key][n] = append(m[key][n], was[n])
	}
}

// parseAddedLines reads a `git diff -U0` patch: per new-side path (the
// "+++ b/<path>" line), the line numbers of its "@@ … +start[,count] @@"
// hunks. A file whose hunks only remove lines, a mode-only change and a
// pure rename are in the map with no lines (they add nothing); a file the
// diff does not describe line by line (binary, quoted path) is left out,
// so its staged content stays whole.
func parseAddedLines(patch string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	for _, f := range parseAddedFiles(patch) {
		addLines(out, f.path, f.lines)
	}
	return out
}

// addedFile is one file of a `git diff -U0` patch: its new-side path, its
// new blob id (the "index <old>..<new>" line; abbreviated unless the diff
// ran with --full-index, empty when the diff names none) and the new-side
// line numbers its hunks add (empty when it adds nothing).
type addedFile struct {
	path, blob string
	lines      map[int]bool
	// was is, per added line, the old lines its hunk removed, joined by
	// "\n" ("" for a hunk that only adds): what the line replaced (#268).
	was map[int]string
}

// parseAddedFiles is the one hunk reader of both leak hooks: the commit
// check keys its result by path (parseAddedLines), the push check by blob
// id (PushAddedLines). A file is in the result when the diff says what it
// adds: its "@@" hunks (none of them may add a line: a delete-only file
// adds nothing, issue #156), or a header that changes no line (a mode-only
// change, a rename with 100% similarity). A file the diff does not
// describe (binary, a quoted path, no hunk) is left out, and the caller
// reads it whole (fails closed).
func parseAddedFiles(patch string) []addedFile {
	var out []addedFile
	var cur *addedFile
	blob, header, gitLine := "", "", ""
	plus, binary, hunk := false, false, false
	// the hunk being read: its old and new lines still to come, the old
	// lines it removed so far and the new line numbers it adds (#268)
	oldLeft, newLeft := 0, 0
	var removed []string
	var hunkNew []int
	endHunk := func() {
		if cur != nil && len(hunkNew) > 0 {
			if cur.was == nil {
				cur.was = map[int]string{}
			}
			for _, n := range hunkNew {
				cur.was[n] = strings.Join(removed, "\n")
			}
		}
		oldLeft, newLeft, removed, hunkNew = 0, 0, nil, nil
	}
	// flush ends one "diff --git" section: a file with no "+++" line and
	// no binary marker whose header names its path adds nothing.
	flush := func() {
		endHunk()
		if !plus && !binary && header != "" {
			out = append(out, addedFile{path: header, blob: blob, lines: map[int]bool{}})
		}
		if cur != nil && !hunk {
			out = out[:len(out)-1] // a "+++" with no hunk: not described, kept whole
		}
		cur, blob, header, gitLine = nil, "", "", ""
		plus, binary, hunk = false, false, false
	}
	for _, ln := range strings.Split(patch, "\n") {
		if oldLeft > 0 || newLeft > 0 {
			// a hunk's content line: never a header, whatever follows its
			// first character ("-old", "+new", "\\ No newline at end of file")
			switch {
			case strings.HasPrefix(ln, "-") && oldLeft > 0:
				removed = append(removed, ln[1:])
				oldLeft--
			case strings.HasPrefix(ln, "+") && newLeft > 0:
				newLeft--
			case strings.HasPrefix(ln, "\\"):
			default:
				endHunk() // a hunk shorter than its header: read the line as usual
			}
			if oldLeft > 0 || newLeft > 0 {
				continue
			}
			if len(hunkNew) > 0 || removed != nil {
				endHunk()
				continue
			}
		}
		switch {
		case strings.HasPrefix(ln, "diff --git "):
			flush()
			gitLine = ln
		case strings.HasPrefix(ln, "index "):
			if f := strings.Fields(ln); len(f) > 1 {
				_, blob, _ = strings.Cut(f[1], "..")
			}
		case strings.HasPrefix(ln, "new mode "):
			header = modeOnlyPath(gitLine)
		case strings.HasPrefix(ln, "rename to "):
			if p := strings.TrimPrefix(ln, "rename to "); !strings.HasPrefix(p, `"`) {
				header = p
			}
		case strings.HasPrefix(ln, "Binary files ") || ln == "GIT binary patch":
			binary = true
		case strings.HasPrefix(ln, "+++ "):
			plus, cur = true, nil
			if p, ok := strings.CutPrefix(ln, "+++ b/"); ok {
				out = append(out, addedFile{path: p, blob: blob, lines: map[int]bool{}})
				cur = &out[len(out)-1]
			}
		case cur != nil && strings.HasPrefix(ln, "@@ "):
			start, count, ok := hunkNewRange(ln)
			if !ok {
				continue
			}
			endHunk()
			hunk = true
			for n := start; n < start+count; n++ {
				cur.lines[n] = true
				hunkNew = append(hunkNew, n)
			}
			oldLeft, newLeft = hunkOldCount(ln), count
		}
	}
	flush()
	return out
}

// modeOnlyPath is the path of a "diff --git a/<p> b/<p>" header line,
// or "" when it cannot be read for sure (a quoted path, or old and new
// paths that differ).
func modeOnlyPath(gitLine string) string {
	h := strings.TrimPrefix(gitLine, "diff --git ")
	if len(h) < 5 || (len(h)-5)%2 != 0 || !strings.HasPrefix(h, "a/") {
		return ""
	}
	p := h[2 : 2+(len(h)-5)/2]
	if h != "a/"+p+" b/"+p {
		return ""
	}
	return p
}

// addLines merges lines into m[key].
func addLines(m map[string]map[int]bool, key string, lines map[int]bool) {
	if m[key] == nil {
		m[key] = map[int]bool{}
	}
	for n := range lines {
		m[key][n] = true
	}
}

// PushAddedLines reads the output of
//
//	git rev-list --parents <what the push sends> |
//	git diff-tree --stdin -p -U0 --full-index -m --root -r --find-renames --diff-filter=ACMR
//
// (parents: each pushed commit's parent count) and returns, per new blob
// id, the line numbers the pushed commits add to it (devco:D-728: the
// pre-push F16 check read every pushed file version whole, so a push was
// refused for lines committed and pushed long ago). diff-tree prints the
// commit id on a line of its own before each parent's diff. A merge adds
// only the lines that are new against every parent (a line one parent
// already had is checked in that parent's own commits, when the push
// sends them). A blob whose pushed diffs only remove lines is in the
// result with no lines (issue #156). A blob no pushed commit's diff
// describes is missing from the result, so the caller keeps it whole
// (fails closed). A mode-only change or a pure rename names no new blob:
// its blob is the parent's, which the remote already has.
func PushAddedLines(patch string, parents map[string]int) map[string]map[int]bool {
	return PushChanges(patch, parents).Added
}

// PushLines is what the commits of a push change, per new blob id: the
// lines they add (PushAddedLines) and, per added line, the text each
// pushed commit's hunk replaced there against each parent ("" for a line
// the hunk only adds; #268, WithReplacedLines).
type PushLines struct {
	Added map[string]map[int]bool
	Was   map[string]map[int][]string
}

// PushChanges is PushAddedLines with the replaced text of every added
// line, from the same patch.
func PushChanges(patch string, parents map[string]int) PushLines {
	type section struct {
		commit string
		body   strings.Builder
	}
	var secs []*section
	for _, ln := range strings.Split(patch, "\n") {
		if _, ok := parents[ln]; ok {
			secs = append(secs, &section{commit: ln})
			continue
		}
		if len(secs) > 0 {
			secs[len(secs)-1].body.WriteString(ln + "\n")
		}
	}
	// per commit: per blob, each parent's diff that adds it
	perCommit := map[string]map[string][]addedFile{}
	for _, sec := range secs {
		if perCommit[sec.commit] == nil {
			perCommit[sec.commit] = map[string][]addedFile{}
		}
		for _, f := range parseAddedFiles(sec.body.String()) {
			if f.blob == "" {
				continue // no new blob (mode-only, pure rename)
			}
			perCommit[sec.commit][f.blob] = append(perCommit[sec.commit][f.blob], f)
		}
	}
	out := PushLines{Added: map[string]map[int]bool{}, Was: map[string]map[int][]string{}}
	for commit, blobs := range perCommit {
		need := max(parents[commit], 1)
		for blob, sets := range blobs {
			if len(sets) < need {
				addLines(out.Added, blob, nil) // unchanged against a parent: known, adds nothing
				continue
			}
			lines := map[int]bool{}
			for n := range sets[0].lines {
				every := true
				for _, s := range sets[1:] {
					every = every && s.lines[n]
				}
				if every {
					lines[n] = true
				}
			}
			addLines(out.Added, blob, lines)
			for _, s := range sets {
				addWas(out.Was, blob, lines, s.was)
			}
		}
	}
	return out
}

// addedLinesKey carries the lines a pushed doc set adds (WithAddedLines).
type addedLinesKey struct{}

// WithAddedLines returns ctx whose F16 check (LeakCheckDocsExplain) reads
// only the given lines of each path (path → 1-based line numbers); a path
// missing from lines is read whole. The pre-push hook sets it per doc set
// (devco:D-728); the secret check never reads it and sees whole files.
func WithAddedLines(ctx context.Context, lines map[string]map[int]bool) context.Context {
	return context.WithValue(ctx, addedLinesKey{}, lines)
}

// replacedLinesKey carries WithReplacedLines' map.
type replacedLinesKey struct{}

// WithReplacedLines returns ctx whose F16 check knows, per path and added
// line, the text each diff's hunk replaced there ("" for a line a hunk
// only adds): a text finding in a file the remote already holds the
// passage in passes only when every such text held the passage, that is
// when the passage was on that line before the change (#268,
// splitKnownPassages). The commit hook sets it from its staged diff, the
// pre-push hook per doc set from the pushed commits' diffs.
func WithReplacedLines(ctx context.Context, was map[string]map[int][]string) context.Context {
	return context.WithValue(ctx, replacedLinesKey{}, was)
}

// replacedLinesOf is the map WithReplacedLines set (nil when none).
func replacedLinesOf(ctx context.Context) map[string]map[int][]string {
	m, _ := ctx.Value(replacedLinesKey{}).(map[string]map[int][]string)
	return m
}

// AddedLinesOnly is docs narrowed to the lines WithAddedLines set on ctx
// (every other line blanked, line numbers kept), or docs unchanged when
// ctx carries none. F16 reads docs through it (LeakCheckDocsExplain).
func AddedLinesOnly(ctx context.Context, docs map[string][]byte) map[string][]byte {
	if added := addedLinesOf(ctx); added != nil {
		return addedLinesOnly(docs, added)
	}
	return docs
}

// addedLinesOf is the lines WithAddedLines set (nil when none).
func addedLinesOf(ctx context.Context) map[string]map[int]bool {
	m, _ := ctx.Value(addedLinesKey{}).(map[string]map[int]bool)
	return m
}

// hunkNewRange is the new-side start and count of a hunk header
// "@@ -a[,b] +c[,d] @@" (d defaults to 1; 0 means the hunk only removes).
func hunkNewRange(h string) (start, count int, ok bool) {
	fields := strings.Fields(h)
	if len(fields) < 3 || !strings.HasPrefix(fields[2], "+") {
		return 0, 0, false
	}
	s, c, hasCount := strings.Cut(strings.TrimPrefix(fields[2], "+"), ",")
	start, err := strconv.Atoi(s)
	if err != nil {
		return 0, 0, false
	}
	count = 1
	if hasCount {
		if count, err = strconv.Atoi(c); err != nil {
			return 0, 0, false
		}
	}
	return start, count, true
}

// hunkOldCount is the old line count of a "@@ -a[,b] +c[,d] @@" header
// (0 when it does not parse: the hunk's removed lines are then not read,
// and its added lines replaced nothing).
func hunkOldCount(h string) int {
	fields := strings.Fields(h)
	if len(fields) < 2 || !strings.HasPrefix(fields[1], "-") {
		return 0
	}
	_, c, hasCount := strings.Cut(strings.TrimPrefix(fields[1], "-"), ",")
	if !hasCount {
		return 1
	}
	n, err := strconv.Atoi(c)
	if err != nil {
		return 0
	}
	return n
}

// addedLinesOnly is docs with every line the commit does not add blanked
// (an empty line in its place, so line numbers stay true). lore's own
// files (.lore/…: row files, _meta.json, which the rules read as whole
// JSON documents), the commit message and paths the diff did not describe
// are kept whole: the check fails closed.
func addedLinesOnly(docs map[string][]byte, added map[string]map[int]bool) map[string][]byte {
	if added == nil {
		return docs
	}
	out := make(map[string][]byte, len(docs))
	for p, b := range docs {
		lines, ok := added[p]
		if !ok || p == checkWhereCommitMsg || loreOwnPath(p) {
			out[p] = b
			continue
		}
		src := strings.Split(string(b), "\n")
		for i := range src {
			if !lines[i+1] {
				src[i] = ""
			}
		}
		out[p] = []byte(strings.Join(src, "\n"))
	}
	return out
}

// loreOwnPath reports whether p is inside a .lore folder (any project
// folder of a monorepo).
func loreOwnPath(p string) bool {
	return strings.HasPrefix(p, rowfs.LoreDir+"/") || strings.Contains(p, "/"+rowfs.LoreDir+"/")
}
