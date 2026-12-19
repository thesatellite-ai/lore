//go:build journeys && !windows

package journeys

// realshape_canaryorder_test.go — devco:D-1154 (bug hunt H-416): the
// release canary of v0.1.101 failed on a laptop. In its order (warm
// commit checks, a lore sync that brings teammates' commits, the commit
// check right after it, then lore render) the check after the sync built
// the whole leak index again (0.32 s -> 1.18 s; its trace: "a store or
// folder file"): that sync brought more than one note, and any file of
// the store that was not a row file (a purge record, a README, another
// folder's _meta.json) counted as a change of what attaches. The private
// render's keys did the same with every note of a folder the repo does
// not attach (renderhost TestSyncRerenderKeepsFilesOverOtherFoldersD1154).
// Here the real-shape world runs that order with every remote behind an
// ssh host; the teammates' push holds notes in two folders and a purge
// record:
//
//	lore sync            the private context reads only the two folders
//	                     that changed (2 of N sources)
//	lore check leaks     updates the kept leak index (never a full build)
//	                     within jCanaryCheckBudget
//	lore render          within jCanaryRenderBudget; it brings the row
//	                     caches up to date (LORE_TRACE "cache refresh"),
//	                     which the hooks and the sync leave to it
//
// Measured on dev b5b0463e (v0.1.101): the check after the sync was a
// full build ("a store or folder file") and the sync read every folder
// (21 of 21); render 1.0-1.3 s here, as on v0.1.100.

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

// jCanaryCheckBudget bounds the commit check right after a sync that
// brought the teammates' commits: an update of the kept index (the trace
// line is the exact guard; here a warm check takes 0.09-0.11 s, the
// update 0.12-0.17 s, a full build of shape A 0.36-0.48 s);
// jCanaryRenderBudget bounds lore render after that sync on this machine
// (shape A renders in 1.0-1.3 s here in v0.1.100 and v0.1.101 alike; the
// v0.1.101 canary took 3.74 s on a laptop where v0.1.100 took 0.82 s).
const (
	jCanaryCheckBudget  = 300 * time.Millisecond
	jCanaryRenderBudget = 2 * time.Second
)

