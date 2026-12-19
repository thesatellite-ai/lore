//go:build journeys && !windows

package journeys

// copied_settle_test.go — devco:D-1162 (bug hunt H-423): Dana's repo kept
// its notes in the repo (lore 0.1.17); she copies them into a store folder
// with `lore store adopt` (ids kept, as moving old notes into a personal
// store does), so every note is live twice and lore doctor reports
// copied_id. Before, the only fix was one `lore row move --from repo
// --where id=<id> --to <folder> --yes` per row, and each one listed every
// movable table of the repo and every row of the folder (seconds per row
// at a few thousand rows, ~12 s on a big personal store; ~5,000 rows took
// hours). Now doctor and lint name one `lore row move --from repo --to
// <folder> --copied --yes` that settles every copy on its newest text in
// one commit per store, and the per-row move reads only its row.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

const (
	// jCopiedRows is how many 0.1.17 notes the repo holds and adopt copies
	// (the finding's ~5,000 scaled to a gate-sized world; the per-row
	// and bulk bars below hold the costs that grew with it).
	jCopiedRows = 500
	// jCopiedOneBar bounds one `--where id=` move: measured 0.33-0.44 s
	// with 5,000 copies on the dev box (0.83 s before, listing every
	// table, and growing with the stores).
	jCopiedOneBar = 3 * time.Second
	// jCopiedBulkBar bounds the --copied settle of every row: measured
	// 10.4 s for 5,000 rows on the dev box (the finding's budget: 30 s).
	jCopiedBulkBar = 15 * time.Second
)

// jCopiedID is the id of the i-th note (made up, valid).
func jCopiedID(i int) string { return fmt.Sprintf("mem_01a1cb5743e371b7bab946c7%08x", i) }

// jCopiedOldRepo writes a lore 0.1.17 project holding jCopiedRows notes
// and commits it.
func jCopiedOldRepo(t *testing.T, c *teamharness.Clone) {
	t.Helper()
	c.WriteFile(".lore/data/_meta.json", `{"_v": 1, "project_id": "`+fixProject+`"}`+"\n")
	c.WriteFile(".lore/data/projects/"+fixProject+".json", `{"_table": "projects", "_v": 1, "archived_at": null, "created_at": "2026-11-03T10:00:00.000000000Z", "id": "`+fixProject+
		`", "name": "shop", "origin_url": null, "updated_at": "2026-11-03T10:00:00.000000000Z"}`+"\n")
	fixCheckoutMode(t, c, ".lore/data/_meta.json")
	fixCheckoutMode(t, c, ".lore/data/projects/"+fixProject+".json")
	for i := range jCopiedRows {
		rel := ".lore/data/memories/" + jCopiedID(i) + ".json"
		c.WriteFile(rel, `{"_table": "memories", "_v": 1, "body": "shop note `+fmt.Sprint(i)+`", "created_at": "2026-11-03T10:00:01.000000000Z", "id": "`+jCopiedID(i)+
			`", "kind": "retrieved", "project_id": "`+fixProject+`", "source_kind": "manual", "trust_score": 0.5, "updated_at": "2026-11-03T10:00:01.000000000Z"}`+"\n")
		fixCheckoutMode(t, c, rel)
	}
	c.Git("add", "-A")
	c.Git("commit", "-q", "--no-verify", "-m", "lore 0.1.17 rows")
}

