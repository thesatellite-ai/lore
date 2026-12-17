//go:build journeys && !windows

package journeys

// hooks_realshape_test.go — devco:D-1113 (hunt H-377): every git hook lore
// installs, on the real store shape (since devco:D-1124 real shape A of
// tests/realshape: 19 folders + the client's own, 9,974 commits with big
// and agent-signed ones, 96 open and trashed branch layers, 231 remote
// refs), with lore's caches empty, warm, and right
// after a sync brought one teammate's row, in both git modes (lore's
// in-process git reader, and git itself reading where that reader
// declines, LORE_GIT_FAST=0). H-369..H-376 fixed `lore check leaks` one
// path at a time; this journey covers the whole hook surface:
//
//   - each hook's lore command, run as git runs it, in a client repo linked
//     to the store and in an own repo whose notes live in a store folder:
//     cold <= 3 s, warm and after one synced row < 1 s, and a git-process
//     count that does not grow with folders, tables or layers. lore 0.1.96
//     opened every attached folder of the store in full after every commit
//     and push (FlushBatches: ~125 git processes per post-commit when git
//     reads, several seconds on a laptop);
//   - a batch-mode store's waiting commit is still pushed by post-commit;
//   - the real git commands (commit -m, commit --amend, rebase, push), on
//     the default branch and on a feature branch with an open branch
//     layer, timed for the table in the log (git counts processes through
//     its trace2 events: git puts its exec path first on a hook's PATH, so
//     a PATH shim never sees what lore starts there).
//
// devco:D-1115 (hunt H-379) made every hook's budget hold here, the leak
// check's (commit-msg, pre-push) and the post-rewrite remap's included
// (cold <= 1 s: it opens no store when no commit link names a rewritten
// commit), lowered the git-process cap, gave the real git commands their
// budgets, and added the steps that rebuilt the kept leak index for
// nothing: a branch switch and an unrelated LORE_* variable keep it, a
// branch that reads a layer rebuilds it, and a rewrite on a new branch
// builds no combined cache of its own.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

const (
	// jHookColdBudget is a hook's budget with lore's caches empty (the
	// first commit after an upgrade or a cache wipe).
	jHookColdBudget = 3 * time.Second
	// jHookWarmBudget is a hook's budget warm and right after a sync that
	// brought one row.
	jHookWarmBudget = time.Second
	// jHookLeakColdBudget and jHookLeakColdGitBudget are the budgets of a
	// leak check that builds its index in full (commit-msg, pre-push and
	// the git commands that run them, with caches empty or on a branch
	// that reads a layer), in-process and where git itself reads, and
	// jHookLeakColdMaxGits/jHookLeakColdCommandMaxGits their git-process
	// caps. The index build itself is ~0.5 s (devco:D-1112); the rest is
	// the first store open on that branch filling its combined read cache
	// (~2.4 s of CPU: sqlite inserts, blob reads, GC) and, on a layered
	// branch, reading the layer through git. Measured on the gate server
	// under load (devco:D-1115): in-process 3.0-4.8 s, git-reading up to
	// 7.2 s and 1,547 processes. These guard against it growing; the 3 s
	// target (jHookColdBudget) waits for a hook open that does not fill
	// that cache (devco:D-1115 LEFT).
	jHookLeakColdBudget         = 6 * time.Second
	jHookLeakColdGitBudget      = 9 * time.Second
	jHookLeakColdMaxGits        = 1300
	jHookLeakColdCommandMaxGits = 1800
	// jHookRewriteColdBudget is the post-rewrite hook's cold budget when
	// no commit link names a rewritten commit (devco:D-1115: it opened
	// every store and built the branch's combined cache, 2.5-3 s).
	jHookRewriteColdBudget = time.Second
	// jHookMaxGits is the most git processes one hook's lore command may
	// start, in either git mode: a count that does not grow with the
	// store's 220 layer refs or 40-odd tables, nor by a store open per
	// folder (lore 0.1.96: 125 for a post-commit when git itself reads;
	// 0.1.97 before devco:D-1115: up to ~2,400 for a post-rewrite;
	// measured now at most 47, warm, after one row, and cold for every
	// hook but a leak check's full build).
	jHookMaxGits = 50
	// jHookCommandMaxGits is the most git processes the lore hooks of one
	// real git command may start together, warm (a commit runs three, an
	// amend four; measured at most 99).
	jHookCommandMaxGits = 110
)

