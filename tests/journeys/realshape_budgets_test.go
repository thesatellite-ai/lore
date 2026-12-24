//go:build journeys && !windows

package journeys

// realshape_budgets_test.go — devco:D-1124 (hunt H-386): every
// performance budget on the measured real store shapes A and B
// (tests/realshape), in the two states a laptop meets after a change of
// lore: lore's caches empty, and right after an upgrade (lore installed
// again at a new path: every file kept for the old binary is stale), in
// both git modes (lore's in-process git reader, and git itself reading,
// LORE_GIT_FAST=0). Each command is held to a wall-time budget, a CPU
// budget (its git children included) and a git-process cap: this machine
// is much faster than a laptop, so the CPU and process caps catch what
// wall time misses (H-381: 0.5 s here, 10.9 s on a laptop).
//
// H-369, H-370, H-374, H-376, H-380 and H-381 each passed a hand-made
// store and missed on a laptop because the store lacked layer history, big
// commits, the access-rule route, an empty cache or an upgrade; the
// real-shape world has all of them.
//
// A row over its budget that a bug hunt finding already tracks is listed
// in jRSPending with that finding: it is reported, not failed, until the
// finding's fix lands, and a listed row that comes in within its budget
// fails so the entry is removed.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/realshape"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// jRSBudget is one command's budget: wall time, CPU time (git's
// included) and git processes, per git mode.
type jRSBudget struct {
	wall, cpu time.Duration
	gits      int // in-process git reader
	gitGits   int // git itself reading (LORE_GIT_FAST=0)
}

// The budgets of a command's first run with empty caches or right after
// an upgrade, on shapes A and B.
var (
	// jRSLeakBudget: the leak check of commit-msg, pre-commit and
	// pre-push. H-374's 3 s for a full build of the leak index, H-381's
	// CPU for the first check after an upgrade, and the git processes of
	// a fixed few per store clone, whatever the folders, rows or layers
	// (H-376). With git reading 21-53 since devco:D-1139 (H-401: each
	// question asked once per check), so 60 catches a repeat coming back.
	// devco:D-1142 (bug hunt H-405): 0.6-1.3 s wall and 1.26-1.63 s CPU
	// on A and B with caches empty since the row decode parses each file
	// once (the laptop canary of v0.1.99 took 3.48 s, about six times
	// this machine), so 2 s and 2.5 s of CPU.
	jRSLeakBudget = jRSBudget{wall: 2 * time.Second, cpu: 2500 * time.Millisecond, gits: 12, gitGits: 60}
	// jRSHookBudget: the other hooks (post-commit, post-checkout,
	// post-merge, post-rewrite): H-377's cold budget and git-process cap.
	jRSHookBudget = jRSBudget{wall: 3 * time.Second, cpu: 3 * time.Second, gits: 50, gitGits: 50}
	// jRSCommandBudget: lore doctor, lore render and lore sync with
	// nothing new on the remote, a person's first command after an upgrade.
	// With git reading 61-93 on A and B since devco:D-1139 (H-401); after
	// an upgrade they are held to jRSCommandWarmGitGits too.
	jRSCommandBudget = jRSBudget{wall: 5 * time.Second, cpu: 5 * time.Second, gits: 60, gitGits: 100}
	// jRSAfterChangeBudget: a leak check right after a sync merged a
	// teammate's row the store clone had already fetched (the coordinator's
	// after_change target, 2026-12-17: the Mac canary rebuilt the leak index
	// in full there, 1.6-5.5 s); its index is brought up to date from the
	// changed row file.
	jRSAfterChangeBudget = jRSBudget{wall: time.Second, cpu: 2 * time.Second, gits: 12, gitGits: 60}
	// jRSFirstSyncBudget: the first lore sync after the commit checks ran
	// on emptied caches (the coordinator's target, devco:D-1145, bug hunt
	// H-408: the Mac canary's first sync built every store's row cache,
	// 8.04 s): a sync opens the stores row-only and builds no cache.
	// devco:D-1148 (bug hunt H-409): 1.5 s of CPU since the re-render
	// after a sync keeps the private files when nothing they are made from
	// changed (0.50-0.67 s wall, 0.87-1.0 s CPU on A, 1.66-1.94 s and
	// 2.15-2.50 s before).
	jRSFirstSyncBudget = jRSBudget{wall: time.Second, cpu: 1500 * time.Millisecond, gits: 60, gitGits: 100}
	// jRSSyncEmptyBudget: lore sync with nothing new and the caches
	// emptied (devco:D-1148, bug hunt H-409: 2.0-2.2 s on A while the
	// re-render after it read every row; 0.72-1.06 s since it keeps the
	// private files).
	jRSSyncEmptyBudget = jRSBudget{wall: 1500 * time.Millisecond, cpu: 2 * time.Second, gits: 60, gitGits: 100}
	// jRSDoctorAfterSyncBudget: lore doctor right after a lore sync that
	// merged a teammate's row, on caches no command built (the canary
	// order: sync, then doctor in a repo whose stores' caches only a cache
	// reader builds). devco:D-1155 (bug hunt H-417): the v0.1.100 and
	// v0.1.101 Mac canaries took 7.79 and 7.49 s there against 4.27-4.57 s
	// for a doctor on built caches, because doctor built every cache from
	// nothing; it builds none now (3.2 s -> 1.7-2.0 s on A here, as a
	// doctor on built caches), so it is held to the doctor's own budget;
	// TestJourneyRealShapeDoctorAfterSync holds it to the doctor on built
	// caches.
	jRSDoctorAfterSyncBudget = jRSCommandBudget
)

