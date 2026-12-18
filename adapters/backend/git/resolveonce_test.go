package git

// devco:D-1139 (bug hunt H-401): readers of one store clone asking at the
// same moment whether a commit id names a commit share one git. lore
// doctor's parallel checks each asked `git rev-parse --verify <id>^{commit}`
// together, both missing the clone's kept commit ids.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/tests/fakeexec"
)

func TestResolveOneCommitAtOnceRunsGitOnce(t *testing.T) {
	ctx := context.Background()
	b := clone(t, newRemote(t, true))
	g := newGen(t)
	write(t, b, store.Change{Row: g.row(newID(t), "first", hlc.HLC{})})
	out, err := exec.Command(b.git.bin, "-C", b.work, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(string(out))
	cr := b.shared()
	cr.mu.Lock()
	clear(cr.commits) // asked as on a fresh command
	cr.mu.Unlock()

	// a git that takes a while to answer rev-parse, so every reader asks
	// while the first one's git runs
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\ncase \"$*\" in *rev-parse*) sleep 0.3;; esac\nexec '" + b.git.bin + "' \"$@\"\n"
	b.git.bin = fakeexec.Write(t, filepath.Join(dir, "git"), script, 0o700)

	const readers = 8
	got := make([]string, readers)
	errs := make([]error, readers)
	var wg sync.WaitGroup
	for i := range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = b.resolve(ctx, b.work, head)
		}()
	}
	wg.Wait()
	for i := range readers {
		if errs[i] != nil || got[i] != head {
			t.Fatalf("reader %d: %q, %v; want %s", i, got[i], errs[i], head)
		}
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "rev-parse --verify --quiet "+head+"^{commit}"); n != 1 {
		t.Errorf("%d readers asking at once ran %d git rev-parse, want 1:\n%s", readers, n, raw)
	}
}
