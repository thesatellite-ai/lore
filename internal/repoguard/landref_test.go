package repoguard

// Fixes land on dev; main moves only at a release, as one squash commit
// (docs/DEVELOPMENT.md "Landing" and "Releases"). The two scripts that name
// a default ref follow that: check:after-land runs the full gate on
// origin/dev, and check:fast counts the files changed since the merge base
// with origin/dev. With origin/main as the default (devco:D-1050) the
// after-land gate tested the last release instead of what just landed, and
// check:fast counted every fix landed on dev since that release as part of
// the change.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// landWorld is a clone whose origin has main (the release) and dev (main
// plus one landed fix), with a branch cut from origin/dev holding one more
// commit.
type landWorld struct {
	t     *testing.T
	clone string
	bin   string // stand-in `task`
	env   []string
	main  string // origin/main's commit
	dev   string // origin/dev's commit
}

func newLandWorld(t *testing.T) *landWorld {
	t.Helper()
	for _, tool := range []string{"git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &landWorld{t: t, bin: filepath.Join(root, "bin"), clone: filepath.Join(root, "clone")}
	home := filepath.Join(root, "home")
	for _, d := range []string{w.bin, home, filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Only the outside world's PATH; no GIT_* from a hook or an agent shell.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "PATH=") &&
			!strings.HasPrefix(kv, "TMPDIR=") && !strings.HasPrefix(kv, "FAST_BASE=") && !strings.HasPrefix(kv, "LORE_") {
			w.env = append(w.env, kv)
		}
	}
	w.env = append(w.env,
		"HOME="+home, "TMPDIR="+filepath.Join(root, "tmp"),
		"PATH="+w.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	)

	seed := filepath.Join(root, "seed")
	bare := filepath.Join(root, "origin.git")
	w.run(root, "git", "init", "-q", "-b", "main", seed)
	w.write(seed, "a.txt", "release\n")
	w.run(seed, "git", "add", ".")
	w.run(seed, "git", "commit", "-qm", "release")
	w.main = w.run(seed, "git", "rev-parse", "HEAD")
	w.run(seed, "git", "switch", "-q", "-c", "dev")
	w.write(seed, "landed.txt", "a fix landed on dev\n")
	w.run(seed, "git", "add", ".")
	w.run(seed, "git", "commit", "-qm", "landed fix")
	w.dev = w.run(seed, "git", "rev-parse", "HEAD")
	w.run(root, "git", "clone", "-q", "--bare", seed, bare)
	w.run(root, "git", "clone", "-q", bare, w.clone)
	w.run(w.clone, "git", "switch", "-q", "-c", "fix", "origin/dev")
	w.write(w.clone, "fix.txt", "the change under test\n")
	w.run(w.clone, "git", "add", ".")
	w.run(w.clone, "git", "commit", "-qm", "the fix")
	return w
}

func (w *landWorld) write(dir, name, body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// run runs name in dir and returns its trimmed output; a failure fails the test.
func (w *landWorld) run(dir, name string, args ...string) string {
	w.t.Helper()
	out, err := w.cmd(dir, nil, name, args...).CombinedOutput()
	if err != nil {
		w.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *landWorld) cmd(dir string, extra []string, name string, args ...string) *exec.Cmd {
	w.t.Helper()
	c := testCmd(w.t, name, args...)
	c.Dir = dir
	c.Env = append(append([]string{}, w.env...), extra...)
	return c
}

func TestFastPlanCountsTheChangeSinceDev(t *testing.T) {
	t.Parallel()
	w := newLandWorld(t)
	script, err := filepath.Abs(fastPlan)
	if err != nil {
		t.Fatal(err)
	}
	got := w.run(w.clone, "bash", script, "files")
	if got != "fix.txt" {
		t.Fatalf("fast-plan.sh files on a branch cut from origin/dev = %q, want only fix.txt (the fix landed on dev before it is not part of the change)", got)
	}
	// FAST_BASE still names another base.
	out, err := w.cmd(w.clone, []string{"FAST_BASE=origin/main"}, "bash", script, "files").CombinedOutput()
	if err != nil {
		t.Fatalf("fast-plan.sh files with FAST_BASE: %v\n%s", err, out)
	}
	if got := strings.Fields(string(out)); strings.Join(got, " ") != "fix.txt landed.txt" {
		t.Fatalf("FAST_BASE=origin/main: files = %v, want [fix.txt landed.txt]", got)
	}
}

func TestAfterLandGatesTheLandedDev(t *testing.T) {
	t.Parallel()
	w := newLandWorld(t)
	script, err := filepath.Abs(filepath.Join(repoRoot, "tests", "lib", "after-land.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// The stand-in `task check` passes and prints the commit it ran on.
	writeExecutable(t, filepath.Join(w.bin, "task"), "#!/bin/sh\necho \"gate timings so far\"\ngit rev-parse HEAD\n")
	for _, c := range []struct{ ref, want string }{{"", w.dev}, {"origin/main", w.main}} {
		report := filepath.Join(t.TempDir(), "last.md")
		extra := []string{"LORE_GATE_REPORT=" + report}
		if c.ref != "" {
			extra = append(extra, "LORE_AFTER_LAND_REF="+c.ref)
		}
		if out, err := w.cmd(w.clone, extra, "bash", script).CombinedOutput(); err != nil {
			t.Fatalf("after-land.sh (LORE_AFTER_LAND_REF=%q): %v\n%s", c.ref, err, out)
		}
		raw, err := os.ReadFile(report)
		if err != nil {
			t.Fatal(err)
		}
		first, _, _ := strings.Cut(string(raw), "\n")
		if !strings.HasPrefix(first, "PASS "+c.want+" ") {
			t.Errorf("after-land.sh with LORE_AFTER_LAND_REF=%q reported %q, want PASS on %s (origin/dev %s, origin/main %s)", c.ref, first, c.want, w.dev, w.main)
		}
		if !strings.Contains(string(raw), c.want) {
			t.Errorf("the gate did not run on %s:\n%s", c.want, raw)
		}
	}
}
