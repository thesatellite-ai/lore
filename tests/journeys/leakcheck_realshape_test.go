//go:build journeys && !windows

package journeys

// leakcheck_realshape_test.go — devco:D-1106 (hunt H-370, a reopen of
// H-369): after the leak index was kept between commands, `lore check
// leaks` still took ~7 s warm and ~38 s right after a sync in a client
// repo linked to a team store of the real shape: ~10,000 notes in ~20
// folders, but also ~10,600 commits of history and ~220 open and trashed
// branch layers. H-369's journey had one commit and no layers, so it never
// saw the cost: the cache key itself opened every attached store (the
// layer reads, the commit log, the pick-up of hand edits walking every row
// file), and the secret check of the same hook opened them again. The
// check now answers a warm hook from git refs and a few files, and a cold
// one (a sync brought a teammate's note) rebuilds only from the changed
// files. This journey keeps it within the 2 s budget on that shape:
//
//   - a store of 22 folders, ~10,000 notes, 10,600+ commits and 220 layer
//     refs (open and trashed);
//   - the commit-msg and the pre-commit check, warm and cold (right after
//     a sync that brought a teammate's note), and a real git commit that
//     runs lore's commit-msg hook, each under 2 s;
//   - the teammate's note, a note written here and a row file edited by
//     hand in the store clone still block a message that quotes them, and a
//     clean message passes.
//   - devco:D-1107 (hunt H-371): a refused commit costs what a passing one
//     does: a secret in the message or a staged file, and a message quoting
//     a note, warm and right after a sync, each under 2 s within a git
//     process budget, with the refusal text unchanged (lore 0.1.95 opened
//     every store for a refused secret's audit record and hint).
//
// devco:D-1110 (hunt H-374): the first check after an upgrade, with the
// leak index cache empty, took 66 s on that shape (warm 0.3 s): the full
// build listed every table of every folder as its own store read. The
// journey now also times the full build (empty cache; and again with git
// itself reading, where no folder may be listed table by table), checks
// that a sync bringing one note reads that one file, and that each change
// only a full build reads (a policy, a metadata key, a text allow, a team)
// builds within 3 s. LORE_TRACE=1 names how the index answered.
//
// devco:D-1112 (hunt H-376): on a laptop the same first check still took
// 15.7 s: with git itself reading (a store routed through a setup's ssh
// alias was always read so), each of the 22 folders opened, refreshed and
// listed its tables with its own git processes, 404 for one check. The
// git-reading build now stays within 3 s and jShapeFallbackGits processes,
// and no git call is made per folder.
//
// devco:D-1117 (hunt H-381): the laptop still took 10.9 s for the first
// check right after an upgrade (6.8 s with only the leak index emptied)
// while this machine took 0.5 s, so a wall-time budget here never saw it.
// The full build named each of the ~10,000 notes "<commit>:<path>" and
// git walked the trees again for every one; it now reads them by blob
// id. The store carries two big batch commits (a re-signed history), a
// step checks the first check after an upgrade (lore installed again at
// a new path) in both git modes, and the full builds hold CPU budgets
// (git's included) and git-process caps beside the wall time.

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

