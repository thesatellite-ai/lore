package wire

// devco:D-1128 (bug hunt H-390): lore sync and lore render ask git about
// the repo's ignore rules in one call, and about each live ref once per
// pass over the live sources (every folder of a store attached here names
// the same two refs of the one store clone), with no git process for a
// live ref that is not there.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// countGitOnPath puts a git wrapper first on PATH that logs each call;
// count returns how many logged lines hold sub.
func countGitOnPath(t *testing.T) (count func(sub string) int, reset func()) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o700); err != nil { // #nosec G306 -- a test's own wrapper
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	count = func(sub string) int {
		raw, rerr := os.ReadFile(log)
		if rerr != nil {
			return 0
		}
		return strings.Count(string(raw), sub)
	}
	return count, func() { _ = os.Remove(log) }
}

// plainRepoD1128 makes an empty git repo.
func plainRepoD1128(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil { // #nosec G204 -- fixed git args
		t.Fatalf("git init: %v %s", err, out)
	}
	return dir
}

func TestIgnoreRulesAskedInOneCallD1128(t *testing.T) {
	ctx := context.Background()
	root := plainRepoD1128(t)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".lore/lore.db\n.lore/backups/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exclude := filepath.Join(root, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte(".lore/lock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := append([]string(nil), GitignoreLines...)
	// what each line's own check-ignore says (the rule's file, "" for none)
	want := map[string]string{}
	for _, line := range lines {
		out, err := exec.Command("git", "-C", root, "check-ignore", "-v", "--", ignoreProbe(line)).Output() // #nosec G204 -- fixed git args
		if err != nil {
			continue
		}
		source, _, _ := strings.Cut(strings.TrimSpace(string(out)), ":")
		want[line] = source
	}
	if len(want) < 3 {
		t.Fatalf("the fixture ignores %d lines, want the three rules: %v", len(want), want)
	}
	count, reset := countGitOnPath(t)
	reset()
	got := ignoreSources(ctx, root, lines)
	if n := count("check-ignore"); n != 1 {
		t.Errorf("%d lines asked with %d git check-ignore, want one", len(lines), n)
	}
	for _, line := range lines {
		if got[line] != want[line] {
			t.Errorf("line %q: rule %q, git's own check says %q", line, got[line], want[line])
		}
	}
	// none ignored: git exits 1, every line is missing
	if err := os.Remove(filepath.Join(root, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reset()
	if got := ignoreSources(ctx, root, lines); len(got) != 0 || count("check-ignore") != 1 {
		t.Errorf("nothing ignored: %v with %d calls, want none with one", got, count("check-ignore"))
	}
}

func TestLiveRefsAskedOncePerPassD1128(t *testing.T) {
	root := plainRepoD1128(t)
	for _, args := range [][]string{
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init"},
		{"update-ref", liveRefLocal, "HEAD"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil { // #nosec G204 -- fixed git args
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	count, reset := countGitOnPath(t)
	ctx := withLiveRefMemo(context.Background())
	reset()
	for range 3 {
		if _, ok := liveRefCommit(ctx, root, liveRefLocal); !ok {
			t.Fatal("the live ref is there")
		}
		if _, ok := liveRefCommit(ctx, root, liveRefTracking); ok {
			t.Fatal("the tracking copy is not there")
		}
	}
	if n := count("rev-parse"); n != 1 {
		t.Errorf("three asks of a live ref and its missing copy in one pass ran %d git rev-parse, want 1", n)
	}
	// outside a pass the ref is read again (its file), so a move is seen;
	// a tip git already said is a commit needs no git process
	// (devco:D-1131)
	reset()
	if at, ok := liveRefCommit(context.Background(), root, liveRefLocal); !ok || at == "" || count("rev-parse") != 0 {
		t.Errorf("outside a pass, a known live tip = %q %v with %d git rev-parse, want it with none", at, ok, count("rev-parse"))
	}
	if out, err := exec.Command("git", "-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "two").CombinedOutput(); err != nil { // #nosec G204 -- fixed git args
		t.Fatalf("git commit: %v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", root, "update-ref", liveRefLocal, "HEAD").CombinedOutput(); err != nil { // #nosec G204 -- fixed git args
		t.Fatalf("git update-ref: %v %s", err, out)
	}
	head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output() // #nosec G204 -- fixed git args
	if err != nil {
		t.Fatal(err)
	}
	reset()
	if at, ok := liveRefCommit(context.Background(), root, liveRefLocal); !ok || at != strings.TrimSpace(string(head)) || count("rev-parse") != 1 {
		t.Errorf("outside a pass, the moved live ref = %q %v with %d git rev-parse, want %s, verified once", at, ok, count("rev-parse"), strings.TrimSpace(string(head)))
	}
	reset()
	if _, ok := liveRefCommit(context.Background(), root, liveRefTracking); ok || count("rev-parse") != 0 {
		t.Errorf("a missing live ref ran %d git rev-parse, want none", count("rev-parse"))
	}
}
