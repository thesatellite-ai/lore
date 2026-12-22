package wire

// leak_localonly.go — when a person's own notes may stand in their own
// repo (devco:D-1180). A leak is internal text that reaches someone else.
// In a personal repo (no org) with no git remote a commit reaches nobody:
// the repo and the personal store are one person's, on one machine. The
// commit check refused it all the same, so after a person moved a repo's
// notes to their personal store every commit failed, for text the repo had
// always held.
//
//	commit or repo write, personal repo, no git remote
//	                                     ─▶ the personal store is not read
//	commit or repo write, with a remote  ─▶ checked
//	push (any remote or address), PR body, live write ─▶ checked
//	client repo, own repo of an org      ─▶ as before, whatever its remotes
//
// A repo write (`--to repo`) puts a row file in the work tree, which leaves
// only through a commit and a push, so it follows the commit's rule; else
// lore would refuse to write a row its own commit check lets through.
// A live write is checked even with no remote: the row waits on the live ref,
// and once there is a remote `lore sync` sends it with no push hook between.
//
// The push check reads every commit the remote does not have, so what the
// commit check let through is checked when a remote is added later, before
// it leaves. Only one personal store is ever attached, the person's own
// (logic/direction), so there is no other person's to tell apart.

import (
	"context"
	"errors"
	"os/exec"

	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
)

// leakCheckSetupOf is leakDocsSetupOf for the action where: a commit that
// cannot leave this machine (leakStaysHere) is checked without the personal
// store. The rules that need no store (rows of another project) still run.
func (a *App) leakCheckSetupOf(ctx context.Context, res *OrgResolution, where string) (*leakDocsSetup, error) {
	if s, ok := a.leakStaysHere(ctx, res, where); ok {
		return &leakDocsSetup{situation: s, idx: leakcheck.NewIndex(nil, nil), opts: leakcheck.Options{RepoProjectID: s.ProjectID}}, nil
	}
	return a.leakDocsSetupOf(ctx, res)
}

// leakStaysHere reports whether the action where is a commit (or a repo
// write) in a personal repo with no git remote (see the file comment), with the repo's
// situation. Anything it cannot read is no: the check runs.
func (a *App) leakStaysHere(ctx context.Context, res *OrgResolution, where string) (*orgcfg.Situation, bool) {
	if (where != LeakWhereCommit && where != leakWhereRepoWrite) || res == nil {
		return nil, false
	}
	s, err := res.Situation(ctx)
	if err != nil || s == nil || s.ResolveErr != nil || s.Result.LinkUnknown || s.ProjectID == "" || leakRepoOf(s) != leakRepoPersonal {
		return nil, false
	}
	top := gitTop(ctx, a.opts.RepoDir)
	return s, top != "" && noGitRemote(ctx, top)
}

// remoteURLPattern matches the config keys that say where a remote is.
const remoteURLPattern = `^remote\..*\.(url|pushurl)$`

// noGitRemote reports whether the repo at top has no remote configured. It
// reads the git config lore already holds in process (gitfast), so a write
// starts no git for it (the budgets of devco:D-418). Only git's "no key
// matches" (exit 1) is a yes: a config that cannot be read is no, where the
// Situation's own list of remotes is empty for both.
func noGitRemote(ctx context.Context, top string) bool {
	_, err := gitRun{dir: top, args: []string{"config", "--get-regexp", remoteURLPattern}}.output(ctx)
	var kept *gitfast.ExitError
	var ran *exec.ExitError
	switch {
	case errors.As(err, &kept):
		return kept.Code == 1
	case errors.As(err, &ran):
		return ran.ExitCode() == 1
	}
	return false
}

// leakPersonalWhy says why a refusal in a personal repo counts the
// person's own notes as internal.
func leakPersonalWhy(where string) string {
	const own = "why: the notes are in your personal store, and "
	switch where {
	case LeakWhereCommit, leakWhereRepoWrite:
		return own + "this repo has a git remote, so what is committed can leave this machine (in a personal repo with no remote only a push is checked)"
	case LeakWherePush:
		return own + "a push sends the commits off this machine"
	case leakWhereLiveWrite:
		return own + "lore sync sends this row by itself once the repo has a remote"
	}
	return ""
}

// leakStaysHereLine is what `lore check leaks --explain` says when the
// personal store was not read.
const leakStaysHereLine = "lore: notes of your personal store may be in this commit: this is a personal repo (no org) with no git remote, so a commit stays on this machine; a push is checked"