const (
	jShapeOrg     = "acme"
	jShapeFolders = 21 // + the client's own folder: 22 attached folders
	jShapeCommits = 10600
	jShapeLayers  = 150 // open layer refs; jShapeTrash more trashed ones
	jShapeTrash   = 70
	// jShapeBatches is how many of the commits are big batch commits that
	// rewrite every third note written so far (a re-signed history),
	// devco:D-1117
	jShapeBatches = 2
	// jShapeSeedUpdated is the updated_at of the seed notes, which a batch
	// commit's version changes
	jShapeSeedUpdated = "2026-01-05T09:00:00.000000000Z"
	// jShapeBudget is H-370's budget for one check, warm or cold.
	jShapeBudget = 2 * time.Second
	// jShapeFullBudget is H-374's budget for a full build of the leak index
	// (the first check after an upgrade, and after any change only a full
	// build reads): 3 s on the real shape, the slowest laptop included.
	jShapeFullBudget = 3 * time.Second
	// jShapeIncrementalBudget is H-374's budget for a check right after a
	// sync that brought one note.
	jShapeIncrementalBudget = time.Second
	// jShapeGitFastEnv turns lore's in-process git reader off ("0").
	jShapeGitFastEnv = "LORE_GIT_FAST"
	// jShapeFallbackGits is how many git processes the first check with an
	// empty leak index may start with git itself reading (LORE_GIT_FAST=0,
	// as where the in-process reader declines): a fixed few per store
	// clone and per repo, whatever the number of folders (H-376: 404 on
	// lore 0.1.96, 74 since).
	jShapeFallbackGits = 80
	// jShapeRoutedGits is how many git processes that first check may start
	// when the store is reached through an alias (an access: rule): as
	// without one, the in-process reader answers its reads (H-376: ~325 on
	// lore 0.1.96, 6 since).
	jShapeRoutedGits = 10
	// jShapeFolderCalls is how many git calls of that check may name
	// folders of the store: the one listing of every folder's marker
	// (lore 0.1.96: one call per folder and table).
	jShapeFolderCalls = 1
	// jShapeFullCPU and jShapeFullGitCPU are the CPU time (git's
	// included) the first check with an empty leak index may spend, read
	// in process and with git reading (H-381: lore 0.1.98 read the ~10,000
	// notes by path, 2.4 s and 2.7 s; 1.6 s and 1.8 s since).
	jShapeFullCPU    = 2 * time.Second
	jShapeFullGitCPU = 2300 * time.Millisecond
	// jShapeUpgradeCPU is the CPU time the first check after an upgrade
	// may spend in either git mode: the full build plus the store history
	// check the new binary replays (lore 0.1.98: 5.2-5.8 s; 3.7-3.9 s since).
	jShapeUpgradeCPU = 4500 * time.Millisecond
	// jShapeUpgradeGits and jShapeUpgradeFallbackGits cap that check's git
	// processes, in process and with git reading: a fixed few per store
	// clone, whatever the number of folders, notes or layers (measured 9
	// and 85).
	jShapeUpgradeGits         = 12
	jShapeUpgradeFallbackGits = 90
	// jShapeWarmGits is how many git processes a warm commit-msg check may
	// start: the store clone's status and the repo's config listing.
	jShapeWarmGits = 2
)