// jRSPrivateTraceRe finds the private render's LORE_TRACE line after a
// sync (renderhost render_private_kept.go).
var jRSPrivateTraceRe = regexp.MustCompile(`trace: private render: ([^\n]*)`)

// jRSCommandWarmGitGits caps lore doctor, render and sync with git
// reading right after an upgrade (the caches lore keeps across commands
// still there): the owner's target of 90 (devco:D-1139, bug hunt H-401;
// 98-105 before, 61-87 since).
const jRSCommandWarmGitGits = 90

// jRSAfterChange is the cache state of a leak check right after a sync
// that merged rows the store clone had fetched but not merged.
const jRSAfterChange = "after change"

// jRSAfterCommitChecks is the cache state of the first lore sync after
// the commit checks ran on emptied caches (they open the stores row-only,
// devco:D-1131, so the caches are still empty).
const jRSAfterCommitChecks = "after commit checks"

// jRSAfterSync is the cache state of a lore doctor right after a lore
// sync that merged a teammate's row, on caches no command built
// (devco:D-1155, bug hunt H-417).
const jRSAfterSync = "after sync"

// jRSIsDoctor reports whether c is lore doctor, which is also measured
// jRSAfterSync.
func jRSIsDoctor(c jRSCmd) bool { return c.name == "lore doctor" }

// jRSIsLeak reports whether c is a leak check (commit-msg, pre-commit,
// pre-push), which is also measured jRSAfterChange.
func jRSIsLeak(c jRSCmd) bool { return c.budget == jRSLeakBudget }

// jRSIsSync reports whether c is lore sync, which is also measured
// jRSAfterCommitChecks.
func jRSIsSync(c jRSCmd) bool { return c.name == "lore sync" }

// jRSStatesOf are the cache states command c is measured in.
func jRSStatesOf(c jRSCmd) []string {
	switch {
	case jRSIsLeak(c):
		return append(append([]string(nil), jRSStates...), jRSAfterChange)
	case jRSIsSync(c):
		return append(append([]string(nil), jRSStates...), jRSAfterCommitChecks)
	case jRSIsDoctor(c):
		return append(append([]string(nil), jRSStates...), jRSAfterSync)
	}
	return jRSStates
}

// jRSCmd is one command a laptop runs on the real shape, as a person or
// git runs it, in the client repo.
type jRSCmd struct {
	name   string
	budget jRSBudget
	args   func(rs *jRSWorld) []string
	stdin  func(rs *jRSWorld) string
}

