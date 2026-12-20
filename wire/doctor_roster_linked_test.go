package wire

// doctor_roster_linked_test.go — devco:D-1177 (bug hunt H-438): in a repo
// linked to a store folder, doctor's actor_roster --fix wrote the caller's
// missing actor row into the repo's .lore/data, a new untracked file only
// that machine got. A linked repo's roster is its folder's (D-736), so
// the row goes there, and nowhere when that folder is not open here.

import (
	"testing"

	"github.com/thesatellite-ai/lore/store"
)

func TestRosterRepairTargetD1177(t *testing.T) {
	t.Parallel()
	const folder = store.Source("acme/app")
	cases := []struct {
		name   string
		src    store.Source
		linked bool
		home   store.Source
		homeOK bool
		want   store.Source
		ok     bool
	}{
		{"unlinked repo keeps its own roster", store.SourceRepo, false, "", false, store.SourceRepo, true},
		{"a store's own roster", folder, true, folder, true, folder, true},
		{"another store in a linked repo", "me", true, folder, true, "me", true},
		{"linked repo writes the folder", store.SourceRepo, true, folder, true, folder, true},
		{"linked repo whose folder is not open writes nothing", store.SourceRepo, true, "", false, "", false},
		{"never the repo as the folder", store.SourceRepo, true, store.SourceRepo, true, store.SourceRepo, false},
	}
	for _, c := range cases {
		got, ok := rosterRepairTarget(c.src, c.linked, c.home, c.homeOK)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("%s: rosterRepairTarget(%q, linked=%v, %q, %v) = %q, %v; want %q, %v", c.name, c.src, c.linked, c.home, c.homeOK, got, ok, c.want, c.ok)
		}
	}
}
