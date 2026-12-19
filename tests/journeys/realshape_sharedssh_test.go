//go:build journeys && !windows

package journeys

// realshape_sharedssh_test.go — devco:D-1151 (bug hunt H-412): after
// D-1149 a lore sync made one connection per store, yet every git call of
// a command still started its own ssh, and on a laptop each ssh handshake
// took 1.3-3.9 s. Here the real-shape world reaches every remote through
// an ssh host whose handshake costs jSharedHandshake and every call
// jSharedCall, with no ssh setting of the person's own (no
// GIT_SSH_COMMAND, no core.sshCommand, an ssh config without
// ControlMaster): lore's own ssh program (adapters/sshmux) makes the calls
// of the canary's order share one connection, so the whole order pays one
// handshake to the one host, and lore sync stays in its budget.
//
// Measured on dev 5a5d45fd3 + D-1149: every connection a handshake (3 to
// 4 per order of commands, one per sync); since D-1151 one for the whole
// order.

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

// jSharedHandshake and jSharedCall are what the fake ssh host costs: a new
// connection, and every call over it.
const (
	jSharedHandshake = 300 * time.Millisecond
	jSharedCall      = 50 * time.Millisecond
)

// jSharedSyncBudget bounds lore sync with nothing new beside the
// handshake it pays (a sync that opens the connection gets
// jSharedHandshake more); jSharedRowBudget bounds a sync bringing a
// teammate's row into one folder. Until devco:D-1152 (bug hunt H-413) that
// one was 3 s: 1.0 s of its 1.4-1.8 s was the private context built again
// from every store's rows after one store changed; now only the changed
// store's file is built from its rows (the trace line says 1 of N).
const (
	jSharedSyncBudget = 800 * time.Millisecond
	jSharedRowBudget  = 1200 * time.Millisecond
)

// jSharedSSH plays OpenSSH: -G prints a config with no ControlMaster; a
// connection whose ControlPath names an existing file is "shared" (the
// file stands for ssh's socket), any other one a "handshake" that waits
// $FAKE_SSH_HANDSHAKE and leaves that file; each call waits $FAKE_SSH_CALL
// and runs the command git asks the host to run, here.
const jSharedSSH = `#!/bin/sh
g=; cp=
while [ $# -gt 0 ]; do
	case "$1" in
	-G) g=1; shift ;;
	-o) case "$2" in ControlPath=*) cp=${2#ControlPath=} ;; esac; shift 2 ;;
	-p|-i|-F|-l) shift 2 ;;
	-*) shift ;;
	*) host=$1; shift; break ;;
	esac
done
if [ -n "$g" ]; then
	printf 'host %s\nhostname %s\nuser git\nport 22\n' "$host" "$host"
	exit 0
fi
if [ -n "$cp" ] && [ -e "$cp" ]; then
	echo "shared $*" >> "$FAKE_SSH_LOG"
else
	echo "handshake $*" >> "$FAKE_SSH_LOG"
	sleep "$FAKE_SSH_HANDSHAKE"
	[ -n "$cp" ] && : > "$cp"
fi
sleep "$FAKE_SSH_CALL"
exec sh -c "$*"
`