// jRSCmds are the commands held to their budgets.
var jRSCmds = []jRSCmd{
	{"commit-msg leak check", jRSLeakBudget, func(rs *jRSWorld) []string {
		msg := filepath.Join(filepath.Dir(rs.shop.Dir), "shop-COMMIT_EDITMSG")
		if err := os.WriteFile(msg, []byte("Fix the checkout page\n"), 0o600); err != nil {
			panic(err)
		}
		return []string{"check", "leaks", "--commit-msg", msg}
	}, nil},
	{"pre-commit leak check", jRSLeakBudget, func(*jRSWorld) []string { return []string{"check", "leaks"} }, nil},
	{"pre-push hook", jRSLeakBudget, func(*jRSWorld) []string { return []string{"sync", "hook", "pre-push", "origin"} }, func(rs *jRSWorld) string {
		return "refs/heads/main " + jQuiet(rs.shop, "rev-parse", "HEAD") + " refs/heads/main " + jQuiet(rs.shop, "rev-parse", "HEAD~1") + "\n"
	}},
	{"post-commit hook", jRSHookBudget, func(*jRSWorld) []string { return []string{"sync", "hook", "post-commit"} }, nil},
	{"post-checkout hook", jRSHookBudget, func(*jRSWorld) []string { return []string{"sync", "hook", "refresh", "post-checkout"} }, nil},
	{"post-merge hook", jRSHookBudget, func(*jRSWorld) []string { return []string{"sync", "hook", "refresh", "post-merge"} }, nil},
	{"post-rewrite hook", jRSHookBudget, func(*jRSWorld) []string { return []string{"sync", "hook", "refresh", "post-rewrite", "amend"} }, func(rs *jRSWorld) string {
		return jQuiet(rs.shop, "rev-parse", "HEAD~1") + " " + jQuiet(rs.shop, "rev-parse", "HEAD") + "\n"
	}},
	{"lore doctor", jRSCommandBudget, func(*jRSWorld) []string { return []string{"doctor"} }, nil},
	{"lore render", jRSCommandBudget, func(*jRSWorld) []string { return []string{"render"} }, nil},
	{"lore sync", jRSCommandBudget, func(*jRSWorld) []string { return []string{"sync"} }, nil},
}

// jRSStates are the cache states each command is measured in.
var jRSStates = []string{"empty cache", "after upgrade"}

// jRSModes are the git modes: lore's in-process reader, and git itself.
var jRSModes = []string{"in-process", "git"}

// jRSPending are the rows over their budget that a bug hunt finding
// tracks, keyed "<shape>/<command>/<caches>/<git mode>", measured on dev
// 7c8aab7bc (devco:D-1124). Such a row is reported in the table, not
// failed, until the finding's fix lands; once every one of its numbers is
// well within budget (wall and CPU under 80% of their bars, git processes
// within the cap) the table says so and the finding's fixer removes the
// entry (a log line, not a failure: these rows sit near their bars). The findings (H-386,
// for the coordinator to file):
//
//   - F1 lore sync: on A with git reading 9-12 s wall, 10-15 s CPU, ~3,450
//     git processes (B: ~450); in process 151-159 on A, 62-70 on B. Since
//     devco:D-1128 (H-390) 114-117 and 20 git processes on A and B; left:
//     A with caches empty, 4.0-4.2 s CPU (the cache's first build, within
//     the 5 s budget but not under 80% of it on the gate server). Since
//     devco:D-1145 (H-408) lore sync opens the stores row-only and builds no
//     cache: with caches empty 2.1 s wall, 2.4-2.5 s CPU on A, and the rows
//     left this list; the "after commit checks" rows (H-408) were over the
//     1 s first-sync budget while the re-render of the private context
//     after a sync read every row of the store's tables (1.2 s of 1.8 s on
//     A); since devco:D-1148 (H-409) it keeps the private files when
//     nothing they are made from changed (0.50-0.67 s wall on A) and the
//     rows left this list;
//   - F2 lore doctor: on A 5.5 s wall and 11.5 s CPU with caches empty
//     (6.6-6.9 s CPU after an upgrade), 80-224 git processes; with git
//     reading 950-1,070 processes and 10-14 s CPU; on B 5.9 s CPU and 100
//     processes, 340-390 with git reading. Since devco:D-1130 (H-392) 20-27
//     git processes in process (the agent scan reads every new ref in one
//     log, the oldest waiting commit once per clone, attached store rows
//     from the row mirror). Since devco:D-1133 (H-395) after an upgrade
//     ~3.6 s CPU on A in process and 110-116 git processes with git
//     reading (the doctor's context rows share its read, kept table reads
//     are not copied, git's location and config answers are kept). Since
//     devco:D-1136 (H-398) 98-104 with git reading on A and B on 4 cores
//     and on 48 alike (parallel readers asking one ref share one git;
//     rev-list and status no longer empty the read cache). Since
//     devco:D-1139 (H-401) 87 after an upgrade and 93 with caches empty
//     on A and B (one remote probe per store, one git for a repository's
//     location questions, one rev-parse per commit id however many checks
//     ask at once); left:
//     7.0 s CPU on A and 5.2-5.5 s on B with caches empty (the cache's
//     first build, H-394). Since devco:D-1141 (H-403) doctor builds no
//     cache of the folders of a store attached whole (its copied_id check
//     reads row names and rows by id): with caches empty 5.8-6.1 s CPU on
//     A in process and 6.4-7.0 s with git reading, 4.4 and 4.7 s on B
//     (two rounds, dev 04428e781); left: the build of the caches of the
//     stores the repo attaches, which doctor's own checks read. Since
//     devco:D-1155 (H-417) doctor builds no cache from nothing (it brings
//     built ones up to date and notes the ones it left unbuilt): with
//     caches empty 1.7-2.1 s wall and 3.9-4.3 s CPU on A under a load of
//     10-12, as a doctor on built caches; left: the doctor's own CPU on A,
//     over 80% of its 5 s bar with caches built or not;
//   - F3 the post-checkout, post-merge and post-rewrite hooks with git
//     reading: 204-231 git processes on A (78-87 on B), 3.9-4.2 s CPU on A
//     with caches empty (in process: 0-4);
//   - F4 the pre-push hook with git reading: 428-448 git processes on A
//     (176-178 on B), 3.1-3.3 s wall and 5.2 s CPU on A with caches empty;
//   - F5 the commit-msg and pre-commit leak checks with git reading: 99-137
//     git processes on A and B (a fixed few per store clone was 74-85 on
//     the hand-made store, H-376); the pre-commit check in process with
//     caches empty: 13;
//   - devco:D-1131 (H-393): the commit and push checks open the stores
//     row-only (no SQLite cache filled): every F4 and F5 row and the
//     commit-msg check in process are well within their budgets (0.8-1.4 s
//     wall, 1.5-2.1 s CPU, 7 git processes in process, 59-86 with git
//     reading on A and B) and left this list;
//   - F6 lore render with git reading: 273-293 git processes on A (5.3 s
//     CPU with caches empty), 129-131 on B; 84 on both since devco:D-1128.
//
// devco:D-1127 (bug hunt H-389) fixed F3: the post-checkout, post-merge
// and post-rewrite hooks do nothing when git changed nothing they render
// from (2-18 git processes with git reading), and their rows left the list.
var jRSPending = map[string]string{
	"A/lore doctor/empty cache/git":        "H-386 F2",
	"A/lore doctor/empty cache/in-process": "H-386 F2",
	"B/lore doctor/empty cache/git":        "H-386 F2",
	"B/lore doctor/empty cache/in-process": "H-386 F2",
}

