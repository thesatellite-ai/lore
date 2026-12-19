//go:build journeys && !windows

package journeys

// realshape_syncempty_test.go — devco:D-1156 (bug hunt H-415): the laptop
// canary of v0.1.101 took 12.7 s for one lore sync, with every remote a
// local mirror. It runs in a copy of the client repo with lore's caches
// empty, after the commit checks, and the sync brings one teammate row:
// nothing kept from an earlier private render fits (a new checkout path,
// a new lore), so the private context is built from every row of every
// folder. That build listed shape A's 21 folders × 6 tables one after
// another, each a read of row files from git (1.3 s of a 2.0-2.5 s sync
// here); the store syncs themselves took 36 ms. Now the lists run at once
// after each store's first read ran in order, and the sync stays in its
// budget.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/realshape"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// jSyncEmptyRowBudget bounds lore sync bringing one teammate row with
// lore's caches and kept private render gone (0.88-1.03 s here since
// devco:D-1156, 1.98-2.50 s before).
const jSyncEmptyRowBudget = 1500 * time.Millisecond

func TestJourneyRealShapeSyncAfterEmptyCache(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	rs := jRealShape(t, w, realshape.A)
	lap := rs.lap
	msg := filepath.Join(filepath.Dir(rs.shop.Dir), "shop-COMMIT_EDITMSG")

	w.Step("a-checkout-with-its-render", func() {
		if err := os.WriteFile(msg, []byte("Fix the checkout page\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		lap.LoreIn(rs.shop, "render").OK(t)
		lap.LoreIn(rs.shop, "sync").OK(t)
	})

	w.Step("the-canary-order-syncs-a-teammate-row-within-budget", func() {
		// the canary's state: no cache, nothing kept from a private render
		for _, d := range []string{"cache", filepath.Join("state", "private-render")} {
			if err := os.RemoveAll(lap.LorePath(d)); err != nil {
				t.Fatal(err)
			}
		}
		for range 4 { // cold, then three warm commit checks
			lap.LoreIn(rs.shop, "check", "leaks", "--commit-msg", msg).OK(t)
		}
		f := rs.folders[0]
		seed, err := os.ReadFile(rs.seeds[f])
		if err != nil {
			t.Fatal(err)
		}
		id := "mem_019a0000000070008000ee0000000001"
		rs.mate.Git("pull", "-q", "--rebase", "origin", "main")
		jWrite(t, filepath.Join(rs.mate.Dir, f, "memories", id+".json"), jShapeRow(string(seed), filepath.Base(rs.seeds[f]), id,
			jRSSeedBody(f), "teammate note: the loading bay opens at six"))
		rs.mate.Git("add", "-A")
		rs.mate.Git("commit", "-q", "-m", "lore: memory add")
		rs.mate.Git("push", "-q", "origin", "main")

		lap.SetEnv(teamharness.EnvLoreTrace, "1")
		defer lap.SetEnv(teamharness.EnvLoreTrace, "")
		start := time.Now()
		r := lap.LoreIn(rs.shop, "sync").OK(t)
		took := time.Since(start)
		m := jRSPrivateTraceRe.FindStringSubmatch(r.Stderr)
		if m == nil || !strings.HasPrefix(m[1], "built from the rows") {
			t.Fatalf("lore sync with nothing kept did not build the private context from the rows, so this step measures nothing: %q\n%s", m, r.Stderr)
		}
		t.Logf("lore sync bringing one row, caches empty: %.2fs wall, %.2fs CPU; private render %s", took.Seconds(), r.CPU.Seconds(), m[1])
		if bar := testtime.SpeedBar(jSyncEmptyRowBudget); took > bar {
			t.Errorf("lore sync bringing one row with the caches empty took %.2fs, budget %s (private render %s)", took.Seconds(), bar, m[1])
		}
		if !strings.Contains(lap.LoreIn(rs.shop, "memory", "show", "--id", id).OK(t).Stdout, "loading bay") {
			t.Errorf("the teammate's row %s is not readable after the sync", id)
		}
	})
}
