package renderhost

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// refreshProject is a git repo with a project .lore folder (a row, the
// render files, lore's lock and journal), every file dated an hour ago;
// it returns the root and a Host whose lore home is a fresh folder.
func refreshProject(t *testing.T) (string, *Host) {
	t.Helper()
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("-c", "user.email=ada@example.com", "-c", "user.name=Ada", "commit", "-q", "--allow-empty", "-m", "init")
	files := map[string]string{
		".lore/data/memories/mem_1.json": "{\"body\":\"the dock moves east\"}\n",
		".lore/LORE.md":                  "# rendered\n",
		".lore/LORE.full.md":             "# full\n",
		".lore/lock":                     "pid 1\n",
		".lore/state/journal.jsonl":      "{}\n",
	}
	for p, body := range files {
		refreshWrite(t, filepath.Join(root, p), body)
	}
	return root, &Host{opts: Options{Home: t.TempDir()}}
}

// refreshWrite writes body to p dated an hour ago (older than any racy
// bound), a second later on every call so a rewrite of the same size
// still gets a new time.
func refreshWrite(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshClock = refreshClock.Add(time.Second)
	if err := os.Chtimes(p, refreshClock, refreshClock); err != nil {
		t.Fatal(err)
	}
}

// refreshClock dates the test files (refreshWrite).
var refreshClock = time.Now().Add(-time.Hour).Truncate(time.Second).Add(123 * time.Millisecond)

// TestRefreshCurrentOnlyWhenNothingGitOwnsChanged (devco:D-1127, bug hunt
// H-389): after a render kept its stamp, the post-checkout, post-merge and
// post-rewrite hook has nothing to do until git changes what it owns: a
// row file changed, added or removed, the repo's live ref or its tracking
// copy moved (a pull bringing live rows), or the render files themselves
// changed. lore's own lock and journal, rewritten by every command, never
// count. Break-verified: without the live refs in the key the "live ref
// fetched" case stays current; RefreshCurrent always true fails every
// change case.
func TestRefreshCurrentOnlyWhenNothingGitOwnsChanged(t *testing.T) {
	cases := []struct {
		name    string
		change  func(t *testing.T, root string)
		current bool
	}{
		{"nothing", func(*testing.T, string) {}, true},
		{"lore's lock and journal rewritten", func(t *testing.T, root string) {
			refreshWrite(t, filepath.Join(root, ".lore/lock"), "pid 2\n")
			refreshWrite(t, filepath.Join(root, ".lore/state/journal.jsonl"), "{}\n{}\n")
			refreshWrite(t, filepath.Join(root, ".lore/config.yaml.lock"), "")
		}, true},
		{"a code file changed", func(t *testing.T, root string) { refreshWrite(t, filepath.Join(root, "main.go"), "package main\n") }, true},
		{"a row changed (same size)", func(t *testing.T, root string) {
			refreshWrite(t, filepath.Join(root, ".lore/data/memories/mem_1.json"), "{\"body\":\"the dock moves west\"}\n")
		}, false},
		{"a row added", func(t *testing.T, root string) {
			refreshWrite(t, filepath.Join(root, ".lore/data/memories/mem_2.json"), "{}\n")
		}, false},
		{"a row removed", func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, ".lore/data/memories/mem_1.json")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a table folder added", func(t *testing.T, root string) {
			if err := os.Mkdir(filepath.Join(root, ".lore/data/rules"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a setting changed", func(t *testing.T, root string) {
			refreshWrite(t, filepath.Join(root, ".lore/stores.yaml"), "stores: []\n")
		}, false},
		{"live ref fetched", func(t *testing.T, root string) {
			head := refreshGit(t, root, "rev-parse", "HEAD")
			refreshGit(t, root, "update-ref", "refs/lore-remote/origin/live", head)
		}, false},
		{"local live ref written", func(t *testing.T, root string) {
			head := refreshGit(t, root, "rev-parse", "HEAD")
			refreshGit(t, root, "update-ref", "refs/lore/live", head)
		}, false},
		{"render edited by hand", func(t *testing.T, root string) { refreshWrite(t, filepath.Join(root, ".lore/LORE.md"), "# edited\n") }, false},
		{"full render removed", func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, ".lore/LORE.full.md")); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, h := refreshProject(t)
			if h.RefreshCurrent(root) {
				t.Fatal("current before any render kept a stamp")
			}
			h.keepRefreshStamp(root)
			if !h.RefreshCurrent(root) {
				t.Fatal("not current right after the render kept its stamp")
			}
			tc.change(t, root)
			if got := h.RefreshCurrent(root); got != tc.current {
				t.Errorf("RefreshCurrent after %s = %v, want %v", tc.name, got, tc.current)
			}
		})
	}
}

// TestRefreshStampNotKeptWhenTooNew: a render right after a row file was
// written keeps no stamp (a second change in the same clock tick could not
// be told apart), so the next hook renders; a stamp kept earlier is
// removed, never left to answer for the new state.
func TestRefreshStampNotKeptWhenTooNew(t *testing.T) {
	root, h := refreshProject(t)
	h.keepRefreshStamp(root)
	if !h.RefreshCurrent(root) {
		t.Fatal("not current after the render kept its stamp")
	}
	p := filepath.Join(root, ".lore/data/memories/mem_3.json")
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil { // dated now
		t.Fatal(err)
	}
	h.keepRefreshStamp(root)
	if _, err := os.Stat(refreshStampPath(h.loreHome(), root)); !os.IsNotExist(err) {
		t.Errorf("a stamp was kept with an input written just now (stat: %v)", err)
	}
	if h.RefreshCurrent(root) {
		t.Error("current with no stamp")
	}
}

// TestRefreshCurrentNeedsAHome: without a lore home, or outside a git
// repo, nothing is remembered and the hook renders as before.
func TestRefreshCurrentNeedsAHome(t *testing.T) {
	root, _ := refreshProject(t)
	h := &Host{}
	h.keepRefreshStamp(root)
	if h.RefreshCurrent(root) {
		t.Error("current without a lore home")
	}
	plain := t.TempDir()
	refreshWrite(t, filepath.Join(plain, ".lore/data/memories/mem_1.json"), "{}\n")
	hh := &Host{opts: Options{Home: t.TempDir()}}
	hh.keepRefreshStamp(plain)
	if hh.RefreshCurrent(plain) {
		t.Error("current outside a git repo (no live refs to read)")
	}
}

// refreshGit runs git in root and returns its trimmed output.
func refreshGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