// jHook is one hook's lore command, as the hook block runs it (args) in
// the repo's top folder, with what git feeds it on stdin.
type jHook struct {
	name  string
	args  func(c *teamharness.Clone) []string
	stdin func(c *teamharness.Clone) string
}

// jHooks are the hook commands timed one by one.
var jHooks = []jHook{
	{"post-commit", func(*teamharness.Clone) []string { return []string{"sync", "hook", "post-commit"} }, nil},
	{"post-checkout", func(*teamharness.Clone) []string { return []string{"sync", "hook", "refresh", "post-checkout"} }, nil},
	{"post-merge", func(*teamharness.Clone) []string { return []string{"sync", "hook", "refresh", "post-merge"} }, nil},
	{"commit-msg", func(c *teamharness.Clone) []string {
		msg := filepath.Join(filepath.Dir(c.Dir), filepath.Base(c.Dir)+"-COMMIT_EDITMSG")
		if err := os.WriteFile(msg, []byte("Fix the checkout page\n"), 0o600); err != nil {
			panic(err)
		}
		return []string{"task", "hook", "commit-msg", "--check-leaks", msg}
	}, nil},
	{"pre-push", func(*teamharness.Clone) []string { return []string{"sync", "hook", "pre-push", "origin"} }, func(c *teamharness.Clone) string {
		// one commit the remote lacks, as a push of the last commit sends
		return "refs/heads/main " + jQuiet(c, "rev-parse", "HEAD") + " refs/heads/main " + jQuiet(c, "rev-parse", "HEAD~1") + "\n"
	}},
	{"post-rewrite amend", func(*teamharness.Clone) []string { return []string{"sync", "hook", "refresh", "post-rewrite", "amend"} }, func(c *teamharness.Clone) string {
		return jQuiet(c, "rev-parse", "HEAD~1") + " " + jQuiet(c, "rev-parse", "HEAD") + "\n"
	}},
}

// jHookNamed is the hook of jHooks called name.
func jHookNamed(t *testing.T, name string) jHook {
	t.Helper()
	for _, h := range jHooks {
		if h.name == name {
			return h
		}
	}
	t.Fatalf("no hook %q in jHooks", name)
	return jHook{}
}

// jHookRunsLeakCheck reports whether a hook, or a git command (named by
// the hooks it runs), runs the leak check.
func jHookRunsLeakCheck(name string) bool {
	return strings.Contains(name, "commit-msg") || strings.Contains(name, "pre-push") || strings.Contains(name, "--amend")
}

// jHookLimits are the time budget and git-process cap of a hook or git
// command (command) in a cache state and git mode; full is a leak check
// that builds its index in full (cold caches, or a branch that reads a
// layer).
func jHookLimits(name, state, mode string, command, full bool) (time.Duration, int) {
	switch {
	case full || (state == "cold" && jHookRunsLeakCheck(name)):
		gits := jHookLeakColdMaxGits
		if command {
			gits = jHookLeakColdCommandMaxGits
		}
		if mode == "git" {
			return jHookLeakColdGitBudget, gits
		}
		return jHookLeakColdBudget, gits
	case command && state == "cold":
		return jHookRewriteColdBudget, jHookCommandMaxGits // a cold rebase (post-commit, post-rewrite): measured 0.7 s, 36
	case command:
		return jHookWarmBudget, jHookCommandMaxGits
	case state == "cold" && strings.HasPrefix(name, "post-rewrite"):
		return jHookRewriteColdBudget, jHookMaxGits
	case state == "cold":
		return jHookColdBudget, jHookMaxGits
	}
	return jHookWarmBudget, jHookMaxGits
}

// jHookCase is one real git command that runs lore's hooks.
type jHookCase struct {
	name string
	run  func(c *teamharness.Clone, n int) teamharness.Result
}

