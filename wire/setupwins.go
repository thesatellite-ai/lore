package wire

// setupwins.go — an explicit --setup wins over the repo it runs in when
// that setup does not cover the repo (devco:D-1071, finding H-334).
//
//	--setup <s> inside a git repo
//	   the repo is linked to a store folder by its remote ─▶ unchanged
//	   s is the setup the repo resolves to without the flag
//	     (repo pin, folder glob, the repo's org)           ─▶ unchanged
//	   s has no org store to read (a solo setup)          ─▶ unchanged
//	   anything else (a personal repo, another org's repo,
//	     s chosen only as the machine's default)          ─▶ the folder is
//	                                                          read as a plain
//	                                                          folder under s
//
// Why: --setup's help says "run this command under the named setup,
// whatever the folder", but inside a personal repo no setup covers, the
// read still opened that repo: its project filter hid every task of the
// setup's folders (`task list --assignee @alice --setup acme` printed "(no
// tasks)" where the home folder listed them) and `--store <store>` was
// looked up among the repo's attachments ("no store named … is
// attached"). The plain-folder open reads the setup's stores, keeps every
// project's rows, and resolves --store among the setup's stores, the same
// answer the command gives from the home folder.

import (
	"context"
	"strings"

	"github.com/thesatellite-ai/lore/op"
	opssetup "github.com/thesatellite-ai/lore/ops/setup"
)

// setupWinsOverRepo reports whether the command names a setup with
// --setup (op.SetupOf: the CLI flag, REST X-Lore-Setup) that does not
// cover the git repo it runs in, so it runs as from a plain folder under
// that setup. False outside a work tree, in a store clone, without
// --setup, in a repo linked by its remote, in a repo the setup covers,
// and whenever the coverage cannot be decided (a tie, a config error):
// the repo's own open is then kept, as before.
func (a *App) setupWinsOverRepo(ctx context.Context) bool {
	flag := strings.TrimSpace(op.SetupOf(ctx))
	if flag == "" || inStore(a.opts.RepoDir) || !insideWorkTree(ctx, a.opts.RepoDir) {
		return false
	}
	if linkedByRemote(ctx, a.opts) != "" {
		return false // its open attaches the stores of its link and org
	}
	home, dir := a.opts.Home, a.projectDir()
	cfg, err := ReadSetupsConfig(home)
	if err != nil {
		return false
	}
	if e, ok := cfg.Setup(flag); !ok || !e.Kind.HasOrg() || strings.TrimSpace(e.Org) == "" {
		return false // a solo setup has no org stores to read: the repo stays
	}
	q := setupQueryFor(ctx, home, dir, plainOrgOf(home, dir))
	q.Flag = ""
	q.Getenv = func(string) string { return "" } // LORE_SETUP is not this folder's
	res, err := ResolveSetup(ctx, q)
	if err != nil {
		return false
	}
	if covered := res.Active.Why == opssetup.WhyRepoPin || res.Active.Why == opssetup.WhyFolder || res.Active.Why == opssetup.WhyOrg; covered && res.Active.Name == flag {
		return false
	}
	// no setup covers the repo (none, or only the default), or another
	// one does: the setup wins when its org has a store to read (the
	// default store a plain folder under it reads, runOnDefaultStore)
	r, rerr := a.repoRoster(ctx)
	return !noOrgDefault(r, rerr)
}
