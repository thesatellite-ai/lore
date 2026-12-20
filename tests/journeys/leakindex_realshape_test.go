//go:build journeys && !windows

package journeys

// leakindex_realshape_test.go — devco:D-1126 (hunt H-388): the leak
// index a client repo's commit hooks keep, on the measured real shapes A
// and B (tests/realshape), in the three cases the laptop canary measured
// on lore 0.1.98:
//
//   - cold: the kept index gone (cache/leakindex emptied): 42.6 s on a
//     laptop, the rows of the store clones read from scratch (3.48 s on
//     v0.1.99, devco:D-1142: held to 1 s and 1.5 s of CPU here);
//   - post_upgrade: lore installed again at a new path: 7.7 s, a full
//     build because the kept index was keyed to lore's binary ("lore's
//     setup changed");
//   - after_change: a sync that merges commits the clone had already
//     fetched: 1.6-5.5 s, a full build ("a store change only a full build
//     reads") when a merged commit held a row of a table the index never
//     reads (a teammate's session), the roster, or when any branch layer
//     moved while the code branch reads one.
//
// Each case runs in both git modes and is held to wall time, CPU time
// (git's included) and git processes; post_upgrade must keep the index and
// after_change must bring it up to date, never build it in full.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/realshape"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// jLIBudget is a case's budget: the canary's wall time, a CPU bar and git
// processes per git mode.
type jLIBudget struct {
	wall, cpu     time.Duration
	gits, gitGits int
}

var (
	// jLICold: the leak index built in full (H-374's 3 s; jRSLeakBudget's
	// CPU and git processes). devco:D-1142 (bug hunt H-405): the v0.1.99
	// laptop canary took 3.48 s for it, about six times this machine, so
	// the bar here is the owner's 1 s and 1.5 s of CPU: 0.33-0.45 s and
	// 0.80-1.16 s CPU on A and B since the row decode parses each file
	// once and the clones are read and decoded at once (1.75-1.9 s CPU on
	// A before, most of it parsing each field of each row file again)
	//
	// devco:D-1172 (bug hunt H-433): the v0.1.105 laptop canary's cold
	// check took 3.02-3.55 s against v0.1.103's 2.70 s. Here v0.1.103 and
	// v0.1.105 measured the same on A (0.46-0.50 s, 0.95-0.98 s CPU, 3 git
	// processes in process and 33 with git reading), so the bars are
	// tightened to 0.8 s and 1.3 s of CPU, and the git processes held to
	// v0.1.103's count: a check that starts one more git process, or a
	// tenth more work, fails here before a canary
	//
	// devco:D-1173 (bug hunt H-434): the check opens the stores once (the
	// secret rules and the leak index on one open, a git hook's open
	// read-only, without the write gates) and gitfast reads the clone's
	// row files on a few goroutines instead of a cat-file process: A cold
	// 0.31 s, 0.78 s CPU and 2 git processes in process (0.37 s, 3 before),
	// 0.41 s with git reading; B 0.25 s. The CPU bar is 1.1 s and the git
	// processes in process 2: the cat-file process coming back fails here
	jLICold = jLIBudget{wall: 800 * time.Millisecond, cpu: 1100 * time.Millisecond, gits: 2, gitGits: 33}
	// jLIBranchFirst: a code branch's first note also builds the index in
	// full (the code branch reads other branch layers), with its own git
	// processes on v0.1.103 (2 in process, 36 with git reading); shape B
	// with git reading takes 0.72 s for it here, so its wall bar is 1 s;
	// devco:D-1173: 1 git process in process (the bulk read in gitfast)
	jLIBranchFirst = jLIBudget{wall: time.Second, cpu: 1300 * time.Millisecond, gits: 1, gitGits: 36}
	// jLIUpgrade: the first check after an upgrade keeps the index
	jLIUpgrade = jLIBudget{wall: 3 * time.Second, cpu: 3 * time.Second, gits: 12, gitGits: 90}
	// jLIChange: a check after a sync brought changes: the index brought
	// up to date from the changed files
	jLIChange = jLIBudget{wall: time.Second, cpu: time.Second, gits: 12, gitGits: 90}
)

