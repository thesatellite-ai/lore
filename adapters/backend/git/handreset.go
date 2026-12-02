package git

// handreset.go — what a hand `git reset` leaves in a store clone's working
// tree is not a hand edit (bug hunt H-322, devco:D-1059).
//
// A mixed or soft `git reset <commit>` moves HEAD and leaves every file as
// it was. For each path the other side changed between the old and the new
// HEAD the working tree then holds the old state: a row the remote added
// is "missing", a row it edited is "modified" back, a row it deleted is
// "new". The pick-up took those as a person's deletes, edits and adds,
// moved teammates' rows to the trash and pushed that.
//
//	SettleHandReset (the pick-up, under the store lock)
//	   ─▶ newest line of the HEAD reflog that moved HEAD
//	        "reset: moving to …"  ─▶ from = the commit HEAD was moved off
//	        anything else (a commit, a pull, lore's own reset, which
//	        is marked "lore reset", lore's settled mark) ─▶ nothing
//	   ─▶ per changed path: its state in the working tree, at from, at the
//	      merge base of from and HEAD, and at HEAD
//	        working tree = from = merge base, and HEAD differs
//	           ─▶ the difference is the other side's change, never made by
//	              hand here: take HEAD's state (file put back, or removed)
//	        anything else ─▶ left for the pick-up (a real hand edit, or a
//	              change of this clone's own lost commits)
//	   ─▶ a "lore: hand reset settled" line in the HEAD reflog, so the same
//	      reset is never looked at twice
//
// The decision is taken from evidence (three commits and the file), never
// from a file being absent.

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
)

const (
	// handResetSubject starts git's reflog subject of a `git reset <commit>`.
	handResetSubject = "reset: moving to "
	// handResetSettled starts the reflog subject SettleHandReset leaves.
	handResetSettled = "lore: hand reset settled"
	// handResetChunk is how many paths one git call of the settle names.
	handResetChunk = 200
)

// ownResetEnv is the environment of every `git reset <commit>` lore runs
// itself in a clone: its reflog line then reads "lore reset: updating HEAD",
// never "reset: moving to …", so lore's own move of a clone (a sync, a
// shared branch, an undo) is not taken for a reset made by hand.
var ownResetEnv = []string{"GIT_REFLOG_ACTION=lore reset"}

// HandReset is what SettleHandReset did about a hand reset.
type HandReset struct {
	// From and To are the commit HEAD was moved off and the one it is on.
	From, To string
	// Restored are the files put back as To holds them (slash paths
	// relative to the checkout top), Removed the leftover files of rows To
	// no longer holds.
	Restored, Removed []string
}

// Found reports whether a hand reset was found and looked at.
func (r HandReset) Found() bool { return r.From != "" }

// SettleHandReset looks for a hand `git reset` that moved HEAD and puts
// back what it left behind in the working tree (see the file comment).
// Why: such leftovers are not hand edits, and picking them up deleted and
// reverted other people's rows. The caller holds the store lock. A clone
// with no such reset is answered from the reflog file alone.
func (b *Backend) SettleHandReset(ctx context.Context) (HandReset, error) {
	if b.mode != modeClone {
		return HandReset{}, nil
	}
	from := b.handResetFrom(ctx)
	if from == "" {
		return HandReset{}, nil
	}
	head, err := b.head(ctx)
	if err != nil || head == "" || head == from {
		return HandReset{}, err
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"cat-file", "-e", from + "^{commit}"}}); err != nil {
		return HandReset{}, nil // the old commit is gone: nothing to compare with
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"-c", "core.quotePath=false", "status", "--porcelain", "-z", "--untracked-files=all", "--no-renames"}})
	if err != nil {
		return HandReset{}, errs.Wrap(errs.Internal, "git: read the changed files of "+b.work, err)
	}
	var paths []string
	for _, f := range splitZ(out) {
		if len(f) < len("XY ")+1 || f[:2] == "!!" || strings.HasSuffix(f[3:], "/") || strings.ContainsAny(f[3:], "\n") {
			continue
		}
		paths = append(paths, f[3:])
	}
	res := HandReset{From: from, To: head}
	if len(paths) == 0 {
		return res, nil
	}
	base := from
	if mb, merr := b.git.run(ctx, call{dir: b.work, args: []string{"merge-base", from, head}}); merr == nil && trimmed(mb) != "" {
		base = trimmed(mb)
	} else {
		base = "" // unrelated histories: only a file missing on both sides is judged
	}
	atFrom, err := b.treeBlobs(ctx, from)
	if err != nil {
		return HandReset{}, err
	}
	atHead, err := b.treeBlobs(ctx, head)
	if err != nil {
		return HandReset{}, err
	}
	atBase := atFrom
	if base != "" && base != from {
		if atBase, err = b.treeBlobs(ctx, base); err != nil {
			return HandReset{}, err
		}
	}
	inTree, err := b.workBlobs(ctx, paths)
	if err != nil {
		return HandReset{}, err
	}
	for _, p := range paths {
		was, now := atFrom[p], atHead[p]
		if inTree[p] != was || was == now {
			continue // changed by hand since the old commit, or nothing to take
		}
		if base == "" && was != "" {
			continue
		}
		if base != "" && atBase[p] != was {
			continue // this clone's own lost commits changed it: the pick-up's
		}
		if now == "" {
			res.Removed = append(res.Removed, p)
		} else {
			res.Restored = append(res.Restored, p)
		}
	}
	for _, chunk := range chunks(res.Restored, handResetChunk) {
		if _, err := b.git.run(ctx, call{dir: b.work, args: append([]string{"checkout", "--quiet", head, "--"}, chunk...)}); err != nil {
			return HandReset{}, errs.Wrap(errs.Internal, "git: put back the files a hand reset left behind in "+b.work, err)
		}
	}
	for _, chunk := range chunks(res.Removed, handResetChunk) {
		// a soft reset keeps them staged: out of the index first
		if _, err := b.git.run(ctx, call{dir: b.work, args: append([]string{"rm", "--quiet", "--cached", "--ignore-unmatch", "--"}, chunk...)}); err != nil {
			return HandReset{}, errs.Wrap(errs.Internal, "git: unstage the files a hand reset left behind in "+b.work, err)
		}
		for _, p := range chunk {
			abs := filepath.Join(b.work, filepath.FromSlash(p))
			if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return HandReset{}, errs.FileIO("remove", abs, err)
			}
		}
	}
	// the mark: the same reset is never judged again, so a file deleted by
	// hand after this is a hand delete
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"update-ref", "-m", handResetSettled + " (from " + from + ")", "HEAD", head}}); err != nil {
		return HandReset{}, errs.Wrap(errs.Internal, "git: mark the hand reset settled in "+b.work, err)
	}
	return res, nil
}

