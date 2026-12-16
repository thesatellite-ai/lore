//go:build journeys && !windows

package journeys

// upgrade_unknownwriter_test.go — devco:D-1094 (bug hunt H-358): the first
// lore sync after an upgrade from lore 0.1.17 was held. The migration
// names lore's reserved `unknown` actor as the last writer of every row
// 0.1.17 wrote without one, and moves the rows in its own layout commit;
// the push guard took that commit for a person's write and the reserved
// actor for one with no actors row, so it kept the upgrade on the machine
// and printed a repair nobody could run. Now the push goes out silently
// and doctor names no writer.
//
// The 0.1.17 store is built by hand, the way 0.1.17 wrote it (marker
// lore_store: 1, rows under everywhere/.lore/data/), so this runs without
// the old binary; the upgrader journeys that run the real 0.1.17 cover
// the same with it (task lore:test:compat-v0117).

import (
	"path/filepath"
	"strings"
	"testing"
)

// uwActor, uwProject, uwMemory are the 0.1.17 ids (made up, real shape).
const (
	uwActor   = "act_497b8b31c03971c9ac39a24df9eeec1a"
	uwProject = "prj_7d2307b0914974d8867010c7916c0d64"
	uwMemory  = "mem_01a279e924a67611942b0ede112f562c"
	uwNote    = "the nightly export runs at 03:00 UTC"
	// uwUnknown is the reserved unknown actor (logic/auditfill).
	uwUnknown = "act_00000000000070008000000000000000"
)

// uwV017Store is the tree lore 0.1.17 pushed for `lore memory add --to me`
// into a fresh personal store (captured from a 0.1.17 run, times fixed).
func uwV017Store() map[string]string {
	// 0.1.17 stamped created_at and updated_at with two clock reads, a few
	// hundred nanoseconds apart, so the migration cannot tell the row was
	// never edited and names the reserved unknown actor as its last writer
	const at, upd = "2026-10-02T09:00:00.000000000Z", "2026-10-02T09:00:00.000000425Z"
	data := "everywhere/.lore/data/"
	return map[string]string{
		"lore-store.yaml":   "lore_store: 1\ncreated: \"2026-10-02\"\norg_folder: org\n",
		data + "_meta.json": `{"_v": 1, "project_id": "` + uwProject + `"}` + "\n",
		data + "actors/" + uwActor + ".json": `{"_table": "actors", "_v": 1, "active": true, "created_at": "` + at + `", "display_name": "mia", "handle": null, "id": "` + uwActor +
			`", "kind": "human", "label": null, "left_at": null, "owner_actor_id": null, "stable_key": "human:` + mxEmail + `", "updated_at": "` + at + `"}` + "\n",
		data + "projects/" + uwProject + ".json": `{"_table": "projects", "_v": 1, "archived_at": null, "created_at": "` + at + `", "id": "` + uwProject + `", "name": "everywhere", "origin_url": null, "updated_at": "` + at + `"}` + "\n",
		data + "memories/" + uwMemory + ".json": `{"_table": "memories", "_v": 1, "archived_at": null, "body": "` + uwNote + `", "confidence": null, "created_at": "` + at + `", "created_by_actor_id": "` + uwActor +
			`", "id": "` + uwMemory + `", "kind": "retrieved", "last_validated_at": null, "project_id": "` + uwProject + `", "repo_id": null, "source_kind": "manual", "source_ref": null, "superseded_by_id": null, "trust_score": 0.5, "tx_at": "` + at +
			`", "updated_at": "` + upd + `", "valid_at": null, "valid_until": null, "validated_by_actor_id": null}` + "\n",
	}
}

// TestJourneyUpgradeFirstSyncNotHeldByUnknownWriter (devco:D-1094): Mia's
// personal store is on 0.1.17's layout; she installs this lore, runs lore
// migrate run and lore sync. The sync pushes the move (it was held:
// "row(s) to send name act_0000… as their writer"), the remote's row
// names the reserved unknown actor, and doctor reports no author_actor.
func TestJourneyUpgradeFirstSyncNotHeldByUnknownWriter(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	mia := w.Persona(mxName, mxEmail)
	st := w.Remote(mxStore)
	repo := w.Remote(mxRepo)
	m := mia.Laptop()

	w.Step("day1/0117-personal-store", func() {
		seed := filepath.Join(w.Root, "seed-lore-me")
		w.Git(w.Root, "init", "-q", "-b", "main", seed)
		for p, body := range uwV017Store() {
			olWrite(t, filepath.Join(seed, filepath.FromSlash(p)), body)
		}
		w.Git(seed, "add", "-A")
		w.Git(seed, "-c", "user.name=mia", "-c", "user.email="+mxEmail, "commit", "-q", "-m", "lore: write 4 row(s) in everywhere")
		w.Git(seed, "push", "-q", st.Dir, "main")
		mxConfig(t, m, st, nil)
	})

	w.AdvanceDays(1)
	w.Step("day2/upgrade-migrate-sync", func() {
		app := m.Clone(repo, "app")
		m.LoreIn(app, "init", "--name", "app").OK(t)
		m.LoreIn(app, "migrate", "run").OK(t).Says(t, "moved to _store/")
		m.LoreIn(app, "sync").OK(t).Never(t, "held", uwUnknown, "lore agent start")
		row, ok := st.Read("main", "_store/memories/"+uwMemory+".json")
		if !ok {
			t.Fatalf("the move did not reach the store's remote:\n%s", strings.Join(st.Files("main"), "\n"))
		}
		if !strings.Contains(row, uwUnknown) {
			t.Fatalf("the migrated row names no reserved unknown writer, so this journey no longer covers H-358:\n%s", row)
		}
		m.LoreIn(app, "memory", "list", "--store", "me").OK(t).Says(t, uwNote)
		m.LoreIn(app, "doctor").Never(t, "author_actor", uwUnknown)
	})
}