func TestJourneyLeakCheckRealShapeStaysFast(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ada := w.Persona("Ada Lund", "ada@acme.example")
	lap := ada.Laptop()
	desk := ada.NewLaptop("desk") // the teammate side: another clone of the store
	notes := w.Remote("github.com/acme-co/notes")
	shop := lap.Clone(w.Remote("github.com/globex/shop"), "shop")
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	idRe := regexp.MustCompile(`mem_[0-9a-f]{32}`)
	var store *teamharness.Clone
	seeds := map[string]string{} // folder -> its seed row file

	gits := 0 // git processes the last check started
	timed := func(args ...string) (teamharness.Result, time.Duration) {
		t.Helper()
		before := len(w.GitCalls(lap.Name))
		start := time.Now()
		r := lap.LoreIn(shop, args...)
		took := time.Since(start)
		calls := w.GitCalls(lap.Name)[before:]
		gits = len(calls)
		if os.Getenv("LORE_JOURNEY_GITLOG") != "" {
			t.Logf("%v: %s, %d git processes:\n  %s", args, took, gits, strings.Join(calls, "\n  "))
		}
		return r, took
	}
	check := func(text string) (teamharness.Result, time.Duration) {
		t.Helper()
		jWrite(t, msg, text+"\n")
		return timed("check", "leaks", "--commit-msg", msg)
	}
	preCommit := func() (teamharness.Result, time.Duration) {
		t.Helper()
		return timed("check", "leaks")
	}
	within := func(what string, took time.Duration) {
		t.Helper()
		if bar := testtime.SpeedBar(jShapeBudget); took > bar {
			t.Errorf("%s took %s on a store of %d commits and %d layer refs, want under %s", what, took, jShapeCommits, jShapeLayers+jShapeTrash, bar)
		}
	}

	// cpuWithin holds a check's CPU time (user and system, its git
	// children included) under bar: what a slower laptop pays as wall
	// time for the same work, where this machine's wall time says little
	// (H-381: 0.5 s here, 10.9 s on a laptop)
	cpuWithin := func(what string, cpu, bar time.Duration) {
		t.Helper()
		if bar = testtime.SpeedBar(bar); cpu > bar {
			t.Errorf("%s spent %s of CPU on a store of %d commits and %d layer refs, want under %s", what, cpu, jShapeCommits, jShapeLayers+jShapeTrash, bar)
		}
	}
	withinFull := func(what string, took time.Duration) {
		t.Helper()
		if bar := testtime.SpeedBar(jShapeFullBudget); took > bar {
			t.Errorf("%s took %s on a store of %d commits and %d layer refs, want under %s", what, took, jShapeCommits, jShapeLayers+jShapeTrash, bar)
		}
	}
	// traceCheck is check under LORE_TRACE=1, with the leak index's line:
	// how it answered and what it read
	traceCheck := func(text string) (teamharness.Result, time.Duration, string) {
		t.Helper()
		lap.SetEnv(teamharness.EnvLoreTrace, "1")
		defer lap.SetEnv(teamharness.EnvLoreTrace, "")
		r, took := check(text)
		m := jShapeTraceRe.FindStringSubmatch(r.Stderr)
		if m == nil {
			t.Fatalf("no leak index trace line in:\n%s", r.Out())
		}
		return r, took, m[1]
	}
	// wantFullBuild checks a full build's trace line: every indexed
	// folder came from one read of the one store clone, none was listed
	// table by table, and the notes were all read
	wantFullBuild := func(line, why string) {
		t.Helper()
		m := jShapeFullRe.FindStringSubmatch(line)
		if m == nil || m[1] != why {
			t.Fatalf("want a full build (%s) of the leak index, got: %s", why, line)
		}
		files, _ := strconv.Atoi(m[2])
		if files < jShapeCommits*9/10 || m[3] != "1" || m[4] != "0" {
			t.Errorf("a full build read %s row files from %s store clones and listed %s store tables one by one, want ~%d files from 1 clone and none listed: %s",
				m[2], m[3], m[4], jShapeCommits, line)
		}
	}

	w.Step("day1/an-org-store-with-22-folders-and-a-linked-client-repo", func() {
		lap.LoreIn(shop, "store", "init", "--name", jShapeOrg, "--url", notes.SSHURL(), "--yes").OK(t)
		lap.LoreIn(shop, "org", "create", "--org", jShapeOrg, "--store", notes.SSHURL(), "--own", "github.com/acme-co/*",
			"--key", "human:ada@acme.example", "--name", "Ada Lund", "--yes").OK(t)
		for i := 1; i <= jShapeFolders; i++ {
			f := fmt.Sprintf("client%02d", i)
			lap.LoreIn(shop, "store", "folder", "add", jShapeOrg, f).OK(t)
			out := lap.LoreIn(shop, "memory", "add", "--to", jShapeOrg+"/"+f, "--body", "seed note of folder "+f+" about the quarterly plan", "--yes").OK(t)
			id := idRe.FindString(out.Out())
			if id == "" {
				t.Fatalf("no memory id in: %s", out.Out())
			}
			seeds[f] = strings.TrimSpace(lap.LoreIn(shop, "path", "--id", id).OK(t).Stdout)
		}
		lap.LoreIn(shop, "store", "folder", "add", jShapeOrg, "shop").OK(t)
		lap.LoreIn(shop, "org", "link", "--org", jShapeOrg, "--project", "shop", "--yes").OK(t)
		store = &teamharness.Clone{A: lap.Actor, Dir: filepath.Dir(filepath.Dir(filepath.Dir(seeds["client01"])))}
	})

	w.Step("day2/years-of-history-and-220-branch-layers-arrive", func() {
		jShapeHistory(t, store.Dir, seeds)
		store.Git("reset", "-q", "--hard", "main")
		store.Git("push", "-q", "origin", "main", "+refs/lore/layer/*:refs/lore/layer/*", "+refs/lore/layer-trash/*:refs/lore/layer-trash/*")
		lap.LoreIn(shop, "sync").OK(t)
		if n := strings.Count(store.Git("for-each-ref", "refs/lore/"), "\n") + 1; n < jShapeLayers+jShapeTrash {
			t.Fatalf("the store clone holds %d layer refs, want %d", n, jShapeLayers+jShapeTrash)
		}
	})

	w.Step("day3/warm-and-cold-checks-stay-within-2s", func() {
		r, _ := check("Warm the caches of this repo")
		r.OK(t) // the first command builds the store caches
		r, warm := check("Fix the checkout page")
		r.OK(t)
		within("a warm lore check leaks --commit-msg", warm)
		// a warm check reads the store clone with one git status and opens
		// no store (lore 0.1.94: 4 processes, every store opened)
		if gits > jShapeWarmGits {
			t.Errorf("a warm lore check leaks --commit-msg started %d git processes, want at most %d", gits, jShapeWarmGits)
		}
		jWrite(t, filepath.Join(shop.Dir, "main.go"), "package main\n\nfunc main() {}\n")
		shop.Git("add", "main.go")
		r, warmPre := preCommit()
		r.OK(t)
		within("a warm lore check leaks (pre-commit)", warmPre)
		if gits > jShapeWarmGits+2 { // + the two reads of the staged files
			t.Errorf("a warm lore check leaks (pre-commit) started %d git processes, want at most %d", gits, jShapeWarmGits+2)
		}

		// a teammate's note arrives with a sync: the next check is cold
		mate := desk.Clone(notes, "notes")
		teammate := "the harbor warehouse vendor is paid one week late on purpose every quarter"
		row := filepath.Join(mate.Dir, "client04", "memories", "mem_019a0000000070008000aa00000000b7.json")
		seed, err := os.ReadFile(seeds["client04"])
		if err != nil {
			t.Fatal(err)
		}
		jWrite(t, row, jShapeRow(string(seed), filepath.Base(seeds["client04"]), "mem_019a0000000070008000aa00000000b7", "seed note of folder client04 about the quarterly plan", teammate))
		mate.Git("add", "-A")
		mate.Git("commit", "-q", "-m", "lore: memory add")
		mate.Git("push", "-q", "origin", "main")
		lap.LoreIn(shop, "sync").OK(t)
		r, cold, line := traceCheck("Fix the checkout page again")
		r.OK(t)
		within("a cold lore check leaks --commit-msg (right after a sync)", cold)
		// H-374: the sync brought one row file, and only that file is read
		if line != "updated, 1 changed row files read" {
			t.Errorf("after a sync that brought one note the leak index was not updated from that file alone: %s", line)
		}
		if bar := testtime.SpeedBar(jShapeIncrementalBudget); cold > bar {
			t.Errorf("a check right after a sync that brought one note took %s, want under %s", cold, bar)
		}
		r, _ = check("Note: " + teammate)
		r.Refused(t, "E_LEAK_BLOCKED")

		lap.LoreIn(shop, "sync").OK(t)
		lap.LoreIn(shop, "memory", "add", "--to", jShapeOrg+"/client07", "--body", "the lighthouse cluster backup keys sit in the night desk drawer", "--yes").OK(t)
		r, coldPre := preCommit()
		r.OK(t)
		within("a cold lore check leaks (pre-commit, after a write)", coldPre)

		// a real commit: git runs lore's commit-msg hook (inside the
		// commit, as a person's commit does), right after a sync
		hook, err := os.ReadFile(filepath.Join(shop.Dir, ".git", "hooks", "commit-msg"))
		if err != nil || !strings.Contains(string(hook), "lore check leaks") {
			t.Fatalf("the client repo has no commit-msg hook running lore check leaks (%v):\n%s", err, hook)
		}
		lap.LoreIn(shop, "sync").OK(t)
		start := time.Now()
		shop.Git("commit", "-q", "-m", "Add the entry point")
		commit := time.Since(start)
		within("a git commit in the client repo (its commit-msg hook)", commit)
		t.Logf("lore check leaks on %d commits, %d layer refs: warm msg %s, warm pre-commit %s, cold msg %s, cold pre-commit %s, git commit %s",
			jShapeCommits, jShapeLayers+jShapeTrash, warm, warmPre, cold, coldPre, commit)
	})

	w.Step("day3/the-first-check-after-an-upgrade-reads-each-folder-once", func() {
		// H-374: an upgrade (or a change of the cache's format) leaves the
		// leak index cache empty, so the next check builds it in full
		if err := os.RemoveAll(lap.LorePath("cache", "leakindex")); err != nil {
			t.Fatal(err)
		}
		r, full, line := traceCheck("Fix the checkout page after the upgrade")
		r.OK(t)
		withinFull("the first lore check leaks --commit-msg with an empty leak index cache", full)
		wantFullBuild(line, "no kept index")
		// H-381: and its CPU, git's included (a laptop pays it as wall time)
		cpuWithin("the first lore check leaks --commit-msg with an empty leak index cache", r.CPU, jShapeFullCPU)
		fullCPU := r.CPU

		// the same build with git itself reading (where the in-process
		// reader declines): the notes come from one listing of the clone,
		// never one listing per folder and table (lore 0.1.95: ~1,400 git
		// processes for one check, 66 s on a laptop)
		if err := os.RemoveAll(lap.LorePath("cache", "leakindex")); err != nil {
			t.Fatal(err)
		}
		lap.SetEnv(jShapeGitFastEnv, "0")
		lists := len(w.GitCalls(lap.Name, "ls-tree"))
		all := len(w.GitCalls(lap.Name))
		r, gitReading, line := traceCheck("Fix the checkout page after the upgrade, git reading")
		lap.SetEnv(jShapeGitFastEnv, "")
		r.OK(t)
		wantFullBuild(line, "no kept index")
		withinFull("the first lore check leaks --commit-msg with an empty leak index cache, git reading", gitReading)
		for _, c := range w.GitCalls(lap.Name, "ls-tree")[lists:] {
			if strings.Contains(c, "/memories") {
				t.Errorf("a full build of the leak index listed a folder's notes table by table: %s", c)
				break
			}
		}
		// H-376: with git reading, the check's git processes do not grow
		// with the store's folders: no call per folder, and the whole
		// check stays within jShapeFallbackGits (lore 0.1.96: 404, each
		// folder's open, cache refresh and table listings its own processes;
		// 15.7 s on a laptop)
		if gits > jShapeFallbackGits {
			t.Errorf("the first lore check leaks --commit-msg with git reading started %d git processes, want at most %d", gits, jShapeFallbackGits)
		}
		var perFolder []string // calls naming folders: one per clone may name them all
		for _, c := range w.GitCalls(lap.Name)[all:] {
			if jShapeFolderRe.MatchString(c) {
				perFolder = append(perFolder, c)
			}
		}
		if len(perFolder) > jShapeFolderCalls {
			t.Errorf("a check with git reading ran %d git calls naming folders of the store, want at most %d (one per store clone, not per folder):\n  %s",
				len(perFolder), jShapeFolderCalls, strings.Join(perFolder, "\n  "))
		}
		cpuWithin("the first lore check leaks --commit-msg with an empty leak index cache, git reading", r.CPU, jShapeFullGitCPU)
		t.Logf("H-376 git reading: %s, %s CPU, %d git processes", gitReading, r.CPU, gits)
		t.Logf("H-374 full build of the leak index on %d commits, %d layer refs: %s, %s CPU (%s)", jShapeCommits, jShapeLayers+jShapeTrash, full, fullCPU, line)
	})

	// H-381 (devco:D-1117): right after an upgrade every kept file named
	// for the old binary is stale (the leak index, the store history
	// checks, the folder caches), and the first check paid for all of
	// them: 10.9 s on a laptop (6.8 s with only the leak index emptied)
	// while this machine took 0.5 s. Wall time here says little about a
	// laptop, so the step also holds the check's CPU time (its git
	// children included) and its git processes, in both git modes.
	w.Step("day3/the-first-check-after-an-upgrade-stays-within-3s", func() {
		for _, gitReading := range []bool{false, true} {
			jShapeUpgrade(t, w)
			if err := os.RemoveAll(lap.LorePath("cache", "leakindex")); err != nil {
				t.Fatal(err)
			}
			if gitReading {
				lap.SetEnv(jShapeGitFastEnv, "0")
			}
			replay := filepath.Join(store.Dir, ".git", jShapeReplayFile)
			kept, kerr := os.Stat(replay)
			if kerr != nil {
				t.Fatalf("the store clone keeps no replay of its history before the upgrade: %v", kerr)
			}
			r, took, line := traceCheck(fmt.Sprintf("Fix the checkout page after the upgrade (git reading %v)", gitReading))
			lap.SetEnv(jShapeGitFastEnv, "")
			r.OK(t)
			wantFullBuild(line, "no kept index")
			what := fmt.Sprintf("the first lore check leaks --commit-msg after an upgrade (git reading %v)", gitReading)
			// H-384 (devco:D-1122): the hook reads with the replay the
			// earlier lore kept; it replays no history and writes no replay
			if m := jShapeReplaysRe.FindStringSubmatch(r.Stderr); m == nil || m[1] != "0" {
				t.Errorf("%s replayed the store's whole history (want none, the earlier lore's replay is kept): %v", what, m)
			}
			if now, err := os.Stat(replay); err != nil || !now.ModTime().Equal(kept.ModTime()) {
				t.Errorf("%s wrote the store clone's replay file (%v)", what, err)
			}
			withinFull(what, took)
			cpuWithin(what, r.CPU, jShapeUpgradeCPU)
			if limit := map[bool]int{false: jShapeUpgradeGits, true: jShapeUpgradeFallbackGits}[gitReading]; gits > limit {
				t.Errorf("%s started %d git processes, want at most %d", what, gits, limit)
			}
			t.Logf("H-381 first check after an upgrade (git reading %v): %s wall, %s CPU, %d git processes", gitReading, took, r.CPU, gits)
			if os.Getenv("LORE_JOURNEY_GITLOG") != "" {
				t.Logf("stderr:\n%s", r.Stderr)
			}
		}
	})

	// H-376 (devco:D-1112): a laptop that reaches the store through an ssh
	// alias (an access: rule, or a setup's account) passed that route on
	// every git call of the store, and gitfast never answered a routed
	// call: every read of every folder was a git process (lore 0.1.96: ~325
	// for this check, 15.7 s on a laptop). Only the calls that reach the
	// remote carry the route now, so the build is read in process.
	w.Step("day3/a-store-reached-through-an-alias-is-read-in-process", func() {
		cfg := lap.LorePath("config.yaml")
		was, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		// the alias stands for the same bare repo the harness reaches
		via := filepath.Dir(notes.Dir) + "/"
		jWrite(t, cfg, string(was)+"access:\n  - url: git@github.com:acme-co/\n    via: "+via+"\n")
		lap.LoreIn(shop, "sync").OK(t) // the store's fetch goes through the rule
		if err := os.RemoveAll(lap.LorePath("cache", "leakindex")); err != nil {
			t.Fatal(err)
		}
		r, took, line := traceCheck("Fix the checkout page, the store reached through an alias")
		r.OK(t)
		wantFullBuild(line, "no kept index")
		withinFull("the first lore check leaks --commit-msg with an empty leak index cache, the store reached through an alias", took)
		if gits > jShapeRoutedGits {
			t.Errorf("with the store reached through an alias the first lore check leaks --commit-msg started %d git processes, want at most %d (its reads answered in process)", gits, jShapeRoutedGits)
		}
		t.Logf("H-376 store reached through an alias: %s, %d git processes", took, gits)
		jWrite(t, cfg, string(was))
	})

	w.Step("day3/every-full-rebuild-trigger-stays-within-budget", func() {
		secret := "the north gate code rotates every monday at dawn"
		lap.LoreIn(shop, "memory", "add", "--to", jShapeOrg+"/client08", "--body", secret, "--yes").OK(t)
		r, _ := check("Note: " + secret)
		r.Refused(t, "E_LEAK_BLOCKED")
		kept := func(when string) {
			t.Helper()
			if _, _, line := traceCheck("Fix the checkout page " + when); !strings.HasPrefix(line, "kept") && !strings.HasPrefix(line, "updated") {
				t.Fatalf("%s the leak index was built again (%s), so the next check proves nothing", when, line)
			}
		}
		for _, c := range []struct {
			what string
			args []string
		}{
			{"a policy row", []string{"policy", "set", "--key", "trash.retention_days", "--value", "365", "--to", jShapeOrg + "/client05", "--yes"}},
			{"a metadata key row", []string{"meta", "add", "--name", "release_window", "--type", "text", "--to", jShapeOrg + "/client06", "--yes"}},
			{"a text allow", []string{"leaks", "allow", "--from-refusal", "--reason", "the gate rota is posted at the gate"}},
			{"a team of the roster", []string{"team", "add", "--handle", "@ops", "--name", "Ops", "--yes"}},
		} {
			kept("before " + c.what + " changes")
			lap.LoreIn(shop, c.args...).OK(t)
			r, took, line := traceCheck("Fix the checkout page after " + c.what)
			r.OK(t)
			withinFull("lore check leaks --commit-msg after "+c.what+" changed", took)
			if !strings.HasPrefix(line, "full build") {
				t.Errorf("after %s changed the leak index was not built again: %s", c.what, line)
			}
		}
		r, _ = check("Note: " + secret) // allowed above
		r.OK(t)
	})

	w.Step("day4/the-kept-index-follows-every-change-of-the-store", func() {
		r, _ := check("Copy: imported note 4711: the nightly billing worker retries the export queue")
		r.Refused(t, "E_LEAK_BLOCKED")
		r, _ = check("FYI the lighthouse cluster backup keys sit in the night desk drawer")
		r.Refused(t, "E_LEAK_BLOCKED")

		doc, err := os.ReadFile(seeds["client09"])
		if err != nil {
			t.Fatal(err)
		}
		edited := "the spare badge for the loading dock hangs behind the second fridge"
		jWrite(t, seeds["client09"], strings.Replace(string(doc), "seed note of folder client09 about the quarterly plan", edited, 1))
		r, _ = check("FYI " + edited)
		r.Refused(t, "E_LEAK_BLOCKED")

		r, _ = check("Fix the checkout page once more")
		r.OK(t)
	})

	// devco:D-1107 (hunt H-371): a refused commit costs what a passing one
	// does. Lore 0.1.95 opened every store for a refused secret check (its
	// audit record and its hint); a refused note check reads the kept index.
	w.Step("day5/a-refused-commit-stays-within-2s", func() {
		key := "AKIA" + strings.Repeat("Q", 16)
		refusedFast := func(what string, r teamharness.Result, took time.Duration, maxGits int, golden ...string) {
			t.Helper()
			r.Refused(t, "E_LEAK_BLOCKED")
			within(what, took)
			if gits > maxGits {
				t.Errorf("%s started %d git processes, want at most %d", what, gits, maxGits)
			}
			for _, g := range golden {
				if !strings.Contains(r.Out(), g) {
					t.Errorf("%s: the refusal no longer says %q:\n%s", what, g, r.Out())
				}
			}
		}
		secretSays := []string{
			"blocked, this commit carries a secret:",
			"commit message:1",
			"secret: rule aws_access_key match",
			"fix: edit the commit message and remove the value, then commit again (git commit --amend if the commit is already made)",
		}
		noteSays := []string{
			"blocked, this commit would share internal content with the client repo:",
			"commit message:1",
			"matches internal note mem_019a0000000070008000aa00000000b7 (13 words in a row; the check blocks a verbatim copy of 8 or more words)",
			"lore leaks allow --from-refusal --reason",
		}
		quote := "Note: the harbor warehouse vendor is paid one week late on purpose every quarter"

		r, took := check("Deploy with " + key)
		refusedFast("a refused lore check leaks --commit-msg (a secret, warm)", r, took, jShapeWarmGits, secretSays...)
		// + the upstream lookup and the remote's search of the quoted words
		r, took = check(quote)
		refusedFast("a refused lore check leaks --commit-msg (an internal note, warm)", r, took, jShapeWarmGits+2, noteSays...)

		lap.LoreIn(shop, "sync").OK(t)
		lap.LoreIn(shop, "memory", "add", "--to", jShapeOrg+"/client11", "--body", "the night shift rota lives in the blue binder by the loading bay", "--yes").OK(t)
		r, took = check("Deploy with " + key)
		refusedFast("a refused lore check leaks --commit-msg (a secret, after a sync and a write)", r, took, jShapeWarmGits, secretSays...)
		r, took = check(quote)
		refusedFast("a refused lore check leaks --commit-msg (an internal note, after a sync)", r, took, jShapeWarmGits+2, noteSays...)

		jWrite(t, filepath.Join(shop.Dir, "deploy.txt"), "key "+key+"\n")
		shop.Git("add", "deploy.txt")
		r, took = preCommit()
		refusedFast("a refused lore check leaks (pre-commit, a staged secret)", r, took, jShapeWarmGits+2,
			"deploy.txt:1", "secret: rule aws_access_key match", "not a secret? lore secrets allow")
		shop.Git("rm", "-q", "--cached", "deploy.txt")
	})
}

