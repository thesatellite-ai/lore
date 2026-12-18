package gitfast

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestDeltaChainsInflateOnce is devco:D-1118 (bug hunt H-274): git packs a
// store's row files in delta chains up to 50 deep, and every read of an
// entry inflated its whole chain from the root again: a first lore doctor
// on a 100k-commit store (it reads every row to fill the row cache)
// inflated ~25 entries per row, 30 s of 63 s. With the delta-base cache,
// reading every version of a file edited many times inflates about one
// entry per version, and each reads as git has it.
func TestDeltaChainsInflateOnce(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir())
	gitT(t, root, "init", "-q", "-b", "main", work)
	gitT(t, work, "config", "user.name", "Alice Example")
	gitT(t, work, "config", "user.email", "alice@example.com")
	const versions = 60
	lines := make([]string, versions)
	for i := range lines {
		lines[i] = "  \"line" + strconv.Itoa(i) + "\": \"the widgets of demo-app, as first written down by alice\","
	}
	for i := range versions {
		// each version changes one more line: its nearest version is the
		// one before, so git chains them
		lines[i] = "  \"line" + strconv.Itoa(i) + "\": \"the gadgets of demo-app, edited by bob " + strconv.Itoa(i) + "\","
		if err := os.WriteFile(filepath.Join(work, "row.json"), []byte("{\n"+strings.Join(lines, "\n")+"\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitT(t, work, "add", "row.json")
		gitT(t, work, "commit", "-q", "-m", "edit "+strconv.Itoa(i))
	}
	gitT(t, work, "repack", "-a", "-d", "-f", "-q", "--depth=50", "--window=250")
	var blobs []string
	for i := range versions {
		blobs = append(blobs, gitT(t, work, "rev-parse", "HEAD~"+strconv.Itoa(versions-1-i)+":row.json")) // oldest first
	}
	s := New()
	defer s.Close()
	r := s.repoFor(work)
	if r == nil {
		t.Fatal("no repository read")
	}
	objs, err := r.objects()
	if err != nil {
		t.Fatal(err)
	}
	before := packInflates.Load()
	for _, id := range blobs {
		o, err := objs.read(id)
		if err != nil {
			t.Fatal(err)
		}
		if want := gitT(t, work, "cat-file", "-s", id); strconv.Itoa(len(o.data)) != want {
			t.Fatalf("%s reads as %d bytes, git has %s", id, len(o.data), want)
		}
	}
	if n := packInflates.Load() - before; n > 2*versions {
		t.Fatalf("reading %d versions inflated %d pack entries, want at most %d: each delta chain is inflated from its root again", versions, n, 2*versions)
	}
}
