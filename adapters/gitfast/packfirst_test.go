package gitfast

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// TestPackedObjectsAreFoundInTheirPack (public issue #102): an object in a
// listed pack is read without asking for a loose file first (a failed open
// per object, thousands on the first read of a store clone); one written
// loose since is still found, and so is the loose copy of an object whose
// pack entry is damaged.
func TestPackedObjectsAreFoundInTheirPack(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir())
	gitT(t, root, "init", "-q", "-b", "main", work)
	gitT(t, work, "config", "user.name", "Alice Example")
	gitT(t, work, "config", "user.email", "alice@example.com")
	const files = 12
	write := func(name, body string) string {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return gitT(t, work, "hash-object", "-w", name)
	}
	var packed []string
	for i := range files {
		packed = append(packed, write("f"+strconv.Itoa(i), "widget "+strconv.Itoa(i)+"\n"))
	}
	gitT(t, work, "add", "-A")
	gitT(t, work, "commit", "-q", "-m", "widgets")
	gitT(t, work, "repack", "-a", "-d", "-q")
	gitT(t, work, "prune-packed", "-q")
	s := New()
	defer s.Close()
	objs, err := s.repoFor(work).objects()
	if err != nil {
		t.Fatal(err)
	}
	read := func(id, want string) {
		t.Helper()
		o, err := objs.read(id)
		if err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if string(o.data) != want {
			t.Fatalf("%s reads %q, want %q", id, o.data, want)
		}
	}
	read(packed[0], "widget 0\n") // lists the packs
	before := looseLooks.Load()
	for i, id := range packed {
		read(id, "widget "+strconv.Itoa(i)+"\n")
	}
	if n := looseLooks.Load() - before; n != 0 {
		t.Errorf("%d of %d packed objects were looked for as loose files, want none", n, files)
	}
	read(write("late", "a gadget\n"), "a gadget\n")

	// every pack entry damaged, each object also there loose
	packs, err := filepath.Glob(filepath.Join(work, ".git", "objects", "pack", "*.pack"))
	if err != nil || len(packs) != 1 {
		t.Fatalf("packs %v: %v", packs, err)
	}
	raw, err := os.ReadFile(packs[0])
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other")
	gitT(t, root, "init", "-q", other)
	for i := range files {
		p := filepath.Join(other, "w")
		if err := os.WriteFile(p, []byte("widget "+strconv.Itoa(i)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		id := gitT(t, other, "hash-object", "-w", p)
		loose := filepath.Join(".git", "objects", id[:2], id[2:])
		if err := os.MkdirAll(filepath.Dir(filepath.Join(work, loose)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(other, loose), filepath.Join(work, loose)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 12; i < len(raw)-20; i++ {
		raw[i] = 0xff
	}
	if err := os.Chmod(packs[0], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packs[0], raw, 0o644); err != nil {
		t.Fatal(err)
	}
	s2 := New()
	defer s2.Close()
	if objs, err = s2.repoFor(work).objects(); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time with the packs listed
		for i, id := range packed {
			read(id, "widget "+strconv.Itoa(i)+"\n")
		}
	}
}