// jShapeReplaysRe finds the commit check's LORE_TRACE count of the
// whole-history replays of a store it ran (H-384: none after an upgrade).
var jShapeReplaysRe = regexp.MustCompile(`trace: store history: (\d+) whole-history replays`)

// jShapeReplayFile is the replay of its history a store clone keeps in
// its git folder (the git backend's authorityFile).
const jShapeReplayFile = "lore-authority.gob"

// jShapeTraceRe finds the leak index's LORE_TRACE line (wire leakTrace).
var jShapeTraceRe = regexp.MustCompile(`trace: leak index: ([^\n]*)`)

// jShapeFolderRe finds a git call that names one folder of the store
// (a pathspec or object name under clientNN/).
var jShapeFolderRe = regexp.MustCompile(`(^|[ :])client\d\d/`)

// jShapeFullRe takes a full build's trace line apart: why, row files,
// store clones, store tables listed one by one.
var jShapeFullRe = regexp.MustCompile(`^full build \(([^)]*)\), (\d+) row files read from (\d+) store clones, (\d+) store tables listed one by one`)

// jShapeRow is a seed row file rewritten as another note: its id and body
// replaced.
func jShapeRow(seed, seedFile, id, seedBody, body string) string {
	old := strings.TrimSuffix(seedFile, ".json")
	return strings.ReplaceAll(strings.Replace(seed, seedBody, body, 1), old, id)
}