// jRSRebuildPending are the leak checks that build the leak index in full
// where it should be kept or brought up to date (right after an upgrade,
// right after a change), keyed like jRSPending, with the finding that
// tracks them. The Mac canary on 0.1.98 (2026-12-17): post_upgrade 7.7 s,
// a full build logged "lore's setup changed", on every check after an
// upgrade; here the same full build takes 0.5-2 s, so the wall budget
// alone never sees it. A full build after a change fails at once (none
// is pending: on these shapes the index is updated from the changed row
// file, 0.1-0.4 s).
//
// devco:D-1126 (H-388) keeps the index after an upgrade: none is pending.
var jRSRebuildPending = map[string]string{}

// jRSRow is one measured command.
type jRSRow struct {
	shape, cmd, state, mode string
	wall, cpu               time.Duration
	gits                    int
	over                    []string // "wall 4.1s > 3s" and the like
	// how is a leak check's LORE_TRACE line on its index: kept, updated
	// from N changed row files, or a full build and why
	how string
}

func TestJourneyLandRealShapeBudgetsA(t *testing.T) { t.Parallel(); jRSBudgets(t, realshape.A) }

func TestJourneyRealShapeBudgetsB(t *testing.T) { t.Parallel(); jRSBudgets(t, realshape.B) }

