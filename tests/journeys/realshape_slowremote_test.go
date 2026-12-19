//go:build journeys && !windows

package journeys

// realshape_slowremote_test.go — devco:D-1149 (bug hunt H-410): the
// release canary on a laptop measured lore sync at 16.5 s and the second
// lore doctor at 7.8 s, where the build server's real-shape journeys
// measured well under a second: every remote there is a local directory,
// so a round trip costs nothing. Here every remote of the real-shape
// world is reached through an access rule to an ssh host that waits
// jSlowRTT per connection (a laptop's link to its git host), and the
// canary's steps run in the canary's order: an upgrade, the commit
// checks, lore sync with nothing new, lore sync bringing a teammate's
// row, a check after it, lore doctor three times. Each command is held to
// its count of connections and a wall-time budget.
//
// Measured on dev 4577bd151 (shape A, 50 ms per connection): each lore
// sync made 3 connections per store: the org lookup's fetch, an ls-remote
// for the store's HEAD branch, and the store sync's own fetch of the same
// refs again (the lookup's fetch was handed to the sync only in a read).
// Since D-1149 one: the sync takes the lookup's fetch, and that fetch
// brings the HEAD branch itself (git's followRemoteHEAD).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/fakeexec"
	"github.com/thesatellite-ai/lore/tests/realshape"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// jSlowRTT is what one connection to the slow ssh host waits before it
// runs.
const jSlowRTT = 50 * time.Millisecond

// jSlowBudget is the wall-time budget of lore sync and of lore doctor
// after a sync, with every connection jSlowRTT slow (H-410).
const jSlowBudget = 3 * time.Second

// jSlowSSH is a fake ssh: it logs the command git asks the host to run
// (git-upload-pack is a fetch or a ref listing, git-receive-pack a
// push), waits $FAKE_SSH_RTT and runs it here.
const jSlowSSH = "#!/bin/sh\nfor a; do cmd=$a; done\necho \"$cmd\" >> \"$FAKE_SSH_LOG\"\nsleep \"$FAKE_SSH_RTT\"\nexec sh -c \"$cmd\"\n"

