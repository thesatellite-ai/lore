package testenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// envGuardChild runs TestGuardHomeChild as the guarded child process.
const envGuardChild = "TESTENV_GUARD_CHILD"

// TestGuardHomeChild is the child of TestGuardHomeFailsALeak: a test
// process under GuardHome that writes (leak) or does not write its own
// HOME's lore home, exiting with finish's code.
func TestGuardHomeChild(t *testing.T) {
	mode := os.Getenv(envGuardChild)
	if mode == "" {
		t.Skip("run by TestGuardHomeFailsALeak")
	}
	finish := GuardHome("testenv-guard-")
	if mode == "leak" {
		home, err := os.UserHomeDir()
		if err != nil {
			os.Exit(3)
		}
		if err := os.MkdirAll(filepath.Join(home, ".lore", "stores", "acme", "kb", ".git"), 0o700); err != nil {
			os.Exit(3)
		}
	}
	os.Exit(finish(0))
}

// TestGuardHomeFailsALeak (devco:D-1104): a guarded test process whose
// lore run writes the process's own HOME fails, naming what it made, and
// the HOME it started with (here a stand-in for the person's real home)
// stays untouched; a process that leaks nothing passes.
func TestGuardHomeFailsALeak(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"leak", "clean"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			real := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestGuardHomeChild$", "-test.count=1")
			var env []string
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, envGuardedHome+"=") {
					env = append(env, kv)
				}
			}
			cmd.Env = append(append(env, HomeEnv(real)...), envGuardChild+"="+mode)
			out, err := cmd.CombinedOutput()
			if _, serr := os.Stat(filepath.Join(real, ".lore")); serr == nil {
				t.Fatalf("the guarded run wrote the home it started with:\n%s", out)
			}
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "leak":
				if code != 1 || !strings.Contains(string(out), ".lore/stores/acme/kb") {
					t.Fatalf("a leaking run: exit %d, want 1 naming .lore/stores/acme/kb:\n%s", code, out)
				}
			default:
				if code != 0 {
					t.Fatalf("a clean run: exit %d, want 0:\n%s", code, out)
				}
			}
		})
	}
}

// TestCheckCanaryHome: an empty canary passes; one holding a lore home
// fails and names the paths made.
func TestCheckCanaryHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := CheckCanaryHome(home); err != nil {
		t.Fatalf("empty canary: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".lore", "cache"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := CheckCanaryHome(home)
	if err == nil || !strings.Contains(err.Error(), ".lore/cache") {
		t.Fatalf("err = %v, want it to name .lore/cache", err)
	}
}
