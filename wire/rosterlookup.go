package wire

// rosterlookup.go — which org's roster a client store opened on its own is
// checked against (devco:D-1188; git Backend.SetRosterLookup says why).

import (
	"context"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/store"
)

// linkHomeRoster gives b, a git store just opened, the roster of the org
// whose entry in home's config.yaml lists it, when b holds no org folder
// itself. Entries that name different roster stores are not chosen between
// (two orgs are never mixed), and a store no org lists (a personal one) has
// no roster. It reads nothing until a check asks for the roster.
func linkHomeRoster(home string, b store.Backend) {
	g, ok := b.(*gitbackend.Backend)
	if !ok || home == "" || !g.CloneMode() || g.HasOrgFolder() {
		return
	}
	g.SetRosterLookup(func(ctx context.Context) *gitbackend.Backend {
		var found *gitbackend.Backend
		for _, org := range orgsListingStore(home, g.RemoteURL()) {
			s, known, err := orgFolderStore(home, org)
			if err != nil || !known {
				continue
			}
			r := gitbackend.RosterClone(ctx, home, s.URL, s.Branch, s.Folder)
			if r == nil {
				continue
			}
			if found != nil && found.Dir() != r.Dir() {
				return nil
			}
			found = r
		}
		return found
	})
}
