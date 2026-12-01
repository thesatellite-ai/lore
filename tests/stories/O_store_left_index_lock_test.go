//go:build stories && !windows

package stories

// O_store_left_index_lock_test.go — devco:D-1048 (bug hunt H-311, side
// item of #231): a git killed in the middle of a write left an empty
// .git/index.lock in the person's store clone. Every later write to that
// store, `lore leaks allow` included, failed with a bare E_INTERNAL "git:
// commit the batch" that named neither the file nor what to do. Now lore
// removes an empty lock no git holds, says so in one line, and the write
// goes through; a lock it must not remove (one with content) fails
// E_STORE_LOCKED naming the file and how to clear it.

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func TestStoryOStoreLeftIndexLock(t *testing.T) {
	s := New(t, "O")
	m := s.Person("Alice Example", "alice@example.test")
	app := s.Seed(s.Remote("github.com/alice-example/demo-app"), func(dir string) { PlainRepo(t, dir) })
	me := s.Remote("github.com/alice-example/me")
	h := m.Clone(app, "demo-app")
	const passage = "Summarise the open pull requests of the widgets service in one table"
	m.LoreIn(h, "init", "--name", "demo-app", "--yes").OK(t)
	m.LoreIn(h, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
	r := m.LoreIn(h, "prompt", "add", "--title", "weekly review", "--body", passage, "--to", "me", "--yes").OK(t)
	id := regexp.MustCompile(`prm_[0-9a-f]{32}`).FindString(r.Out())
	if id == "" {
		t.Fatalf("prompt add printed no id: %s", r)
	}
	clones := m.ClonesOfStore(me)
	if len(clones) != 1 {
		t.Fatalf("store clones of me: %v", clones)
	}
	lock := filepath.Join(clones[0], ".git", "index.lock")
	leave := func(body string) {
		if err := os.WriteFile(lock, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-10 * time.Minute)
		if err := os.Chtimes(lock, at, at); err != nil {
			t.Fatal(err)
		}
	}

	s.Step("D-1048/leaks-allow-takes-over-a-left-empty-index-lock", func() {
		leave("")
		m.LoreIn(h, "leaks", "allow", "--note", id, "--phrase", passage, "--reason", "public example", "--yes").OK(t).
			Says(t, "removed "+lock, "ended without releasing it", "may ship anywhere").Never(t, "E_INTERNAL")
		if _, err := os.Stat(lock); !os.IsNotExist(err) {
			t.Fatalf("the left lock is still there: %v", err)
		}
		m.LoreIn(h, "secrets", "allow", "list").OK(t).Says(t, id)
	})

	s.Step("D-1048/a-lock-with-content-is-named-not-removed", func() {
		leave("partial index")
		res := m.LoreIn(h, "prompt", "add", "--title", "second", "--body", "a second prompt", "--to", "me", "--yes")
		if res.Code == 0 {
			t.Fatalf("a write past a lock with content passed: %s", res)
		}
		res.Says(t, "E_STORE_LOCKED", lock, "rm "+lock).Never(t, "E_INTERNAL")
		if _, err := os.Stat(lock); err != nil {
			t.Fatalf("a lock with content was removed: %v", err)
		}
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		m.LoreIn(h, "prompt", "add", "--title", "second", "--body", "a second prompt", "--to", "me", "--yes").OK(t)
	})
}
