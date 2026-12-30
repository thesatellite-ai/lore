package wire

// clientmark_worktrees.go — one answer for the client-repo mark in a clone
// with linked worktrees (public issue #96).
//
// lore.clientrepo lives in the clone's shared git config, but whether a
// checkout is a client repo can depend on its own folder (a setup's
// folders: patterns choose the org). With worktrees in folders of
// different orgs each commit overwrote the answer of the last one, so the
// guard of the main checkout depended on where the last commit was made.
//
// Now each worktree that resolves as a client repo is named in the same
// config, and the mark goes only when no worktree claims it (the stricter
// answer wins):
//
//	commit in worktree W ─▶ client ─▶ name W, set the mark
//	                     ─▶ own / no org ─▶ drop W's name
//	                          ─▶ another live worktree named ─▶ keep the mark
//	                          ─▶ none left ─▶ remove the mark
//
// A worktree's answer is its own last leak check: the hook never resolves
// another worktree, which could read (and fetch) another org's store
// (devco D-278). A clone with one checkout names nothing: its config is as
// before.

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ClientRepoWorktreeGitKey is the clone-local git config key (one value per
// worktree) naming the worktrees whose last leak check resolved as a client
// repo. Only a clone with linked worktrees holds it.
const ClientRepoWorktreeGitKey = "lore.clientrepoworktree"

// oneCheckout reports, without starting git (the leak check runs on every
// commit and has a git process budget), that the clone at top has no linked
// worktree: its .git is a folder holding no worktrees/ entry, where git
// keeps one per linked worktree. Anything else (a .git file, a folder that
// cannot be read) is not known here: git is asked.
func oneCheckout(top string) bool {
	gitDir := filepath.Join(top, ".git")
	if st, err := os.Lstat(gitDir); err != nil || !st.IsDir() {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(gitDir, "worktrees"))
	return errors.Is(err, fs.ErrNotExist) || (err == nil && len(entries) == 0)
}

// cloneWorktrees are the live checkouts of the clone at top, as git lists
// them (the main one first): no bare repository, and no worktree whose
// folder is gone, unless it is locked (git's word for a folder that may be
// on a drive not mounted now). Nil when git cannot list them.
func cloneWorktrees(ctx context.Context, top string) []string {
	if oneCheckout(top) {
		return []string{realPath(top)}
	}
	out, err := gitRun{dir: top, args: []string{"worktree", "list", "--porcelain", "-z"}}.output(ctx)
	if err != nil {
		return nil
	}
	var live []string
	path, bare, locked := "", false, false
	for field := range strings.SplitSeq(string(out), "\x00") {
		name, val, _ := strings.Cut(field, " ")
		switch name {
		case "worktree":
			path = val
		case "bare":
			bare = true
		case "locked":
			locked = true
		case "": // the end of one worktree's record
			if path != "" && !bare {
				if _, serr := os.Stat(path); serr == nil || locked {
					live = append(live, realPath(path))
				}
			}
			path, bare, locked = "", false, false
		}
	}
	return live
}

// clientWorktrees are the worktrees named in the clone's config, one per
// line (without -z the read is answered in-process, with no git started).
func clientWorktrees(ctx context.Context, top string) []string {
	out, err := gitRun{dir: top, args: []string{"config", "--local", "--get-all", ClientRepoWorktreeGitKey}}.output(ctx)
	if err != nil {
		return nil // none named
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' })
}

// nameClientWorktree names top as a client worktree (once), when the clone
// has more than one checkout. The names are read first: a worktree already
// named, the usual commit, lists no worktrees.
func nameClientWorktree(ctx context.Context, top string) error {
	self := realPath(top)
	if oneCheckout(top) || slices.Contains(clientWorktrees(ctx, top), self) || len(cloneWorktrees(ctx, top)) < 2 {
		return nil
	}
	return addClientWorktree(ctx, top, self)
}

// addClientWorktree appends one name. A path holding a line break is left
// out (the names are read one per line): its mark then names nobody, which
// every other worktree keeps.
func addClientWorktree(ctx context.Context, top, name string) error {
	if strings.Contains(name, "\n") {
		return nil
	}
	_, err := gitRun{dir: top, args: []string{"config", "--local", "--add", ClientRepoWorktreeGitKey, name}}.output(ctx)
	return err
}

// releaseClientWorktree drops top's own name and returns the other live
// worktrees that still hold the clone's mark. changed reports whether the
// config changed, so the caller says why the mark stays once, not on every
// commit.
//
// A mark that names nobody was set before the clone had worktrees, or by a
// lore that named none: which checkout it stands for is unknown, so every
// other worktree keeps it until its own next leak check answers (fail
// closed).
func releaseClientWorktree(ctx context.Context, top string) (holders []string, changed bool, err error) {
	self := realPath(top)
	var others []string
	for _, w := range cloneWorktrees(ctx, top) {
		if w != self {
			others = append(others, w)
		}
	}
	named := clientWorktrees(ctx, top)
	if len(named) == 0 {
		for _, w := range others {
			if err := addClientWorktree(ctx, top, w); err != nil {
				return others, true, err
			}
		}
		return others, len(others) > 0, nil
	}
	for _, w := range others {
		if slices.Contains(named, w) {
			holders = append(holders, w)
		}
	}
	if len(holders) > 0 && slices.Contains(named, self) {
		_, err := gitRun{dir: top, args: []string{"config", "--local", "--unset-all", ClientRepoWorktreeGitKey, "^" + regexp.QuoteMeta(self) + "$"}}.output(ctx)
		return holders, true, err
	}
	return holders, false, nil
}
