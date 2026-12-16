package oldlore

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRepo makes a git repository with one commit in a temp folder.
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=alice", "-c", "user.email=alice@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

// TestFindTagDecides is the one decision every compatibility test asks
// (devco:D-1093): no v0.1.17 tag and no LORE_OLD_BIN means the old lore is
// missing (the public history starts at 0.1.18); the tag present, or a
// prebuilt binary named, means it runs.
func TestFindTagDecides(t *testing.T) {
	repo := gitRepo(t)
	if s := Find(repo, env(nil)); s.Missing == "" || !strings.Contains(s.Missing, Tag+" tag is not in this clone") {
		t.Fatalf("no tag: want Missing naming the tag, got %+v", s)
	}
	if s := Find("", env(nil)); s.Missing == "" {
		t.Fatalf("no checkout: want Missing, got %+v", s)
	}
	if out, err := exec.Command("git", "-C", repo, "tag", Tag).CombinedOutput(); err != nil {
		t.Fatalf("git tag: %v\n%s", err, out)
	}
	s := Find(repo, env(nil))
	if s.Missing != "" || len(s.Commit) < 40 || s.Top != repo {
		t.Fatalf("tag present: want the tag's commit, got %+v", s)
	}
	if s := Find(t.TempDir(), env(map[string]string{EnvBin: "/opt/old/lore"})); s.Bin != "/opt/old/lore" || s.Missing != "" {
		t.Fatalf("%s set: want that binary, got %+v", EnvBin, s)
	}
}

// TestDecideSkipsLoudlyOrFails: a missing old lore skips with the one
// specific line (tag, release task) and records the test in the notice file
// (the step summary gets the notice once); under LORE_COMPAT_REQUIRED it
// fails instead; a present one runs; a failed build never skips.
func TestDecideSkipsLoudlyOrFails(t *testing.T) {
	missing := state{src: Find(gitRepo(t), env(nil))}
	noticeFile := filepath.Join(t.TempDir(), "notice.txt")
	summary := filepath.Join(t.TempDir(), "summary.md")
	e := env(map[string]string{EnvNotice: noticeFile, "GITHUB_STEP_SUMMARY": summary})

	v := decide("TestA", missing, e)
	if v.fail != "" || v.bin != "" || !strings.Contains(v.skip, Tag+" compatibility test skipped") || !strings.Contains(v.skip, ReleaseTask) {
		t.Fatalf("missing: want one skip line naming %s and %q, got %+v", Tag, ReleaseTask, v)
	}
	decide("TestB", missing, e)
	if b, _ := os.ReadFile(noticeFile); string(b) != "TestA\nTestB\n" {
		t.Fatalf("notice file: want one line per skipped test, got %q", b)
	}
	if b, _ := os.ReadFile(summary); strings.Count(string(b), "NOTICE:") != 1 {
		t.Fatalf("step summary: want the notice once, got %q", b)
	}

	if v := decide("TestC", missing, env(map[string]string{EnvRequire: "1"})); v.fail == "" || v.skip != "" {
		t.Fatalf("%s set: want a failure, got %+v", EnvRequire, v)
	}
	if v := decide("TestD", state{src: Source{Bin: "/opt/old/lore"}, bin: "/opt/old/lore"}, env(map[string]string{EnvRequire: "1"})); v != (verdict{bin: "/opt/old/lore"}) {
		t.Fatalf("present: want the binary, got %+v", v)
	}
	if v := decide("TestE", state{src: Source{Top: "/x", Commit: "abc"}, fail: "go build: broken"}, env(nil)); v.fail == "" || v.skip != "" {
		t.Fatalf("a failed build with the tag present must fail, never skip: %+v", v)
	}
}
