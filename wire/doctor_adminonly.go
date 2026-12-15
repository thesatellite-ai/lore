package wire

// doctor_adminonly.go — who a store history finding is for (devco:D-1092,
// hunt H-356, owner 2026-12-15). Some doctor findings sit in a shared
// store's history and the reader cannot clear them: old agent-signed
// commits (agent_commits: only someone who may rewrite the history), and
// rows another person wrote whose actor row no history here holds
// (author_actor: that person, or the admin). For a member of the org they
// are a note with one short line (not counted: doctor and the upgrade
// stay OK); the admin sees the warning and the command that repairs it.
// A held change (held_changes) is not one of them: whoever holds the
// commit can revert it, so it keeps its warning for everyone.
//
//	store of an org ─▶ admin on its roster (orgRosterAdmin) ─▶ warning + fix
//	                ─▶ anyone else                         ─▶ note, no fix
//	personal or a stores.yaml store                         ─▶ warning + fix

import (
	"context"

	"github.com/thesatellite-ai/lore/adapters/identity"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
)

// adminOnlyLine is the member's line for a finding only an admin of org
// can repair.
func adminOnlyLine(org string) string {
	return "an admin of " + org + " can clean this up; nothing for you to do"
}

// storeHistoryAdmin names the org of the store clone at dir (remote url
// raw; "" for a personal store or a stores.yaml store, which whoever
// pushes to it repairs) and whether this machine's person holds the admin
// role on that org's roster, i.e. may rewrite the store's history.
func (a *App) storeHistoryAdmin(ctx context.Context, raw, dir string) (org string, admin bool) {
	org = orgOfURL(a.opts.Home, raw)
	if org == "" {
		org = orgFileOrg(dir)
	}
	if org == "" {
		return "", true
	}
	return org, orgRosterAdmin(ctx, a.opts.Home, org)
}

// ownActorIDs are the act_ ids this machine's person writes as: one per
// identity key (the person's own keys and each org entry's identity key).
func (a *App) ownActorIDs(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	var keys []string
	if r, err := resolveIdentity(ctx, a.opts); err == nil {
		p := r.Person()
		keys = append(keys, p.StableKey)
		keys = append(keys, p.Aliases...)
	}
	if cfg, _, err := orgcfg.LoadConfig(a.opts.Home); err == nil && cfg != nil {
		for _, o := range cfg.Orgs {
			keys = append(keys, o.Identity.Key)
		}
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		if id, err := identity.ActorID(k); err == nil {
			out[id.String()] = true
		}
	}
	return out
}