// handResetFrom is the commit a hand `git reset` moved HEAD off, read from
// the newest line of the HEAD reflog that is neither lore's unstage nor
// another no-move line; "" when that line is no reset, when the reset is
// settled already, or when there is no reflog.
func (b *Backend) handResetFrom(ctx context.Context) string {
	gd := b.gitDirOf(ctx, b.work)
	if gd == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(gd, "logs", "HEAD"))
	if err != nil {
		return ""
	}
	lines := bytes.Split(bytes.TrimRight(raw, "\n"), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		meta, subject, _ := strings.Cut(string(lines[i]), "\t")
		f := strings.Fields(meta)
		if len(f) < 2 {
			return ""
		}
		switch {
		case strings.HasPrefix(subject, handResetSettled):
			return ""
		case f[0] == f[1]:
			continue // HEAD did not move (git reset with no commit, lore's unstage)
		case strings.HasPrefix(subject, handResetSubject):
			return f[0]
		default:
			return ""
		}
	}
	return ""
}

// treeBlobs maps every file of commit to its blob id.
func (b *Backend) treeBlobs(ctx context.Context, commit string) (map[string]string, error) {
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"-c", "core.quotePath=false", "ls-tree", "-r", "-z", commit}})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: list the files of commit "+commit, err)
	}
	blobs := map[string]string{}
	for _, e := range splitZ(out) {
		meta, p, ok := strings.Cut(e, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			continue
		}
		blobs[p] = f[2]
	}
	return blobs, nil
}

// workBlobs maps each of paths that is a file in the working tree to the
// blob id git would store for it (its filters applied); a missing path
// has no entry.
func (b *Backend) workBlobs(ctx context.Context, paths []string) (map[string]string, error) {
	var there []string
	for _, p := range paths {
		if st, err := os.Lstat(filepath.Join(b.work, filepath.FromSlash(p))); err == nil && st.Mode().IsRegular() {
			there = append(there, p)
		}
	}
	blobs := map[string]string{}
	if len(there) == 0 {
		return blobs, nil
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"hash-object", "--stdin-paths"}, stdin: []byte(strings.Join(there, "\n") + "\n")})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: hash the changed files of "+b.work, err)
	}
	oids := strings.Fields(string(out))
	if len(oids) != len(there) {
		return nil, errs.New(errs.Internal, "git: hash the changed files of "+b.work+": got "+strconv.Itoa(len(oids))+" ids for "+strconv.Itoa(len(there))+" files")
	}
	for i, p := range there {
		blobs[p] = oids[i]
	}
	return blobs, nil
}

// chunks cuts list into runs of at most n.
func chunks(list []string, n int) [][]string {
	var out [][]string
	for len(list) > n {
		out, list = append(out, list[:n]), list[n:]
	}
	if len(list) > 0 {
		out = append(out, list)
	}
	return out
}