func TestJourneyRealShapeSharedSSH(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	rs := jRealShape(t, w, realshape.A)
	lap := rs.lap
	log := filepath.Join(t.TempDir(), "ssh-calls")
	// calls returns the connections logged since the last call
	calls := func() []string {
		b, _ := os.ReadFile(log) // no file yet: no call
		_ = os.Remove(log)
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}
	msg := filepath.Join(filepath.Dir(rs.shop.Dir), "shop-COMMIT_EDITMSG")

	w.Step("every-remote-is-behind-an-ssh-host-with-a-slow-handshake", func() {
		// the fake is the ssh on PATH (after the harness's shims); the
		// sockets go to a short temp folder of this test's own, as on a
		// laptop whose lore home path is too long for a socket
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
		tmp, err := os.MkdirTemp("/tmp", "jss")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmp) })
		lap.SetEnv("TMPDIR", tmp)
		lap.SetEnv("FAKE_SSH_LOG", log)
		lap.SetEnv("FAKE_SSH_HANDSHAKE", fmt.Sprintf("%.3f", jSharedHandshake.Seconds()))
		lap.SetEnv("FAKE_SSH_CALL", fmt.Sprintf("%.3f", jSharedCall.Seconds()))
		jRouteViaSSHHost(t, rs, "gitbox")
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

	w.Step("without-sharing-every-connection-is-a-handshake", func() {
		lap.SetEnv("LORE_SSH_SHARE", "0")
		defer lap.SetEnv("LORE_SSH_SHARE", "")
		calls()
		lap.LoreIn(rs.shop, "sync").OK(t)
		for _, c := range calls() {
			if !strings.HasPrefix(c, "handshake ") {
				t.Errorf("LORE_SSH_SHARE=0 still shared a connection: %s", c)
			}
		}
	})

	w.Step("the-canary-order-pays-one-handshake", func() {
		jShapeUpgrade(t, w)
		lap.SetEnv(teamharness.EnvLoreTrace, "1")
		defer lap.SetEnv(teamharness.EnvLoreTrace, "")
		var table strings.Builder
		defer func() { t.Log("\n" + table.String()) }()
		total, shakes := 0, 0
		run := func(name string, budget time.Duration, args ...string) string {
			t.Helper()
			calls()
			start := time.Now()
			r := lap.LoreIn(rs.shop, args...)
			took := time.Since(start)
			c := calls()
			n := 0
			for _, l := range c {
				if strings.HasPrefix(l, "handshake ") {
					n++
				}
			}
			total, shakes = total+len(c), shakes+n
			fmt.Fprintf(&table, "%-18s %6.2fs wall %3d connections %d handshakes (exit %d)\n", name, took.Seconds(), len(c), n, r.Code)
			if r.Code > 1 || (r.Code != 0 && args[0] != "doctor") { // doctor exits 1 when it has findings
				t.Fatalf("%s: lore %s exited %d\n%s", name, strings.Join(args, " "), r.Code, r.Out())
			}
			if n > 1 {
				t.Errorf("%s: lore %s made %d ssh handshakes to the one git host, want at most 1:\n  %s", name, strings.Join(args, " "), n, strings.Join(c, "\n  "))
			}
			if budget > 0 {
				budget += time.Duration(n) * jSharedHandshake // a handshake is the host's time, not lore's
			}
			if bar := testtime.SpeedBar(budget); budget > 0 && took > bar {
				t.Errorf("%s: lore %s took %.2fs with a %s handshake and %s per call, budget %s\n%s", name, strings.Join(args, " "), took.Seconds(), jSharedHandshake, jSharedCall, bar, r.Stderr)
			}
			return r.Stderr
		}
		// the shared connection of the steps above is gone (a minute later)
		socks, _ := filepath.Glob(filepath.Join(lap.Env("TMPDIR"), "lore-ssh-*", "*"))
		socks2, _ := filepath.Glob(lap.LorePath(filepath.Join("run", "ssh-share", "*-*")))
		for _, s := range append(socks, socks2...) {
			_ = os.Remove(s)
		}
		run("check", 0, "check", "leaks", "--commit-msg", msg)
		run("sync, nothing new", jSharedSyncBudget, "sync")
		run("sync again", jSharedSyncBudget, "sync")
		f := rs.folders[0]
		seed, err := os.ReadFile(rs.seeds[f])
		if err != nil {
			t.Fatal(err)
		}
		id := "mem_019a0000000070008000dd0000000002"
		rs.mate.Git("pull", "-q", "--rebase", "origin", "main")
		jWrite(t, filepath.Join(rs.mate.Dir, f, "memories", id+".json"), jShapeRow(string(seed), filepath.Base(rs.seeds[f]), id,
			jRSSeedBody(f), "teammate note: the loading bay opens at six"))
		rs.mate.Git("add", "-A")
		rs.mate.Git("commit", "-q", "-m", "lore: memory add")
		rs.mate.Git("push", "-q", "origin", "main")
		stderr := run("sync, a new row", jSharedRowBudget, "sync")
		// devco:D-1152: the private render reads the one store that changed
		if m := jRSPrivateTraceRe.FindStringSubmatch(stderr); m == nil || !strings.Contains(m[1], " 1 of ") {
			t.Errorf("lore sync bringing one row into one folder built more than that folder's private file from the rows: %q\n%s", m, stderr)
		} else {
			fmt.Fprintf(&table, "  private render %s\n", m[1])
		}
		run("check after sync", 0, "check", "leaks", "--commit-msg", msg)
		run("doctor", 0, "doctor")
		if total < 2 {
			t.Fatalf("the order made %d connections: nothing to share, the test proves nothing", total)
		}
		if shakes != 1 {
			t.Errorf("the canary order made %d connections with %d ssh handshakes to one host, want 1 handshake", total, shakes)
		}
	})
}