func TestJourneyRealShapeSlowRemote(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	rs := jRealShape(t, w, realshape.A)
	lap := rs.lap
	log := filepath.Join(t.TempDir(), "ssh-calls")
	// calls returns the connections logged since the last call, one line
	// each
	calls := func() []string {
		b, _ := os.ReadFile(log) // no file yet: no call
		_ = os.Remove(log)
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}
	msg := filepath.Join(filepath.Dir(rs.shop.Dir), "shop-COMMIT_EDITMSG")

	w.Step("every-remote-is-behind-a-slow-ssh-host", func() {
		bin := fakeexec.Write(t, filepath.Join(t.TempDir(), "ssh"), jSlowSSH, 0o755)
		lap.SetEnv("GIT_SSH_COMMAND", bin)
		lap.SetEnv("GIT_SSH_VARIANT", "simple")
		lap.SetEnv("FAKE_SSH_LOG", log)
		lap.SetEnv("FAKE_SSH_RTT", fmt.Sprintf("%.3f", jSlowRTT.Seconds()))
		jRouteViaSSHHost(t, rs, "slowhost")
		// a laptop's day before the upgrade: its commit checks ran, it
		// synced, its checkout holds its render (LORE.md and the private
		// context files a sync re-renders)
		if err := os.WriteFile(msg, []byte("Fix the checkout page\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		lap.LoreIn(rs.shop, "check", "leaks", "--commit-msg", msg).OK(t)
		lap.LoreIn(rs.shop, "sync").OK(t)
		lap.LoreIn(rs.shop, "render").OK(t)
		if len(calls()) == 0 {
			t.Fatal("the fake ssh logged no call: the counts below would prove nothing")
		}
	})

	w.Step("the-canary-order-makes-one-connection-per-store", func() {
		jShapeUpgrade(t, w)
		lap.SetEnv(teamharness.EnvLoreTrace, "1")
		defer lap.SetEnv(teamharness.EnvLoreTrace, "")
		var table strings.Builder
		defer func() { t.Log("\n" + table.String()) }()
		// run measures one command: maxCalls connections at most, within
		// budget (0: no wall bar)
		run := func(name string, maxCalls int, budget time.Duration, args ...string) string {
			t.Helper()
			calls()
			start := time.Now()
			r := lap.LoreIn(rs.shop, args...)
			took := time.Since(start)
			c := calls()
			fmt.Fprintf(&table, "%-18s %6.2fs wall %6.2fs cpu %3d connections (exit %d)\n", name, took.Seconds(), r.CPU.Seconds(), len(c), r.Code)
			if r.Code > 1 || (r.Code != 0 && args[0] != "doctor") { // doctor exits 1 when it has findings
				t.Fatalf("%s: lore %s exited %d\n%s", name, strings.Join(args, " "), r.Code, r.Out())
			}
			if len(c) > maxCalls {
				t.Errorf("%s: lore %s made %d connections to the git host, want at most %d (one per store):\n  %s\n%s", name, strings.Join(args, " "), len(c), maxCalls, strings.Join(c, "\n  "), r.Stderr)
			}
			if bar := testtime.SpeedBar(budget); budget > 0 && took > bar {
				t.Errorf("%s: lore %s took %.2fs with %s per connection, budget %s", name, strings.Join(args, " "), took.Seconds(), jSlowRTT, bar)
			}
			return r.Stderr
		}
		run("cold check", 0, 0, "check", "leaks", "--commit-msg", msg)
		run("warm check", 0, 0, "check", "leaks", "--commit-msg", msg)
		out := run("sync, nothing new", 1, jSlowBudget, "sync")
		if m := jRSPrivateTraceRe.FindStringSubmatch(out); m == nil || !strings.HasPrefix(m[1], "kept") {
			t.Errorf("a sync that brought nothing built the private files from the rows again:\n%s", out)
		}
		// the canary's sync brings a teammate's row
		f := rs.folders[0]
		seed, err := os.ReadFile(rs.seeds[f])
		if err != nil {
			t.Fatal(err)
		}
		id := "mem_019a0000000070008000dd0000000001"
		rs.mate.Git("pull", "-q", "--rebase", "origin", "main")
		jWrite(t, filepath.Join(rs.mate.Dir, f, "memories", id+".json"), jShapeRow(string(seed), filepath.Base(rs.seeds[f]), id,
			jRSSeedBody(f), "teammate note: the dock schedule moves to the east gate"))
		rs.mate.Git("add", "-A")
		rs.mate.Git("commit", "-q", "-m", "lore: memory add")
		rs.mate.Git("push", "-q", "origin", "main")
		run("sync, a new row", 1, jSlowBudget, "sync")
		run("check after sync", 0, 0, "check", "leaks", "--commit-msg", msg)
		// doctor probes each store once (devco:D-1139)
		for i := 1; i <= 3; i++ {
			run(fmt.Sprintf("doctor-%d", i), 1, jSlowBudget, "doctor")
		}
	})
}

// jRouteViaSSHHost points the access rules of rs's laptop that reach the
// store and the code repo at ssh://<host>, so every git network call of
// lore goes through the ssh program git runs.
func jRouteViaSSHHost(t *testing.T, rs *jRSWorld, host string) {
	t.Helper()
	cfg := rs.lap.LorePath("config.yaml")
	was, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	via := strings.ReplaceAll(string(was), "via: "+filepath.Dir(rs.notes.Dir)+"/", "via: ssh://"+host+filepath.Dir(rs.notes.Dir)+"/")
	via = strings.ReplaceAll(via, "via: "+filepath.Dir(rs.shop.Dir)+"/", "via: ssh://"+host+filepath.Dir(rs.shop.Dir)+"/")
	if via == string(was) {
		t.Fatalf("no access rule to route through %s:\n%s", host, was)
	}
	jWrite(t, cfg, via)
}