// jCopiedEditRepoCopy rewrites the repo's row file of id with body at a
// later version, as an older lore's edit of one copy left it (this lore
// refuses an edit by id while two copies are live, devco:D-934).
func jCopiedEditRepoCopy(t *testing.T, c *teamharness.Clone, id, body string) {
	t.Helper()
	rel := ".lore/data/memories/" + id + ".json"
	raw, ok := c.ReadFile(rel)
	if !ok {
		t.Fatalf("no row file %s", rel)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	h, _ := doc["_hlc"].(string)
	parts := strings.SplitN(h, "/", 3)
	if len(parts) != 3 {
		t.Fatalf("row file %s: no _hlc to bump (%q)", rel, h)
	}
	at := time.Now().UTC().Add(5 * time.Second)
	doc["body"] = body
	doc["_hlc"] = at.Format("2006-01-02T15:04:05.000Z") + "/0000/" + parts[2]
	doc["updated_at"] = at.Format("2006-01-02T15:04:05.000000000Z")
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	c.WriteFile(rel, string(out)+"\n")
}

func TestJourneyCopiedIDsSettleInOneMove(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	dana := w.Persona("Dana Reyes", "dana@widgets.example")
	lap := dana.Laptop()
	var c *teamharness.Clone
	edited := []string{jCopiedID(3), jCopiedID(4)}

	w.Step("day1/old-notes-copied-into-a-store-folder", func() {
		c = lap.Clone(w.Remote("github.com/widgets/shop"), "shop")
		jCopiedOldRepo(t, c)
		lap.LoreIn(c, "fix", "--migrate", "--yes").OK(t)
		c.Git("add", "-A")
		c.Git("commit", "-q", "--no-verify", "-m", "migrated")
		lap.LoreIn(c, "store", "init", "--name", "notes", "--url", w.Remote("github.com/widgets/notes").SSHURL(), "--yes").OK(t)
		lap.LoreIn(c, "store", "folder", "add", "--store", "notes", "--folder", "shop").OK(t)
		lap.LoreIn(c, "store", "adopt", "--target", "notes/shop", "--yes").OK(t).Says(t, fmt.Sprintf("adopted %d rows", jCopiedRows))
		// an older lore edited the repo copy of two notes afterwards
		for _, id := range edited {
			jCopiedEditRepoCopy(t, c, id, "edited after the copy: "+id)
		}
		c.Git("add", "-A")
		c.Git("commit", "-q", "--no-verify", "-m", "edits of one copy")
	})

	w.Step("D-1162/doctor-and-lint-name-the-bulk-settle", func() {
		lap.LoreIn(c, "doctor").Says(t, fmt.Sprintf("copied_id: %d row(s) live in two stores", jCopiedRows),
			"lore row move --from repo --to notes/shop --copied --yes")
		lap.LoreIn(c, "lint", "--code", "copied_id").Says(t,
			"every copied_id between two stores at once (--dry-run lists them first): lore row move --from repo --to notes/shop --copied --yes")
	})

	w.Step("D-1162/one-row-by-id-reads-only-its-row", func() {
		start := time.Now()
		lap.LoreIn(c, "row", "move", "--from", "repo", "--where", "id="+jCopiedID(10), "--to", "notes/shop", "--yes").OK(t).
			Says(t, "moved 1 row(s) from repo to notes/shop")
		took := time.Since(start)
		if bar := testtime.SpeedBar(jCopiedOneBar); took > bar {
			t.Errorf("one row move with %d copies took %s, bar %s (it lists whole tables again?)", jCopiedRows, took.Round(time.Millisecond), bar)
		}
		t.Logf("one row move with %d copies: %s", jCopiedRows, took.Round(time.Millisecond))
	})

	left := jCopiedRows - 1
	w.Step("D-1162/dry-run-lists-and-asks", func() {
		lap.LoreIn(c, "row", "move", "--from", "repo", "--to", "notes/shop", "--copied", "--dry-run").OK(t).
			Says(t, fmt.Sprintf("would settle %d row(s) live in both repo and notes/shop on one copy each, the newest text, in notes/shop (2 newer in repo", left),
				"next: lore move --from repo --to notes/shop --copied --yes")
		lap.LoreIn(c, "row", "move", "--from", "repo", "--to", "notes/shop", "--copied").Refused(t).
			Says(t, fmt.Sprintf("This settles %d row(s) live in both repo and notes/shop", left), "--yes")
		lap.LoreIn(c, "show", "--id", edited[0]).Refused(t, "E_AMBIGUOUS_ID") // nothing written yet
	})

	w.Step("D-1162/settle-every-copy-on-its-newest-text", func() {
		start := time.Now()
		lap.LoreIn(c, "row", "move", "--from", "repo", "--to", "notes/shop", "--copied", "--yes").OK(t).
			Says(t, fmt.Sprintf("✓ settled %d row(s) live in both repo and notes/shop", left), "(2 newer in repo: their text replaced the older copy)")
		took := time.Since(start)
		if bar := testtime.SpeedBar(jCopiedBulkBar); took > bar {
			t.Errorf("settling %d copies took %s, bar %s", left, took.Round(time.Millisecond), bar)
		}
		t.Logf("settle of %d copies: %s", left, took.Round(time.Millisecond))
		for _, id := range edited {
			lap.LoreIn(c, "show", "--id", id).OK(t).Says(t, "edited after the copy: "+id)
		}
		lap.LoreIn(c, "show", "--id", jCopiedID(20)).OK(t).Says(t, "shop note 20")
		lap.LoreIn(c, "doctor").Never(t, "copied_id")
		lap.LoreIn(c, "lint", "--code", "copied_id").OK(t).Says(t, "lint: no findings")
		lap.LoreIn(c, "row", "move", "--from", "repo", "--to", "notes/shop", "--copied", "--yes").OK(t).
			Says(t, "no live row in repo has a copy in notes/shop; nothing to settle")
	})
}