// jShapeHistory writes, with one git fast-import into the store clone at
// dir, jShapeCommits commits on main (each a new note in one folder, every
// tenth an edit of an earlier one) and the layer refs a busy store has:
// jShapeLayers open layers and jShapeTrash trashed ones, each one commit
// on top of main that changes a note of its folder, with real trailers.
func jShapeHistory(t *testing.T, dir string, seeds map[string]string) {
	t.Helper()
	folders := make([]string, 0, len(seeds))
	for i := 1; i <= jShapeFolders; i++ {
		folders = append(folders, fmt.Sprintf("client%02d", i))
	}
	tpl := map[string]string{}
	for _, f := range folders {
		b, err := os.ReadFile(seeds[f])
		if err != nil {
			t.Fatal(err)
		}
		tpl[f] = string(b)
	}
	cmd := exec.Command("git", "-C", dir, "fast-import", "--quiet", "--done")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	bw := bufio.NewWriterSize(in, 1<<20)
	at := time.Now().Add(-jShapeCommits * 3 * time.Minute).Unix()
	rowAt := func(f string, n int, text string) (string, string) {
		seedFile := filepath.Base(seeds[f])
		seed := strings.TrimSuffix(seedFile, ".json")
		id := fmt.Sprintf("%s%012x", seed[:len(seed)-12], 0x100000+n)
		path := f + "/memories/" + id + ".json"
		return path, jShapeRow(tpl[f], seedFile, id, "seed note of folder "+f+" about the quarterly plan", text)
	}
	commit := func(ref, from, subject string, files map[string]string) {
		fmt.Fprintf(bw, "commit %s\nauthor Ada Lund <ada@acme.example> %d +0000\ncommitter Ada Lund <ada@acme.example> %d +0000\ndata %d\n%s\n", ref, at, at, len(subject), subject)
		if from != "" {
			fmt.Fprintf(bw, "from %s\n", from)
		}
		for p, body := range files {
			fmt.Fprintf(bw, "M 100644 inline %s\ndata %d\n%s\n", p, len(body), body)
		}
		at += 180
	}
	first := true
	text := map[int]string{} // each note's latest text, for the batch commits
	for i := range jShapeCommits {
		from := ""
		if first {
			from = "refs/heads/main^0"
			first = false
		}
		if i > 0 && i%(jShapeCommits/(jShapeBatches+1)) == 0 {
			// devco:D-1117 (hunt H-381): a big batch commit, as a store's
			// re-signing writes: every third note so far, its text kept
			batch := map[string]string{}
			for n, tx := range text {
				if n%3 == 0 {
					p, body := rowAt(folders[n%len(folders)], n, tx)
					batch[p] = strings.Replace(body, jShapeSeedUpdated, fmt.Sprintf("2026-02-%02dT09:00:00.000000000Z", i%28+1), 1)
				}
			}
			commit("refs/heads/main", "", "lore: re-sign the store's history", batch)
			continue
		}
		n, verb := i, "add"
		if i%10 == 9 {
			n, verb = i/2, "edit" // an edit of an earlier note
		}
		f := folders[n%len(folders)]
		text[n] = fmt.Sprintf("imported note %d: the nightly billing worker retries the export queue before deploy %d of %s (rev %d)", n, n, f, i)
		p, body := rowAt(f, n, text[n])
		commit("refs/heads/main", from, "lore: memory "+verb, map[string]string{p: body})
	}
	repoKeys := []string{branchlayer.RepoKey("github.com/acme-co/app"), branchlayer.RepoKey("github.com/acme-co/web"), branchlayer.RepoKey("github.com/acme-co/api")}
	for j := range jShapeLayers + jShapeTrash {
		f := folders[j%len(folders)]
		key := branchlayer.Key{StoreBranch: "main", Folder: f, RepoKey: repoKeys[j%len(repoKeys)], Branch: fmt.Sprintf("feat/change-%03d", j)}
		ref := key.Ref()
		if j >= jShapeLayers {
			ref = key.TrashRef(time.Unix(at, 0))
		}
		facts := branchlayer.Facts{Repo: "github.com/acme-co/app", Folder: f, Branch: key.Branch, BaseBranch: "main", Started: time.Unix(at, 0)}
		p, body := rowAt(f, 900000+j, fmt.Sprintf("layer note %d of branch %s", j, key.Branch))
		commit(ref, "refs/heads/main", "lore: memory add\n\n"+facts.Trailers(), map[string]string{p: body})
	}
	fmt.Fprint(bw, "done\n")
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("git fast-import: %v: %s", err, stderr.String())
	}
}

// jShapeUpgrade installs the lore under test again at a new path, with a
// new modification time, and runs w on it: what an upgrade leaves behind
// (every file kept for the old binary is stale, the leak index included).
func jShapeUpgrade(t *testing.T, w *World) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "lore")
	raw, err := os.ReadFile(loreBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	w.Bin = bin
}
