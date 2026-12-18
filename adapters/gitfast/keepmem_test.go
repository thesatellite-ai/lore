package gitfast

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestKeepInMemoryWritesNoCacheFile is bug hunt H-407 (devco:D-1144): a
// --dry-run's session wrote its kept git answers (a read's output, the
// config snapshot) under the lore home's cache. A session told
// KeepInMemory still reads the kept files and writes none.
func TestKeepInMemoryWritesNoCacheFile(t *testing.T) {
	work, _, _ := fixture(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir())
	cache := t.TempDir()
	head := gitT(t, work, "rev-parse", "HEAD")
	args := []string{"log", "--reverse", "--format=%H %s", head, "--"}
	cfg := []string{"config", "--get", "user.name"}
	ctx := context.Background()
	kept := func() []string {
		entries, err := os.ReadDir(filepath.Join(cache, CacheDirName))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	out, code := realGit(t, work, args, nil)

	dry := New()
	dry.SetCacheDir(cache)
	dry.KeepInMemory()
	_, _ = dry.Answer(ctx, work, cfg, nil, nil) // takes the config snapshot
	dry.Record(work, args, nil, nil, out, code, true)
	dry.Close()
	if names := kept(); len(names) != 0 {
		t.Fatalf("a dry run's session wrote %v under the cache folder", names)
	}

	real := New()
	real.SetCacheDir(cache)
	_, _ = real.Answer(ctx, work, cfg, nil, nil)
	real.Record(work, args, nil, nil, out, code, true)
	real.Close()
	if len(kept()) == 0 {
		t.Fatal("a real session kept nothing either, so the dry run proved nothing")
	}
	again := New()
	again.SetCacheDir(cache)
	again.KeepInMemory()
	defer again.Close()
	if rep, ok := again.Answer(ctx, work, args, nil, nil); !ok || string(rep.Out) != string(out) {
		t.Fatalf("a dry run's session did not read the kept answer: %v %q", ok, rep.Out)
	}
}