func TestJourneyRealShapeCanaryOrder(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	rs := jRealShape(t, w, realshape.A)
	lap := rs.lap
	msg := filepath.Join(filepath.Dir(rs.shop.Dir), "shop-COMMIT_EDITMSG")
	sshLog := filepath.Join(t.TempDir(), "ssh-calls")
	// calls returns the connections logged since the last call
	calls := func() []string {
		b, _ := os.ReadFile(sshLog) // no file yet: no call
		_ = os.Remove(sshLog)
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}

	w.Step("every-remote-is-behind-an-ssh-host", func() {
		bin := filepath.Join(t.TempDir(), "bin")
		if err := os.Mkdir(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		fakeexec.Write(t, filepath.Join(bin, "ssh"), jSharedSSH, 0o755)
		path := ""
		for _, kv := range lap.Environ() {
			if v, ok := strings.CutPrefix(kv, "PATH="); ok {
				path = v
			}
		}
		shims, rest, _ := strings.Cut(path, string(os.PathListSeparator))
		lap.SetEnv("PATH", shims+string(os.PathListSeparator)+bin+string(os.PathListSeparator)+rest)
		tmp, err := os.MkdirTemp("/tmp", "jco")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })
		lap.SetEnv("TMPDIR", tmp)
		lap.SetEnv("FAKE_SSH_LOG", sshLog)
		lap.SetEnv("FAKE_SSH_HANDSHAKE", "0.05")
		lap.SetEnv("FAKE_SSH_CALL", "0.01")
		jRouteViaSSHHost(t, rs, "gitbox")
		if err := os.WriteFile(msg, []byte("Fix the checkout page\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// the laptop's day before the upgrade: commit checks, a sync, a render
		lap.LoreIn(rs.shop, "check", "leaks", "--commit-msg", msg).OK(t)
		lap.LoreIn(rs.shop, "sync").OK(t)
		lap.LoreIn(rs.shop, "render").OK(t)
		if len(calls()) == 0 {
			t.Fatal("the fake ssh logged no call: the remotes are not behind it")
		}
	})

	w.Step("a-sync-that-brings-teammates-commits-keeps-check-and-render-fast", func() {
		jShapeUpgrade(t, w)
		lap.SetEnv(teamharness.EnvLoreTrace, "1")
		defer lap.SetEnv(teamharness.EnvLoreTrace, "")
		var table strings.Builder
		defer func() { t.Log("\n" + table.String()) }()
		// run measures one command against budget (0: no wall bar) and
		// returns lore's stderr (the trace)
		run := func(name string, budget time.Duration, args ...string) string {
			t.Helper()
			calls()
			start := time.Now()
			r := lap.LoreIn(rs.shop, args...)
			took := time.Since(start)
			fmt.Fprintf(&table, "%-14s %6.2fs (exit %d) %d ssh calls\n", name, took.Seconds(), r.Code, len(calls()))
			if r.Code != 0 {
				t.Fatalf("%s: lore %s exited %d\n%s", name, strings.Join(args, " "), r.Code, r.Out())
			}
			if bar := testtime.SpeedBar(budget); budget > 0 && took > bar {
				t.Errorf("%s: lore %s took %.2fs, budget %s\n%s", name, strings.Join(args, " "), took.Seconds(), bar, r.Stderr)
			}
			return r.Stderr
		}
		run("check", 0, "check", "leaks", "--commit-msg", msg)
		for i := 1; i <= 3; i++ {
			run(fmt.Sprintf("warm%d", i), 0, "check", "leaks", "--commit-msg", msg)
		}

		// the teammates' commits: notes in two folders, a purge record
		rs.mate.Git("pull", "-q", "--rebase", "origin", "main")
		note := func(f, id, body string) {
			seed, err := os.ReadFile(rs.seeds[f])
			if err != nil {
				t.Fatal(err)
			}
			jWrite(t, filepath.Join(rs.mate.Dir, f, "memories", id+".json"), jShapeRow(string(seed), filepath.Base(rs.seeds[f]), id, jRSSeedBody(f), body))
		}
		one, other := rs.folders[0], rs.folders[len(rs.folders)-1]
		note(one, "mem_019a0000000070008000dd0000000016", "teammate note: the loading bay opens at six")
		rs.mate.Git("add", "-A")
		rs.mate.Git("commit", "-q", "-m", "lore: memory add")
		note(other, "mem_019a0000000070008000dd0000000017", "teammate note: the east crane is serviced on mondays")
		rs.mate.Git("add", "-A")
		rs.mate.Git("commit", "-q", "-m", "lore: memory add")
		jWrite(t, filepath.Join(rs.mate.Dir, other, "_purged.json"), `{"_v":1,"ids":["mem_019a0000000070008000dd0000000099"]}`+"\n")
		rs.mate.Git("add", "-A")
		rs.mate.Git("commit", "-q", "-m", "lore: purge")
		rs.mate.Git("push", "-q", "origin", "main")

		synced := run("sync", 0, "sync")
		if m := jRSPrivateTraceRe.FindStringSubmatch(synced); m == nil || !strings.Contains(m[1], " 2 of ") {
			t.Errorf("lore sync bringing notes into two folders and a purge record built more than those folders' private context from the rows: %q\n%s", m, synced)
		} else {
			fmt.Fprintf(&table, "  private render %s\n", m[1])
		}
		after := run("after-change", jCanaryCheckBudget, "check", "leaks", "--commit-msg", msg)
		line := ""
		if m := jShapeTraceRe.FindStringSubmatch(after); m != nil {
			line = m[1]
		}
		fmt.Fprintf(&table, "  leak index %s\n", line)
		if !strings.HasPrefix(line, "updated") {
			t.Errorf("the commit check after a sync that brought two notes and a purge record did not update the kept leak index: %q\n%s", line, after)
		}
		run("warm", 0, "check", "leaks", "--commit-msg", msg)
		rendered := run("render", jCanaryRenderBudget, "render")
		if !strings.Contains(rendered, "trace: cache refresh: ") {
			t.Errorf("lore render after the sync printed no cache refresh trace (the hooks and the sync leave the caches to it):\n%s", rendered)
		}
		run("render-dry-run", jCanaryRenderBudget, "render", "--dry-run")
	})
}
