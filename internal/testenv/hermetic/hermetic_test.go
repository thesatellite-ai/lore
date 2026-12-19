package hermetic

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// envChild makes TestHermeticChild print its environment.
const envChild = "HERMETIC_TEST_CHILD"

// hostileEnv is a caller's environment that changes how lore behaves: its
// own lore home and setup, a git hook's repository, its XDG folders.
var hostileEnv = []string{
	"LORE_HOME=/nonexistent/caller/lore",
	"LORE_SETUP=/nonexistent/caller/setup",
	"LORE_ACTOR=caller",
	"LORE_OFFLINE=1",
	"GIT_DIR=/nonexistent/caller/.git",
	"GIT_INDEX_FILE=/nonexistent/caller/index",
	"GIT_CONFIG_GLOBAL=/nonexistent/caller/gitconfig",
	"XDG_CONFIG_HOME=/nonexistent/caller/config",
	"XDG_CACHE_HOME=/nonexistent/caller/cache",
}

// keptEnv is what a test process keeps from its caller: the safety switch
// and the test harness inputs.
var keptEnv = []string{
	"LORE_REFUSE_REAL_HOME=1",
	"LORE_TEST_TIME_SCALE=2",
	"LORE_BENCH_BIN=/nonexistent/bench/lore",
}

// TestHermeticChild is the child of TestHermeticDropsCallerEnv: a test
// process whose init ran Apply; it prints the environment it starts with.
func TestHermeticChild(t *testing.T) {
	if os.Getenv(envChild) != "1" {
		t.Skip("run by TestHermeticDropsCallerEnv")
	}
	for _, kv := range os.Environ() {
		os.Stdout.WriteString("ENV " + kv + "\n")
	}
}

// childEnv runs TestHermeticChild with the parent's environment minus Marker
// plus extra, and returns the environment the child's tests saw.
func childEnv(t *testing.T, extra ...string) map[string]string {
	t.Helper()
	var env []string
	for _, kv := range os.Environ() {
		// the parent's own init pinned GOCACHE; the child pins its own
		if !strings.HasPrefix(kv, Marker+"=") && !strings.HasPrefix(kv, "GOCACHE=") {
			env = append(env, kv)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHermeticChild$", "-test.count=1", "-test.v")
	cmd.Env = append(append(env, envChild+"=1"), extra...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	got := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if kv, ok := strings.CutPrefix(l, "ENV "); ok {
			k, v, _ := strings.Cut(kv, "=")
			got[k] = v
		}
	}
	return got
}

// TestHermeticDropsCallerEnv (devco:D-1153, bug hunt H-414): a test process
// started with a caller's LORE_HOME, LORE_SETUP, git hook variables and XDG
// folders starts its tests without them, keeps the safety switch and the
// harness inputs, and keeps the Go caches where the caller had them. Before
// the fix a caller's LORE_HOME reached the tests (ops/stores printed it
// instead of ~/.lore).
func TestHermeticDropsCallerEnv(t *testing.T) {
	got := childEnv(t, append(slices.Clone(hostileEnv), keptEnv...)...)
	for _, kv := range hostileEnv {
		k, _, _ := strings.Cut(kv, "=")
		if v, ok := got[k]; ok {
			t.Errorf("%s reached the tests (%q): a caller's lore, git or XDG setting must be dropped", k, v)
		}
	}
	for _, kv := range keptEnv {
		k, want, _ := strings.Cut(kv, "=")
		if got[k] != want {
			t.Errorf("%s = %q in the tests, want the caller's %q kept", k, got[k], want)
		}
	}
	if got[Marker] != "1" {
		t.Errorf("%s = %q, want 1 (a child test binary must keep what its test set)", Marker, got[Marker])
	}
	if want := "/nonexistent/caller/cache/go-build"; got["GOCACHE"] != want {
		t.Errorf("GOCACHE = %q, want %q (pinned from the caller's XDG_CACHE_HOME before it was dropped)", got["GOCACHE"], want)
	}
}

// TestHermeticChildKeepsWhatItsTestSet: a test binary that re-runs itself
// (it inherits Marker) keeps the lore and git variables its test gave it on
// purpose, as app's CLI child keeps a hook's GIT_INDEX_FILE.
func TestHermeticChildKeepsWhatItsTestSet(t *testing.T) {
	got := childEnv(t, Marker+"=1", "LORE_HOME=/nonexistent/test/lore", "GIT_INDEX_FILE=/nonexistent/test/index")
	if got["LORE_HOME"] != "/nonexistent/test/lore" || got["GIT_INDEX_FILE"] != "/nonexistent/test/index" {
		t.Errorf("a marked child lost what its test set: LORE_HOME=%q GIT_INDEX_FILE=%q", got["LORE_HOME"], got["GIT_INDEX_FILE"])
	}
}

// TestToDrop pins which names a caller's environment loses.
func TestToDrop(t *testing.T) {
	env := []string{"LORE_HOME=a", "LORE_TEST_X=b", "LORE_REFUSE_REAL_HOME=1", "LORE_BENCH_BIN=c", "GIT_DIR=d", "GIT_SSH_COMMAND=e", "XDG_STATE_HOME=f", "XDG_RUNTIME_DIR=g", "HOME=h", "PATH=i", "=C:=weird"}
	got := ToDrop(env)
	want := []string{"GIT_DIR", "GIT_SSH_COMMAND", "LORE_HOME", "XDG_STATE_HOME"}
	if !slices.Equal(got, want) {
		t.Errorf("ToDrop = %v, want %v", got, want)
	}
}

// TestDroppedAndKeptDisjoint: a name is either dropped or kept, never both,
// and never a harness input (KeptPrefix).
func TestDroppedAndKeptDisjoint(t *testing.T) {
	for _, k := range Dropped {
		if slices.Contains(Kept, k) || strings.HasPrefix(k, KeptPrefix) {
			t.Errorf("%s is both dropped and kept", k)
		}
	}
	if !slices.IsSorted(Dropped) {
		t.Errorf("Dropped is not sorted (keep it sorted so a new name is easy to place)")
	}
}
