package git

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
)

// authorityHold is why the push of tip must not run: the local commits
// (on tip, not on the remote branch's tracking tip) that made a change
// every reader of the store holds back (authority.go, Backend.Held), as
// one line naming the first held row, the commit, its author, the reason
// and the way out; "" when no local commit made a held change.
//
// Why (devco D-694): a member's hand-made commit the roster check holds
// back (a team change, an admin stint) was still pushed by their sync, so
// the remote's row file carried the change while every reader's lore held
// it back. Every push of the store branch (sync, its partial send, a
// layer's landing) asks this first and keeps such commits on this machine
// like the push hold of pushmodes.go. A commit undone later (git revert
// back to the accepted content) holds nothing, so the undo is the way out
// for the author; the change itself is an admin's to make through lore.
func (b *Backend) authorityHold(ctx context.Context, tip string) (string, error) {
	if b.mode != modeClone || tip == "" {
		return "", nil
	}
	a, err := b.authorityOf(ctx, tip)
	if err != nil {
		return "", err // fail closed: a check that cannot run never lets a push through
	}
	if a == nil || len(a.held) == 0 {
		return "", nil
	}
	remote, err := b.resolve(ctx, b.work, trackingRefNS+b.branch)
	if err != nil {
		return "", err
	}
	args := []string{"rev-list", "--parents", tip}
	if remote != "" {
		args = append(args, "--not", remote)
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: args})
	if err != nil {
		return "", errs.Wrap(errs.Internal, "git: list the local commits for the roster check", err)
	}
	var order []string // newest first: the order a revert undoes them in
	local := map[string]bool{}
	parents := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		if f := strings.Fields(line); len(f) > 0 {
			order, parents[f[0]], local[f[0]] = append(order, f[0]), f[1:], true
		}
	}
	var held []HeldChange
	commits := map[string]bool{}
	for _, h := range a.held {
		if local[h.Commit] {
			held = append(held, h)
			commits[h.Commit] = true
		}
	}
	if len(held) == 0 {
		return "", nil
	}
	sort.Slice(held, func(i, j int) bool { return held[i].Path < held[j].Path })
	first := held[0]
	undo := make([]string, 0, len(commits))
	for _, c := range order {
		if commits[c] && len(parents[c]) < 2 {
			undo = append(undo, c[:min(len(c), shortCommitLen)])
		}
	}
	line := first.Table + " " + first.ID + " (commit " + first.Short() + " by " + first.Author + "): " + first.Reason +
		"; " + strconv.Itoa(len(local)) + " local commit(s) kept on this machine, not pushed"
	// devco:D-1056: a held commit that holds rows of the remote (an older
	// lore's squash folded a merge into it) also holds the author's own
	// allowed rows, so a revert would drop those: the way out is the
	// repair, never the revert.
	swallowed, err := b.swallowedBy(ctx, tip, remote)
	if err != nil {
		return "", err
	}
	theirs := 0
	for c := range commits {
		theirs += swallowed[c]
	}
	if theirs > 0 {
		return line + " (that commit holds " + strconv.Itoa(theirs) + " file(s) that came from the store's remote, not from you: an older lore folded them into your commit when it merged, so the check reads their changes as yours." +
			" Your own rows are fine; do not undo the commit. Run: " + RepairCommand +
			", which makes your local commits again with only your own rows and sends them)", nil
	}
	return line + " (an admin makes that change with lore; to drop yours run: " + strings.Join(append(b.undoMerged(ctx, a, held, parents), revertOf(b.work, undo)...), " && ") + ", then lore sync)", nil
}

// revertOf is the command that undoes the plain commits undo in the clone
// at work, none when there are none.
func revertOf(work string, undo []string) []string {
	if len(undo) == 0 {
		return nil
	}
	return []string{"git -C " + work + " revert --no-edit " + strings.Join(undo, " ")}
}

// undoMerged are the commands that undo the held files of merge commits:
// each file put back to its accepted version. Never a revert of the merge
// (devco:D-1184): git refuses one without a parent, and with one it takes
// back every row of the line merged in.
func (b *Backend) undoMerged(ctx context.Context, a *authority, held []HeldChange, parents map[string][]string) []string {
	git := "git -C " + b.work + " "
	from := map[string][]string{} // blob source ─▶ paths
	var srcs, gone []string
	for _, h := range held {
		if len(parents[h.Commit]) < 2 {
			continue
		}
		want := a.trusted[h.Path]
		if want == "" || zeroBlob(want) {
			gone = append(gone, h.Path)
			continue
		}
		src := ""
		for i := range parents[h.Commit] {
			rev := h.Short() + "^" + strconv.Itoa(i+1)
			if id, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-parse", "--verify", "--quiet", rev + ":" + h.Path}}); err == nil && trimmed(id) == want {
				src = rev
				break
			}
		}
		if src == "" {
			continue // no parent has it: an admin's to settle
		}
		if from[src] == nil {
			srcs = append(srcs, src)
		}
		from[src] = append(from[src], h.Path)
	}
	var cmds []string
	for _, src := range srcs {
		cmds = append(cmds, git+"checkout "+src+" -- "+strings.Join(from[src], " "))
	}
	if len(gone) > 0 {
		cmds = append(cmds, git+"rm --quiet --ignore-unmatch -- "+strings.Join(gone, " "))
	}
	if len(cmds) > 0 {
		cmds = append(cmds, git+"commit --quiet -m undo-held-changes")
	}
	return cmds
}