// jQuiet runs git in c with hooks off: the set-up around a timed command.
func jQuiet(c *teamharness.Clone, args ...string) string {
	return c.Git(append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
}

// jHookCases are the git commands a person runs every day, each running
// the lore blocks of one or more hooks; n makes each run's files and
// branch names unique, and set-up runs with hooks off, so only the named
// command's hooks are timed.
var jHookCases = []jHookCase{
	{"git commit -m (pre-commit, commit-msg, post-commit)", func(c *teamharness.Clone, n int) teamharness.Result {
		c.WriteFile(fmt.Sprintf("a%d.go", n), fmt.Sprintf("package main\n\nconst a%d = %d\n", n, n))
		jQuiet(c, "add", "-A")
		return c.TryGit("commit", "-q", "-m", fmt.Sprintf("Add constant a%d", n))
	}},
	{"git commit --amend (+ post-rewrite amend)", func(c *teamharness.Clone, n int) teamharness.Result {
		return c.RewriteGit("commit", "-q", "--amend", "-m", fmt.Sprintf("Reworded commit %d", n))
	}},
	{"git rebase (post-commit, post-rewrite rebase)", func(c *teamharness.Clone, n int) teamharness.Result {
		back := jQuiet(c, "rev-parse", "--abbrev-ref", "HEAD")
		jQuiet(c, "checkout", "-q", "-b", fmt.Sprintf("rebase-%d", n), "HEAD~1")
		c.WriteFile(fmt.Sprintf("r%d.go", n), "package main\n")
		jQuiet(c, "add", "-A")
		jQuiet(c, "commit", "-q", "-m", "rebased work")
		r := c.RewriteGit("rebase", "-q", back)
		jQuiet(c, "checkout", "-q", back)
		return r
	}},
	{"git push (pre-push)", func(c *teamharness.Clone, _ int) teamharness.Result {
		return c.TryGit("push", "-q", "origin", "HEAD")
	}},
}

func TestJourneyHooksRealShapeStayFast(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ada := w.Persona("Ada Lund", "ada@acme.example")
	lap := ada.Laptop()
	desk := ada.NewLaptop("desk") // the teammate side: another clone of the store
	notes := w.Remote("github.com/acme-co/notes")
	shop := lap.Clone(w.Remote("github.com/globex/shop"), "shop")
	app := jPlainRepo(t, lap, w.Remote("github.com/acme-co/app"), filepath.Join(lap.Home, "work", "app"))
	idRe := regexp.MustCompile(`mem_[0-9a-f]{32}`)
	var store, mate *teamharness.Clone
	seeds := map[string]string{}
	repos := []struct {
		name string
		c    func() *teamharness.Clone
	}{{"client repo", func() *teamharness.Clone { return shop }}, {"own repo", func() *teamharness.Clone { return app }}}

	var table []jHookRow
	t.Cleanup(func() { t.Log(jHookTable(table)) })
	// traced runs f with git's trace2 events written to a fresh file and
	// returns the git processes lore started (nested: below a git command;
	// direct: every one)
	traced := func(nested bool, f func()) []string {
		t.Helper()
		events := filepath.Join(t.TempDir(), "trace2.json")
		lap.SetEnv("GIT_TRACE2_EVENT", events)
		defer lap.SetEnv("GIT_TRACE2_EVENT", "")
		f()
		return jHookGits(t, events, nested)
	}
	within := func(what string, took time.Duration, gits []string, budget time.Duration, maxGits int) {
		t.Helper()
		if bar := testtime.SpeedBar(budget); took > bar {
			t.Errorf("%s took %s on a store of %d commits and %d layer refs, want under %s", what, took, jShapeCommits, jShapeLayers+jShapeTrash, bar)
		}
		if len(gits) > maxGits {
			t.Errorf("%s started %d git processes, want at most %d:\n  %s", what, len(gits), maxGits, strings.Join(jHookCounts(gits), "\n  "))
		}
	}
	// hook runs one hook's lore command as git runs it
	hook := func(repo string, c *teamharness.Clone, mode, state string, h jHook) {
		t.Helper()
		var r teamharness.Result
		var took time.Duration
		args := h.args(c)
		stdin := ""
		if h.stdin != nil {
			stdin = h.stdin(c)
		}
		gits := traced(false, func() {
			start := time.Now()
			r = lap.LoreStdinIn(c, stdin, args...)
			took = time.Since(start)
		})
		r.OK(t)
		what := fmt.Sprintf("the %s hook (lore %s) in the %s (%s git, %s caches)", h.name, strings.Join(args[:min(len(args), 4)], " "), repo, mode, state)
		budget, maxGits := jHookLimits(h.name, state, mode, false, false)
		within(what, took, gits, budget, maxGits)
		table = append(table, jHookRow{repo, mode, state, "hook " + h.name, took, len(gits)})
	}
	n := 0
	// command runs one real git command and times its hooks together
	command := func(repo string, c *teamharness.Clone, mode, state string, k jHookCase) {
		t.Helper()
		n++
		var r teamharness.Result
		var took time.Duration
		gits := traced(true, func() {
			start := time.Now()
			r = k.run(c, n)
			took = time.Since(start)
		})
		if r.Code != 0 {
			t.Fatalf("%s in the %s (%s, %s): exit %d\n%s%s", k.name, repo, mode, state, r.Code, r.Stdout, r.Stderr)
		}
		budget, maxGits := jHookLimits(k.name, state, mode, true, repo == "client repo, open layer" && state == "cold")
		within(fmt.Sprintf("%s in the %s (%s git, %s caches)", k.name, repo, mode, state), took, gits, budget, maxGits)
		table = append(table, jHookRow{repo, mode, state, k.name, took, len(gits)})
	}
	wipe := func() {
		t.Helper()
		if err := os.RemoveAll(lap.LorePath("cache")); err != nil {
			t.Fatal(err)
		}
	}
	// oneRow is a teammate's note pushed to the store, then synced here
	rows := 0
	oneRow := func() {
		t.Helper()
		rows++
		mate.Git("pull", "-q", "--rebase", "origin", "main")
		seed, err := os.ReadFile(seeds["client04"])
		if err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("mem_019a0000000070008000bb%010x", rows)
		jWrite(t, filepath.Join(mate.Dir, "client04", "memories", id+".json"), jShapeRow(string(seed), filepath.Base(seeds["client04"]), id,
			"seed note of folder client04 about the quarterly plan", fmt.Sprintf("teammate note %d: the dock schedule moves to the east gate", rows)))
		mate.Git("add", "-A")
		mate.Git("commit", "-q", "-m", "lore: memory add")
		mate.Git("push", "-q", "origin", "main")
		lap.LoreIn(shop, "sync").OK(t)
	}
	inMode := func(mode string, f func()) {
		t.Helper()
		if mode == "git" {
			lap.SetEnv(jShapeGitFastEnv, "0")
			defer lap.SetEnv(jShapeGitFastEnv, "")
		}
		f()
	}

	w.Step("day1/an-org-store-with-22-folders-a-client-repo-and-an-own-repo", func() {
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
		lap.LoreIn(app, "init", "--non-interactive", "--name=app").OK(t)
		lap.LoreIn(app, "org", "link", "--org", jShapeOrg, "--project", "app", "--own", "--default", "--yes").OK(t)
		app.CommitAll("lore files")
		lap.LoreIn(app, "sync").OK(t)
		store = &teamharness.Clone{A: lap.Actor, Dir: filepath.Dir(filepath.Dir(filepath.Dir(seeds["client01"])))}
	})

	w.Step("day2/years-of-history-and-branch-layers-arrive", func() {
		jShapeHistory(t, store.Dir, seeds)
		store.Git("reset", "-q", "--hard", "main")
		store.Git("push", "-q", "origin", "main", "+refs/lore/layer/*:refs/lore/layer/*", "+refs/lore/layer-trash/*:refs/lore/layer-trash/*")
		jShapeTopUp(t, notes.Dir)
		lap.LoreIn(shop, "sync").OK(t)
		mate = desk.Clone(notes, "notes")
		for _, rp := range repos {
			for _, h := range []string{"commit-msg", "post-commit", "post-checkout", "post-merge", "post-rewrite", "pre-push"} {
				if b, err := os.ReadFile(filepath.Join(rp.c().Dir, ".git", "hooks", h)); err != nil || !strings.Contains(string(b), "lore") {
					t.Fatalf("the %s has no lore block in its %s hook (%v)", rp.name, h, err)
				}
			}
			for i := range 2 { // a history to amend and rebase on
				rp.c().WriteFile(fmt.Sprintf("base%d.go", i), "package main\n")
				jQuiet(rp.c(), "add", "-A")
				jQuiet(rp.c(), "commit", "-q", "-m", fmt.Sprintf("Base %d", i))
			}
		}
	})

	for _, mode := range []string{"in-process", "git"} {
		w.Step("day3/every-hook-alone-cold-warm-and-after-one-row/"+mode, func() {
			inMode(mode, func() {
				for _, rp := range repos {
					c := rp.c()
					for _, h := range jHooks {
						wipe()
						hook(rp.name, c, mode, "cold", h)
						hook(rp.name, c, mode, "warm", h)
						hook(rp.name, c, mode, "warm", h) // the first warm run may still settle a cache
						oneRow()
						hook(rp.name, c, mode, "one row", h)
					}
				}
			})
		})
		w.Step("day3/the-real-git-commands/"+mode, func() {
			inMode(mode, func() {
				for _, rp := range repos {
					for _, k := range jHookCases {
						wipe()
						command(rp.name, rp.c(), mode, "cold", k)
						command(rp.name, rp.c(), mode, "warm", k)
					}
				}
			})
		})
	}

	w.Step("day4/a-feature-branch-with-an-open-layer", func() {
		shop.Git("checkout", "-q", "-b", "feat/checkout")
		lap.LoreIn(shop, "memory", "add", "--body", "the checkout redesign keeps the old coupon field for one release", "--yes").OK(t)
		if out := store.Git("for-each-ref", "--format=%(refname)", "refs/lore/layer/"); !strings.Contains(out, "feat%2Fcheckout") {
			t.Fatalf("no open layer for feat/checkout in the store clone:\n%s", out)
		}
		for _, mode := range []string{"in-process", "git"} {
			inMode(mode, func() {
				wipe()
				hook("client repo, open layer", shop, mode, "cold", jHooks[0])
				hook("client repo, open layer", shop, mode, "warm", jHooks[0])
				for _, k := range []jHookCase{jHookCases[0], jHookCases[3]} {
					wipe()
					command("client repo, open layer", shop, mode, "cold", k)
					command("client repo, open layer", shop, mode, "warm", k)
				}
			})
		}
		shop.Git("checkout", "-q", "main")
	})

	// devco:D-1115: the kept leak index followed .git/HEAD and every LORE_*
	// variable, so each branch switch built it in full (~1 s, ~800 git
	// processes when git reads); a post-rewrite opened every store and, on
	// a new branch, built that branch's own combined cache (2.5-3 s, a new
	// ~30 MB file per branch). The index now holds across a switch between
	// branches that read no layer and is rebuilt for one that reads a layer;
	// a rewrite no link names opens no store.
	w.Step("day4/a-branch-switch-keeps-the-leak-index-and-a-rewrite-opens-no-store", func() {
		msg, rewrite := jHookNamed(t, "commit-msg"), jHookNamed(t, "post-rewrite amend")
		combined := func() int {
			ents, _ := os.ReadDir(lap.LorePath("cache", "combined")) // none yet counts 0
			return len(ents)
		}
		for _, mode := range []string{"in-process", "git"} {
			inMode(mode, func() {
				// leak runs the commit-msg hook traced and says whether it built
				// the leak index in full
				leak := func(label string, wantFull bool) {
					t.Helper()
					lap.SetEnv("LORE_TRACE", "1")
					var r teamharness.Result
					var took time.Duration
					gits := traced(false, func() {
						start := time.Now()
						r = lap.LoreStdinIn(shop, "", msg.args(shop)...)
						took = time.Since(start)
					})
					lap.SetEnv("LORE_TRACE", "")
					r.OK(t)
					line := ""
					for _, l := range strings.Split(r.Stderr, "\n") {
						if strings.Contains(l, "leak index:") {
							line = strings.TrimSpace(l)
						}
					}
					if full := strings.Contains(line, "full build"); full != wantFull {
						t.Errorf("%s (%s git): the commit-msg hook's leak index: %q, want a full build %v", label, mode, line, wantFull)
					}
					state := "warm"
					if wantFull {
						state = "cold"
					}
					budget, maxGits := jHookLimits(msg.name, state, mode, false, wantFull)
					within(fmt.Sprintf("the commit-msg hook, %s (%s git)", label, mode), took, gits, budget, maxGits)
					table = append(table, jHookRow{"client repo, switches", mode, state, "hook commit-msg: " + label, took, len(gits)})
				}
				jQuiet(shop, "checkout", "-q", "main")
				lap.LoreStdinIn(shop, "", msg.args(shop)...).OK(t) // kept on main
				plain := "feat/plain-" + mode
				jQuiet(shop, "checkout", "-q", "-b", plain)
				leak("a new branch", false)
				jQuiet(shop, "checkout", "-q", "main")
				leak("back on the default branch", false)
				lap.SetEnv("LORE_SOMETHING_ELSE", "1")
				leak("an unrelated LORE_* variable", false)
				lap.SetEnv("LORE_SOMETHING_ELSE", "")
				jQuiet(shop, "checkout", "-q", "feat/checkout")
				leak("the branch with an open layer", true)
				jQuiet(shop, "checkout", "-q", plain)
				leak("from the layered branch to one with none", true)
				jQuiet(shop, "checkout", "-q", "main")
				leak("between two branches with no layer", false)

				// an amend on a branch nobody read before: post-rewrite opens no
				// store, so no combined cache of its own appears
				jQuiet(shop, "checkout", "-q", "-b", "feat/rewrite-"+mode)
				shop.WriteFile("rewrite-"+mode+".go", "package main\n")
				jQuiet(shop, "add", "-A")
				jQuiet(shop, "commit", "-q", "-m", "work to amend")
				before := combined()
				for _, state := range []string{"cold", "warm"} {
					if state == "cold" {
						wipe()
						before = 0
					}
					hook("client repo, new branch", shop, mode, state, rewrite)
					if n := combined(); n != before {
						t.Errorf("the post-rewrite hook on a new branch (%s git, %s) left %d combined cache files, want %d: a rewrite no link names opens no store", mode, state, n, before)
					}
				}
				jQuiet(shop, "checkout", "-q", "main")
			})
		}
	})

	// the hooks still push what a batch-mode store holds: only the open
	// that learned nothing waits went away
	w.Step("day5/a-batch-mode-store-is-still-pushed-by-post-commit", func() {
		lap.LoreIn(shop, "store", "set", "--store", jShapeOrg, "--settings", "push=batch").OK(t)
		lap.LoreIn(shop, "sync").OK(t)
		lap.LoreIn(shop, "memory", "add", "--to", jShapeOrg+"/client03", "--body", "the spare forklift key hangs in the paint store", "--yes").OK(t)
		local := store.Git("rev-parse", "main")
		if remote := notes.Rev("main"); remote == local {
			t.Fatalf("a write to a batch-mode store was pushed at once; the flush below proves nothing")
		}
		jHookCases[0].run(shop, 900001).OK(t)
		if remote := notes.Rev("main"); remote != store.Git("rev-parse", "main") {
			t.Fatalf("a git commit's post-commit hook did not push the batch-mode store's waiting commit (remote %s, clone %s)", remote, store.Git("rev-parse", "main"))
		}
	})
}

// jHookGits are the git processes lore started, from git's trace2 event
// log at events: for a git command (nested), every git process below it
// (its sid nests under the top one); for a lore command, every one; less
// the ones git started itself (a child_start of a git subcommand). git
// puts its exec path first on a hook's PATH, so a PATH shim never sees
// what lore starts there.
func jHookGits(t *testing.T, events string, nested bool) []string {
	t.Helper()
	b, err := os.ReadFile(events)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	own := 0
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Event string   `json:"event"`
			SID   string   `json:"sid"`
			Argv  []string `json:"argv"`
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		switch {
		case e.Event == "start" && (!nested || strings.Contains(e.SID, "/")):
			out = append(out, strings.Join(e.Argv, " "))
		case e.Event == "child_start" && len(e.Argv) > 0 && e.Argv[0] == "git":
			own++
		}
	}
	if own > len(out) {
		own = len(out)
	}
	return out[:len(out)-own]
}

