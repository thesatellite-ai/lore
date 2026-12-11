package dataignore

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// rowFilesRepo is a git checkout whose .gitignore holds ignore and whose
// work tree holds files (repo-relative path -> content).
func rowFilesRepo(t *testing.T, ignore string, files ...string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	files = append(files, ".gitignore")
	for _, rel := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		body := "{}\n"
		if rel == ".gitignore" {
			body = ignore
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestIgnoredRowFilesRealOnly (devco:D-1081, issue #271): the one rule
// behind `lore sync`'s E_SYNC_DATA_IGNORED and the git wiring looks only
// at lore files that exist under the repo's own data folder. A repo linked
// to a store (its .lore/ holds only stores.yaml) whose .gitignore excludes
// /.lore/ has nothing git could leave out; the old probes listed
// .lore/data/_meta.json and one made-up file per table there, none of
// which existed. A repo whose rows do live in .lore/data gets exactly its
// real files, never clutter or a dead writer's tmp file. Break-verified:
// asking Ignored(ctx, root, nil) (the probes) fails the linked case.
func TestIgnoredRowFilesRealOnly(t *testing.T) {
	ctx := context.Background()
	t.Run("linked repo, /.lore/ ignored", func(t *testing.T) {
		root := rowFilesRepo(t, "/.lore/\n", ".lore/stores.yaml")
		got, err := IgnoredRowFiles(ctx, root, DataRel)
		if err != nil || len(got) != 0 {
			t.Fatalf("IgnoredRowFiles = %v, %v; want nothing (no rows live here)", got, err)
		}
	})
	t.Run("own rows, /.lore/ ignored", func(t *testing.T) {
		root := rowFilesRepo(t, "/.lore/\n", ".lore/data/_meta.json", ".lore/data/tasks/tsk_0001.json",
			".lore/data/tasks/.DS_Store", ".lore/data/tasks/._tsk_0001.json", ".lore/data/tasks/.tmp-0a1b")
		got, err := IgnoredRowFiles(ctx, root, DataRel)
		if err != nil {
			t.Fatal(err)
		}
		paths := make([]string, 0, len(got))
		for p, rule := range got {
			paths = append(paths, p)
			if rule != ".gitignore:1:/.lore/" {
				t.Errorf("%s: rule %q", p, rule)
			}
		}
		sort.Strings(paths)
		if want := []string{".lore/data/_meta.json", ".lore/data/tasks/tsk_0001.json"}; !reflect.DeepEqual(paths, want) {
			t.Fatalf("ignored = %v, want the real row files %v", paths, want)
		}
	})
	t.Run("own rows, nothing ignored", func(t *testing.T) {
		root := rowFilesRepo(t, "node_modules/\n", ".lore/data/_meta.json")
		if got, err := IgnoredRowFiles(ctx, root, DataRel); err != nil || len(got) != 0 {
			t.Fatalf("IgnoredRowFiles = %v, %v; want nothing", got, err)
		}
	})
}
