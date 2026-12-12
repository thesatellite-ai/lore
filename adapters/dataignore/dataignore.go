// Package dataignore answers "does git ignore lore's row files here?" for
// every caller that needs it: the git wiring's re-include step and `lore
// sync`'s refusal (wire/host/dataignore.go) and the [sync] section of `lore
// doctor` (wire/hostbase_doctor_sync.go). It sits below both (wire/host
// imports wire, so neither can hold it for the other).
//
// The answer comes from lore's own files only: one probe path per kind of
// file lore commits under .lore/data, asked of `git check-ignore`. It is
// never "git lists some ignored entry under .lore/data": operating systems
// drop clutter there (.DS_Store, ._name, Thumbs.db) and a global
// core.excludesFile commonly ignores it, which says nothing about lore data
// (the false "gitignored" doctor warning found on macOS).
package dataignore

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/schema"
)

// DataRel is the committed data folder, relative to the project root.
const DataRel = rowfs.LoreDir + "/" + rowfs.DataDir

// OSJunkPatterns are the operating-system clutter names (rowfs.OSJunkPatterns,
// the one list). The git wiring writes them, in this order, as ignore lines
// after its re-include block, so changing the list changes that block.
var OSJunkPatterns = rowfs.OSJunkPatterns

// IsOSJunk reports whether a file's base name is operating-system clutter (rowfs.IsOSJunk).
func IsOSJunk(name string) bool { return rowfs.IsOSJunk(name) }

// IsRowFile reports whether rel (a slash path) has the shape of a file lore
// commits under .lore/data: a .json file that is not OS clutter (an
// AppleDouble "._x.json" is clutter).
func IsRowFile(rel string) bool {
	return strings.HasSuffix(rel, rowfs.RowFileExt) && !IsOSJunk(rel)
}

// checkIgnoreNone is `git check-ignore`'s exit status when no path given
// is ignored (0 = some are, 128 = a fatal error).
const checkIgnoreNone = 1

// checkIgnoreFatal is `git check-ignore`'s exit status on a fatal error,
// such as a folder with no git repository around it.
const checkIgnoreFatal = 128

// inWorkTree reports whether root is inside a git work tree. It runs only
// after check-ignore failed, so a normal answer costs no second git process.
func inWorkTree(ctx context.Context, root string) bool {
	out, err := (gitref.Exec{}).Run(ctx, gitref.Invocation{Dir: root, Args: []string{"rev-parse", "--is-inside-work-tree"}})
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// probeStem is the file name stem used inside table folders: not a valid
// row id, so a stray file by that name is skipped, never read.
const probeStem = "sample"

// Probes are the paths, relative to the project root, of one file of every
// kind lore commits under .lore/data.
func Probes() []string {
	out := []string{path.Join(DataRel, rowfs.MetaFileName), path.Join(DataRel, rowfs.PurgedFileName)}
	for _, t := range schema.Builtin() {
		if !t.Synced || t.MachineLocal {
			continue
		}
		out = append(out, path.Join(DataRel, t.Name.String(), probeStem+rowfs.RowFileExt))
	}
	return out
}

// Shown is how a report names an ignored probe path: a probe row file
// (made-up name) as its table's files ("<dir>/*.json"), any other path as
// it is.
func Shown(p string) string {
	if path.Base(p) == probeStem+rowfs.RowFileExt {
		return path.Dir(p) + "/*" + rowfs.RowFileExt
	}
	return p
}

// Ignored maps each path git ignores in root to the rule responsible
// ("<source>:<line>:<pattern>"). paths are relative to root; nil asks the
// Probes. A path matched only by a negation is not ignored.
func Ignored(ctx context.Context, root string, paths []string) (map[string]string, error) {
	if paths == nil {
		paths = Probes()
	}
	if len(paths) == 0 {
		return nil, nil
	}
	out, err := (gitref.Exec{}).Run(ctx, gitref.Invocation{Dir: root,
		Args:  []string{"check-ignore", "-v", "--no-index", "--stdin", "-z"},
		Stdin: []byte(strings.Join(paths, "\x00") + "\x00")})
	if code, ok := gitref.ExitCode(err); ok && code == checkIgnoreNone {
		return nil, nil
	}
	if code, ok := gitref.ExitCode(err); ok && code == checkIgnoreFatal && !inWorkTree(ctx, root) {
		return nil, nil // devco:D-876: no repository, so no ignore rule applies
	}
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git check-ignore", err)
	}
	// -z -v: <source> NUL <linenum> NUL <pattern> NUL <pathname> NUL ...
	f := bytes.Split(out, []byte{0})
	res := map[string]string{}
	for i := 0; i+3 < len(f); i += 4 {
		pattern := string(f[i+2])
		if strings.HasPrefix(pattern, "!") {
			continue // matched by a negation: not ignored
		}
		res[string(f[i+3])] = string(f[i]) + ":" + string(f[i+1]) + ":" + pattern
	}
	return res, nil
}