// jHookRow is one timed git command: where, in which git mode and cache
// state, how long its lore hooks took and how many git processes they
// started.
type jHookRow struct {
	repo, mode, state, hook string
	took                    time.Duration
	gits                    int
}

// jHookTable is the measured rows as a table for the test log.
func jHookTable(rows []jHookRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-24s %-11s %-8s %-52s %9s %5s\n", "repo", "git mode", "caches", "git command (lore hooks)", "wall", "gits")
	for _, r := range rows {
		fmt.Fprintf(&b, "%-24s %-11s %-8s %-52s %8.2fs %5d\n", r.repo, r.mode, r.state, r.hook, r.took.Seconds(), r.gits)
	}
	return b.String()
}

// jHookCounts groups git command lines by their first two words, most
// frequent first, to show where a hook's git processes go.
func jHookCounts(calls []string) []string {
	m := map[string]int{}
	for _, c := range calls {
		f := strings.Fields(c)
		if len(f) > 0 {
			f = f[1:] // the git binary
		}
		for len(f) > 0 && strings.HasPrefix(f[0], "-") {
			if (f[0] == "-C" || f[0] == "-c") && len(f) > 1 {
				f = f[1:]
			}
			f = f[1:]
		}
		if len(f) > 2 {
			f = f[:2]
		}
		m[strings.Join(f, " ")]++
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, fmt.Sprintf("%4d %s", v, k))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}
