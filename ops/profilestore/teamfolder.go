package profilestore

// teamfolder.go — the owner's decision on a team's own folder (devco
// D-1039, 2026-12-01): a member of team @web owns the company folder web
// the way an admin does for its rules and hotfixes. They may edit,
// archive, delete and lower the severity of its must rules and its
// critical/high hotfixes, as they already add them there. The org folder
// (org/), the store's root and every other team's folder stay an admin's,
// and so does every policy, in any folder. The store's replay
// (adapters/backend/git roleRefusal) trusts exactly the same changes, with
// team membership as of each commit, so an edit allowed here is never
// held back on a teammate's clone.
//
//	change of a must rule / critical-high hotfix in …   member of @web   other member
//	  acme/web (the folder of @web)                     ok               refused
//	  acme/org, the store root, acme/api                refused          refused

import (
	"context"
	"slices"

	"github.com/thesatellite-ai/lore/store"
)

// teamOwnsFolder reports whether folder can be a team's own folder: any
// named folder but the org folder and the store's root ("", ".").
func teamOwnsFolder(folder string) bool {
	return folder != "" && folder != "." && folder != orgFolder
}

// ownsFolder reports whether the caller of r is on the active team whose
// folder is place's ("acme/web" -> @web): such a member changes the rules
// and hotfixes of that folder as an admin does (devco D-1039). place is a
// labelled place (labelOf), never the bare name a linked folder is
// attached under.
func ownsFolder(ctx context.Context, r Roster, place store.Source) (bool, error) {
	f := folderOf(place)
	if !teamOwnsFolder(f) {
		return false, nil
	}
	teams, err := callerTeams(ctx, r)
	if err != nil {
		return false, err
	}
	return slices.Contains(teams, f), nil
}

// teamFolderNote is what a refusal of a pinned-row change adds: who else
// may make it.
const teamFolderNote = " (a member makes it only in the folder of a team they are on, never in the org folder)"

// RequireTeamOrAdminAt is RequireAdminAt for a change of a company must
// rule or critical/high hotfix in src (an edit, a lower severity, an
// archive, a delete): it also passes for a member on the team whose folder
// src is (devco D-1039). A policy keeps RequireAdminAt: no team owns one.
func RequireTeamOrAdminAt(ctx context.Context, env PlaceEnv, src store.Source, does, line string) error {
	src, lv := placeOf(ctx, env, src)
	if !mayBeGround(src, lv) {
		return nil
	}
	r, done, ok := openRoster(ctx, env, src)
	defer done()
	if !ok || !CompanyGround(lv, src, orgOf(r.Source())) {
		return nil
	}
	owns, err := ownsFolder(ctx, r, store.Source(labelOf(env, src)))
	if err != nil || owns {
		return err
	}
	return RequireAdmin(ctx, r, does+teamFolderNote, line)
}