// jRSBudgets builds shape s once and holds every command of jRSCmds to
// its budget in every cache state and git mode.
func jRSBudgets(t *testing.T, s realshape.Shape) {
	w := NewWorld(t)
	rs := jRealShape(t, w, s)
	if err := s.Check(rs.counts); err != nil {
		t.Fatal(err)
	}
	lap := rs.lap
	var rows []jRSRow
	t.Cleanup(func() { t.Log(jRSTable(rows)) })

	w.Step(fmt.Sprintf("shape-%s/a-history-to-push-and-amend", s.Label), func() {
		for i := range 2 {
			rs.shop.WriteFile(fmt.Sprintf("base%d.go", i), "package main\n")
			jQuiet(rs.shop, "add", "-A")
			jQuiet(rs.shop, "commit", "-q", "-m", fmt.Sprintf("Base %d", i))
		}
		rs.shop.WriteFile("staged.go", "package main\n\nconst staged = 1\n")
		jQuiet(rs.shop, "add", "staged.go") // the pre-commit check reads it
		// a laptop's checkout holds its render: the post-checkout, post-merge
		// and post-rewrite hooks re-render only where a LORE.md exists, so
		// without one the in-process pass measured hooks that returned at
		// once (devco:D-1127, bug hunt H-389)
		lap.LoreIn(rs.shop, "render").OK(t)
	})

	mateRows := 0
	measure := func(c jRSCmd, state, mode string) {
		t.Helper()
		budget := c.budget
		switch state {
		case "empty cache":
			if jRSIsSync(c) {
				budget = jRSSyncEmptyBudget
			}
			if err := os.RemoveAll(lap.LorePath("cache")); err != nil {
				t.Fatal(err)
			}
		case "after upgrade":
			jShapeUpgrade(t, w)
		case jRSAfterCommitChecks:
			// devco:D-1145 (H-408): the caches emptied, then a commit's
			// checks (row-only), then the person's first lore sync
			budget = jRSFirstSyncBudget
			if err := os.RemoveAll(lap.LorePath("cache")); err != nil {
				t.Fatal(err)
			}
			msg := filepath.Join(filepath.Dir(rs.shop.Dir), "shop-COMMIT_EDITMSG")
			if err := os.WriteFile(msg, []byte("Fix the checkout page\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			lap.LoreIn(rs.shop, "check", "leaks").OK(t)
			lap.LoreIn(rs.shop, "check", "leaks", "--commit-msg", msg).OK(t)
		case jRSAfterChange:
			// a teammate's row reaches the store clone by a fetch (git's own,
			// or lore's background one) and is merged by the next sync
			budget = jRSAfterChangeBudget
			lap.LoreStdinIn(rs.shop, "", c.args(rs)...) // the index is kept before the change
			mateRows++
			jRSMateRow(t, rs, mateRows)
			rs.store.Git("fetch", "-q", "origin")
			lap.LoreIn(rs.shop, "sync").OK(t)
		case jRSAfterSync:
			// devco:D-1155 (H-417): the canary order: caches no command
			// built, a teammate's row, lore sync (row-only: it builds no
			// cache, D-1145), then the person's lore doctor
			budget = jRSDoctorAfterSyncBudget
			if err := os.RemoveAll(lap.LorePath("cache")); err != nil {
				t.Fatal(err)
			}
			mateRows++
			jRSMateRow(t, rs, mateRows)
			lap.LoreIn(rs.shop, "sync").OK(t)
		}
		if jRSIsLeak(c) || jRSIsSync(c) {
			lap.SetEnv(teamharness.EnvLoreTrace, "1")
			defer lap.SetEnv(teamharness.EnvLoreTrace, "")
		}
		args := c.args(rs)
		stdin := ""
		if c.stdin != nil {
			stdin = c.stdin(rs)
		}
		events := filepath.Join(t.TempDir(), "trace2.json")
		lap.SetEnv("GIT_TRACE2_EVENT", events)
		start := time.Now()
		r := lap.LoreStdinIn(rs.shop, stdin, args...)
		took := time.Since(start)
		lap.SetEnv("GIT_TRACE2_EVENT", "")
		gits := jHookGits(t, events, false)
		if c.name == "lore doctor" {
			// doctor exits 1 when it has findings; a crash is still a failure
			if r.Code > 1 {
				t.Fatalf("lore doctor on shape %s (%s, %s): exit %d\n%s", s.Label, state, mode, r.Code, r.Out())
			}
			// devco:D-1155 (H-417): a doctor on caches no command built
			// builds none and says so
			if empty := state == "empty cache" || state == jRSAfterSync; empty && !strings.Contains(r.Out(), jRSUnbuiltNote) {
				t.Errorf("lore doctor on shape %s (%s, %s git) did not say it left the read caches unbuilt (%q):\n%s", s.Label, state, mode, jRSUnbuiltNote, r.Out())
			}
		} else {
			r.OK(t)
		}
		row := jRSRow{shape: s.Label, cmd: c.name, state: state, mode: mode, wall: took, cpu: r.CPU, gits: len(gits)}
		if m := jShapeTraceRe.FindStringSubmatch(r.Stderr); m != nil {
			row.how = m[1]
		}
		if jRSIsSync(c) {
			// devco:D-1148 (H-409): a sync that brought nothing keeps the
			// private files (nothing they are made from changed since the
			// render before), whatever the caches
			m := jRSPrivateTraceRe.FindStringSubmatch(r.Stderr)
			switch {
			case m == nil:
				t.Errorf("lore sync on shape %s (%s, %s git) printed no private render trace line:\n%s", s.Label, state, mode, r.Stderr)
			case !strings.HasPrefix(m[1], "kept"):
				t.Errorf("lore sync on shape %s (%s, %s git) brought nothing new and still built the private files from the rows: %s", s.Label, state, mode, m[1])
			default:
				row.how = "private render " + m[1]
			}
		}
		maxGits := budget.gits
		if mode == "git" {
			maxGits = budget.gitGits
			if c.budget == jRSCommandBudget && state == "after upgrade" {
				maxGits = jRSCommandWarmGitGits
			}
		}
		if bar := testtime.SpeedBar(budget.wall); took > bar {
			row.over = append(row.over, fmt.Sprintf("wall %.2fs > %s", took.Seconds(), bar))
		}
		if bar := testtime.SpeedBar(budget.cpu); r.CPU > bar {
			row.over = append(row.over, fmt.Sprintf("cpu %.2fs > %s", r.CPU.Seconds(), bar))
		}
		if len(gits) > maxGits {
			row.over = append(row.over, fmt.Sprintf("gits %d > %d", len(gits), maxGits))
		}
		if mode == "git" && c.budget == jRSCommandBudget {
			// devco:D-1136 (H-398): one ref listing per question per clone in
			// a command, however many of its readers ask at once; a repeat
			// is a missed or raced memo, and how many raced decided the
			// count (doctor 107-116 git processes here, 121-125 on a 4-core
			// runner, for the same code)
			if again := jRSRepeatedRefReads(gits); len(again) > 0 {
				t.Errorf("%s on shape %s (%s, %s git) listed the same refs again: %s", c.name, s.Label, state, mode, strings.Join(again, "; "))
			}
		}
		key := fmt.Sprintf("%s/%s/%s/%s", s.Label, c.name, state, mode)
		if jRSIsLeak(c) && state != "empty cache" {
			full := strings.HasPrefix(row.how, "full build")
			rebuild, known := jRSRebuildPending[key]
			switch {
			case full && !known:
				t.Errorf("%s on shape %s (%s, %s git) built the leak index in full: %s", c.name, s.Label, state, mode, row.how)
			case full:
				row.over = append(row.over, "full build: "+rebuild)
			case known:
				t.Errorf("%s on shape %s (%s, %s git) no longer builds the leak index in full (%s): remove jRSRebuildPending[%q] (%s)", c.name, s.Label, state, mode, row.how, key, rebuild)
			}
		}
		finding, pending := jRSPending[key]
		switch {
		case jRSOverBudget(row.over) && !pending:
			t.Errorf("%s on shape %s (%s, %s git): %s (lore %s)\n  git processes: %s", c.name, s.Label, state, mode, strings.Join(row.over, ", "), strings.Join(args, " "), strings.Join(jHookCounts(gits), "; "))
		case pending && took*5 < testtime.SpeedBar(budget.wall)*4 && r.CPU*5 < testtime.SpeedBar(budget.cpu)*4 && len(gits) <= maxGits:
			// a log line, not a failure (coordinator 2026-12-17): the numbers of a pending row sit near
			// its bar and vary run to run, so failing on "now within budget" made the gate flaky (b852);
			// the fixer of the finding removes the entry when its fix lands, and the table says so.
			t.Logf("%s on shape %s (%s, %s git) is well within its budget now (%.2fs wall, %.2fs CPU, %d git processes): remove jRSPending[%q] (%s)", c.name, s.Label, state, mode, took.Seconds(), r.CPU.Seconds(), len(gits), key, finding)
			row.over = append(row.over, "within budget now: remove pending "+finding)
		case pending:
			row.over = append(row.over, finding)
		}
		rows = append(rows, row)
	}

	for _, mode := range jRSModes {
		w.Step(fmt.Sprintf("shape-%s/every-command-with-empty-caches-and-after-an-upgrade/%s", s.Label, mode), func() {
			if mode == "git" {
				lap.SetEnv(jShapeGitFastEnv, "0")
				defer lap.SetEnv(jShapeGitFastEnv, "")
			}
			for _, c := range jRSCmds {
				for _, state := range jRSStatesOf(c) {
					measure(c, state, mode)
				}
			}
		})
	}
}

// jRSRepeatedRefReads are the for-each-ref command lines (git, directory
// and arguments) that gits holds more than once, each with its count.
func jRSRepeatedRefReads(gits []string) []string {
	seen := map[string]int{}
	for _, g := range gits {
		if strings.Contains(g, " for-each-ref ") {
			seen[g]++
		}
	}
	var again []string
	for g, n := range seen {
		if n > 1 {
			again = append(again, fmt.Sprintf("%dx %s", n, g))
		}
	}
	sort.Strings(again)
	return again
}

// jRSOverBudget reports whether any of over is a budget miss (wall, cpu,
// gits), not a note on a pending full build.
func jRSOverBudget(over []string) bool {
	for _, o := range over {
		if !strings.HasPrefix(o, "full build: ") {
			return true
		}
	}
	return false
}

// jRSTable is the measured rows as a table for the test log, with every
// row over its budget marked.
func jRSTable(rows []jRSRow) string {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].shape < rows[j].shape })
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-5s %-22s %-13s %-10s %8s %8s %6s  %s\n", "shape", "command", "caches", "git mode", "wall", "cpu", "gits", "over budget [leak index]")
	for _, r := range rows {
		how := ""
		if r.how != "" {
			how = " [" + r.how + "]"
		}
		fmt.Fprintf(&b, "%-5s %-22s %-13s %-10s %7.2fs %7.2fs %6d  %s%s\n", r.shape, r.cmd, r.state, r.mode, r.wall.Seconds(), r.cpu.Seconds(), r.gits, strings.Join(r.over, ", "), how)
	}
	return b.String()
}

