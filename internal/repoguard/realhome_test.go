package repoguard

// realhome_test.go — devco:D-1104 (bug hunt H-368): the gate fails a step
// that changed the runner account's own ~/.lore. tests/lib/realhome-guard.sh
// is run here against a stand-in home (LORE_GUARD_HOME): a step that made
// a lore home, cloned a store into one or rewrote its config fails; a step
// that left it alone passes. ci-step.sh, the runner of every gate step,
// snaps and checks around the step.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// realHomeGuardScript is the gate's real-home guard.
var realHomeGuardScript = filepath.Join(repoRoot, "tests", "lib", "realhome-guard.sh")

// guardRun runs the guard with LORE_GUARD_HOME=home: run -- <cmd...>.
func guardRun(t *testing.T, home string, cmd ...string) (string, int) {
	t.Helper()
	c := exec.Command("bash", append([]string{realHomeGuardScript, "run", "--"}, cmd...)...)
	c.Env = append(os.Environ(), "LORE_GUARD_HOME="+home)
	out, err := c.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), ee.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(out), 0
}

func TestRealHomeGuardFailsAStepThatTouchedIt(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	cases := []struct {
		name  string
		setup string // shell run before the step (the home as the step found it)
		step  string // the step
		fail  string // "" = the step passes; else a line the failure names
	}{
		{"no home, left alone", "", "true", ""},
		{"no home, a lore home made", "", "mkdir -p \"$H/.lore/cache\"", "top: cache"},
		{"a home, a store cloned", "mkdir -p \"$H/.lore/stores/acme/team/.git\"", "mkdir -p \"$H/.lore/stores/pat/kb/.git\"", "store: pat/kb"},
		{"a home, its config rewritten", "mkdir -p \"$H/.lore\" && echo a > \"$H/.lore/config.yaml\" && touch -t 202601010000 \"$H/.lore/config.yaml\"", "echo b > \"$H/.lore/config.yaml\"", "file: config.yaml"},
		{"a home, left alone", "mkdir -p \"$H/.lore/stores/acme/team/.git\" && touch \"$H/.lore/README.md\"", "ls \"$H/.lore\" >/dev/null", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			if c.setup != "" {
				if out, err := exec.Command("bash", "-c", strings.ReplaceAll(c.setup, "$H", home)).CombinedOutput(); err != nil {
					t.Fatalf("setup: %v\n%s", err, out)
				}
			}
			out, code := guardRun(t, home, "bash", "-c", strings.ReplaceAll(c.step, "$H", home))
			switch {
			case c.fail == "" && code != 0:
				t.Fatalf("a step that left the home alone failed (exit %d):\n%s", code, out)
			case c.fail != "" && (code != 1 || !strings.Contains(out, c.fail)):
				t.Fatalf("exit %d, want 1 naming %q:\n%s", code, c.fail, out)
			}
		})
	}
}

// TestCIStepRunsTheRealHomeGuard: every gate step goes through ci-step.sh,
// which must snap the home before the step and check it after.
func TestCIStepRunsTheRealHomeGuard(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join(repoRoot, "tests", "lib", "ci-step.sh"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	snap, check := strings.Index(s, "realhome-guard.sh snap"), strings.Index(s, "realhome-guard.sh check")
	task := strings.Index(s, "task --taskfile Taskfile.lore.yml $spec")
	if snap < 0 || check < 0 || task < 0 || snap > task || check < task {
		t.Fatal("tests/lib/ci-step.sh must run tests/lib/realhome-guard.sh snap before the step's task and check after it")
	}
}