// tmpPrefix starts rowfs's in-flight tmp file names (a write killed
// mid-way leaves one until the next locked write sweeps it): never a row,
// and kept out of git by lore's own DataTmpLine rule.
const tmpPrefix = ".tmp-"

// RowFiles lists the lore files that exist under root's data folder
// (dataRel, a slash path relative to root), as slash paths relative to
// root, sorted. A root without that folder has none: its rows live
// elsewhere (a repo linked to a store keeps only .lore/stores.yaml), so
// there is nothing of its own git could leave out (devco:D-1081).
func RowFiles(root, dataRel string) ([]string, error) {
	base := filepath.Join(root, filepath.FromSlash(dataRel))
	if fi, err := os.Stat(base); err != nil || !fi.IsDir() {
		return nil, nil
	}
	var out []string
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), tmpPrefix) {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		if rel = filepath.ToSlash(rel); IsRowFile(rel) {
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "list "+dataRel, err)
	}
	sort.Strings(out)
	return out, nil
}

// LinkedFunc reports whether the repo at hand is linked to a store folder
// (an org link names it): every row it writes with no --to goes to that
// folder, so its own .lore/data is not where its rows live. nil reads as
// not linked.
type LinkedFunc func(ctx context.Context) bool

// IgnoredRowFiles is the one answer to "does git leave out lore files this
// repo must commit?" (devco:D-1081, D-1083): each lore file that exists
// under root's data folder and git ignores, mapped to the rule responsible
// ("<source>:<line>:<pattern>"). `lore sync`'s refusal, the git wiring a
// write or a hook runs, and a read's warning all ask it, so they never
// disagree, and what they name is always a real file.
//
// Only a repo whose rows live in its own data folder can lose rows to an
// ignore rule. A repo with no data folder has none to lose; neither has a
// repo linked to a store (linked): its rows go to the store, which `lore
// sync` exchanges, and what its ignored .lore/data still holds (the
// _meta.json `lore init` wrote, lore's bookkeeping rows, tombstones and
// 0.1.17 entity_tags links left by moves) is never what teammates read.
// Why: v0.1.90 counted those files in a linked repo that had kept rows of
// its own before the link, so `lore sync` refused there and pushed not
// even the store (issue #271, reopened). linked is asked only when git
// ignores some file, so an ordinary repo never resolves its link here.
func IgnoredRowFiles(ctx context.Context, root, dataRel string, linked LinkedFunc) (map[string]string, error) {
	files, err := RowFiles(root, dataRel)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	hit, err := Ignored(ctx, root, files)
	if err != nil || len(hit) == 0 {
		return nil, err
	}
	if IsLinked(ctx, linked) {
		return nil, nil
	}
	return hit, nil
}

// IsLinked asks linked (nil: not linked). The one place a nil LinkedFunc
// is read, for IgnoredRowFiles and the probe check of the git wiring.
func IsLinked(ctx context.Context, linked LinkedFunc) bool {
	return linked != nil && linked(ctx)
}