// jLIPending are the cases over a budget that a bug hunt finding tracks,
// keyed "<shape>/<case>/<git mode>": reported, not failed, until the fix
// lands; a listed case within its budget logs that the entry can go (as
// jRSPending). Only git-process counts with git itself reading are
// over (wall and CPU are within). None is now:
//
//   - H-386 F5, the full build's open with git reading (101-120 git
//     processes, cap 90): 58 on A and B since devco:D-1131 (H-393), the
//     check's open fills no store cache;
//   - H-388 F1, a code branch's first note with git reading, which listed
//     the layer refs, asked the default branch's tip and read each layer
//     commit once per folder (171 git processes on A, 100 on B on v0.1.99):
//     devco:D-1131 reads the listing and the tip from the ref files and a
//     layer commit once per clone, 61 on A and B.
var jLIPending = map[string]string{}

func TestJourneyLeakIndexRealShapeA(t *testing.T) { t.Parallel(); jLeakIndexShape(t, realshape.A) }

func TestJourneyLeakIndexRealShapeB(t *testing.T) { t.Parallel(); jLeakIndexShape(t, realshape.B) }

// jLeakIndexShape builds shape s once and runs the three cases in both
// git modes.
func jLeakIndexShape(t *testing.T, s realshape.Shape) {
	w := NewWorld(t)
	rs := jRealShape(t, w, s)
	if err := s.Check(rs.counts); err != nil {
		t.Fatal(err)
	}
	lap, shop := rs.lap, rs.shop
	msg := filepath.Join(filepath.Dir(shop.Dir), "shop-COMMIT_EDITMSG")
	first, last := rs.folders[0], rs.folders[len(rs.folders)-1]

	// check is the commit-msg check under LORE_TRACE=1, timed, with its
	// git processes and the leak index's trace line
	check := func(mode, what string, b jLIBudget, want ...string) {
		t.Helper()
		if err := os.WriteFile(msg, []byte("Fix the checkout page\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		events := filepath.Join(t.TempDir(), "trace2.json")
		lap.SetEnv("GIT_TRACE2_EVENT", events)
		lap.SetEnv(teamharness.EnvLoreTrace, "1")
		start := time.Now()
		r := lap.LoreIn(shop, "check", "leaks", "--commit-msg", msg)
		took := time.Since(start)
		lap.SetEnv(teamharness.EnvLoreTrace, "")
		lap.SetEnv("GIT_TRACE2_EVENT", "")
		r.OK(t)
		gits := jHookGits(t, events, false)
		line := "(no leak index trace line)"
		if m := jShapeTraceRe.FindStringSubmatch(r.Stderr); m != nil {
			line = m[1]
		}
		where := fmt.Sprintf("shape %s, %s git, %s", s.Label, mode, what)
		t.Logf("%-58s %6.2fs wall %6.2fs CPU %4d git  %s", where, took.Seconds(), r.CPU.Seconds(), len(gits), line)
		if !jLIHasPrefix(line, want) {
			t.Errorf("%s: the leak index answered %q, want %s", where, line, strings.Join(want, " or "))
		}
		maxGits := b.gits
		if mode == "git" {
			maxGits = b.gitGits
		}
		if bar := testtime.SpeedBar(b.wall); took > bar {
			t.Errorf("%s: %.2fs wall, want under %s", where, took.Seconds(), bar)
		}
		if bar := testtime.SpeedBar(b.cpu); r.CPU > bar {
			t.Errorf("%s: %.2fs CPU, want under %s", where, r.CPU.Seconds(), bar)
		}
		finding, pending := jLIPending[s.Label+"/"+what+"/"+mode]
		switch {
		case len(gits) > maxGits && pending:
			t.Logf("%s: %d git processes over the cap %d, tracked by %s", where, len(gits), maxGits, finding)
		case len(gits) > maxGits:
			t.Errorf("%s: %d git processes, want at most %d: %s", where, len(gits), maxGits, strings.Join(jHookCounts(gits), "; "))
		case pending:
			// a log line, not a failure (coordinator 2026-12-17, as jRSPending): a pending row sits near its cap
			t.Logf("%s: %d git processes, within the cap %d now: remove jLIPending[%q] (%s)", where, len(gits), maxGits, s.Label+"/"+what+"/"+mode, finding)
		}
	}
	// fetched makes the store clone's newest commit one it fetched and did
	// not merge: pushed, then the clone set back one commit
	fetched := func() {
		t.Helper()
		lap.LoreIn(shop, "sync").OK(t)
		rs.store.Git("reset", "-q", "--hard", "HEAD~1")
	}

	for i, mode := range jRSModes {
		w.Step(fmt.Sprintf("shape-%s/%s-git/cold-post-upgrade-and-after-change", s.Label, mode), func() {
			if mode == "git" {
				lap.SetEnv(jShapeGitFastEnv, "0")
				defer lap.SetEnv(jShapeGitFastEnv, "")
			}
			jQuiet(shop, "checkout", "-q", "main")
			// cold: the kept index gone, the rows of the store clone read
			// from scratch
			if err := os.RemoveAll(lap.LorePath("cache", "leakindex")); err != nil {
				t.Fatal(err)
			}
			check(mode, "cold (no kept index)", jLICold, "full build (no kept index)")
			check(mode, "warm", jLIChange, "kept")

			// post_upgrade: lore installed again at a new path keeps the
			// index (0.1.98: a full build, "lore's setup changed")
			jShapeUpgrade(t, w)
			check(mode, "post_upgrade", jLIUpgrade, "kept")

			// after_change: a teammate's note, fetched, then merged
			lap.LoreIn(shop, "memory", "add", "--to", jRSOrg+"/"+first, "--body", fmt.Sprintf("the loading dock code %d is posted by the side door", i), "--yes").OK(t)
			fetched()
			check(mode, "a note fetched, not merged", jLIChange, "updated", "kept")
			lap.LoreIn(shop, "sync").OK(t)
			check(mode, "after_change: a fetched note merged", jLIChange, "updated")

			// a teammate's session row (a table the index never reads),
			// fetched, then merged: 0.1.98 built the index in full
			seed, err := os.ReadFile(rs.seeds[last])
			if err != nil {
				t.Fatal(err)
			}
			sid := fmt.Sprintf("ses_019a00000000700080000000000000%02x", i+1)
			sess := filepath.Join(filepath.Dir(filepath.Dir(rs.seeds[last])), "sessions")
			if err := os.MkdirAll(sess, 0o755); err != nil {
				t.Fatal(err)
			}
			jWrite(t, filepath.Join(sess, sid+".json"), strings.Replace(jShapeRow(string(seed), filepath.Base(rs.seeds[last]), sid, jRSSeedBody(last), "a session"), `"memories"`, `"sessions"`, 1))
			rs.store.Git("add", "-A")
			// written as another tool would: the store's own row hook is
			// not what this step measures
			rs.store.Git("-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "a session of a teammate")
			fetched()
			check(mode, "a session fetched, not merged", jLIChange, "updated", "kept")
			lap.LoreIn(shop, "sync").OK(t)
			check(mode, "after_change: a fetched session merged", jLIChange, "updated")

			// a code branch that reads a branch layer: its first note makes
			// the layer (a rebuild, once per branch), then another layer
			// moves and a sync runs: the index is kept
			branch := "feature-h388-" + mode
			jQuiet(shop, "checkout", "-q", "-b", branch)
			lap.LoreIn(shop, "memory", "add", "--to", jRSOrg+"/"+first, "--body", "the night shift swaps keys at the north gate", "--yes").OK(t)
			check(mode, "a branch's first note", jLIBranchFirst, "full build (the code branch reads other branch layers)", "updated")
			other := strings.Fields(rs.store.Git("for-each-ref", "--count=1", "--format=%(refname)", "refs/lore/layer/"))
			if len(other) == 0 {
				t.Fatal("no layer ref in the store clone")
			}
			rs.store.Git("update-ref", other[0]+"-moved-"+mode, "HEAD")
			rs.store.Git("pack-refs", "--all")
			check(mode, "after_change: another layer moved", jLIChange, "updated", "kept")
			lap.LoreIn(shop, "sync").OK(t)
			check(mode, "after_change: a sync on the branch", jLIChange, "updated", "kept")
			lap.LoreIn(shop, "memory", "add", "--to", jRSOrg+"/"+first, "--body", "the night shift logs the gate keys twice", "--yes").OK(t)
			check(mode, "after_change: the branch's next note", jLIChange, "updated")
		})
	}
}

// jLIHasPrefix reports whether line starts with one of prefixes.
func jLIHasPrefix(line string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}