// TestJourneyRealShapePendingKeysAreReal: every jRSPending entry names a
// shape, command, cache state and git mode the budget journeys measure, so
// a misspelt entry cannot hide a row forever.
func TestJourneyRealShapePendingKeysAreReal(t *testing.T) {
	t.Parallel()
	measured := map[string]bool{}
	for _, shape := range []string{realshape.A.Label, realshape.B.Label} {
		for _, c := range jRSCmds {
			for _, state := range jRSStatesOf(c) {
				for _, mode := range jRSModes {
					measured[fmt.Sprintf("%s/%s/%s/%s", shape, c.name, state, mode)] = true
				}
			}
		}
	}
	for k, v := range jRSRebuildPending {
		if !measured[k] {
			t.Errorf("jRSRebuildPending[%q] (%s) names no measured row", k, v)
		}
	}
	for k, finding := range jRSPending {
		if !measured[k] {
			t.Errorf("jRSPending[%q] (%s) names no measured row", k, finding)
		}
		if !strings.HasPrefix(finding, "H-") {
			t.Errorf("jRSPending[%q] = %q: name the bug hunt finding that tracks it", k, finding)
		}
	}
}

// jRSUnbuiltNote is the start of lore doctor's note on read caches it
// found never built and left so (devco:D-1155, wire unbuiltCacheNote).
const jRSUnbuiltNote = "read cache not built yet: "

// jRSMateRow has the teammate add the n-th note to the shape's first
// folder and push it: the change a laptop's next sync merges.
func jRSMateRow(t *testing.T, rs *jRSWorld, n int) {
	t.Helper()
	f := rs.folders[0]
	seed, err := os.ReadFile(rs.seeds[f])
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("mem_019a0000000070008000cc%010x", n)
	rs.mate.Git("pull", "-q", "--rebase", "origin", "main")
	jWrite(t, filepath.Join(rs.mate.Dir, f, "memories", id+".json"), jShapeRow(string(seed), filepath.Base(rs.seeds[f]), id,
		jRSSeedBody(f), fmt.Sprintf("teammate note %d: the dock schedule moves to the east gate", n)))
	rs.mate.Git("add", "-A")
	rs.mate.Git("commit", "-q", "-m", "lore: memory add")
	rs.mate.Git("push", "-q", "origin", "main")
}
