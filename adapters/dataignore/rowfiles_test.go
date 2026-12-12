package dataignore

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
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
		got, err := IgnoredRowFiles(ctx, root, DataRel, nil)
		if err != nil || len(got) != 0 {
			t.Fatalf("IgnoredRowFiles = %v, %v; want nothing (no rows live here)", got, err)
		}
	})
	t.Run("own rows, /.lore/ ignored", func(t *testing.T) {
		root := rowFilesRepo(t, "/.lore/\n", ".lore/data/_meta.json", ".lore/data/tasks/tsk_0001.json",
			".lore/data/tasks/.DS_Store", ".lore/data/tasks/._tsk_0001.json", ".lore/data/tasks/.tmp-0a1b")
		got, err := IgnoredRowFiles(ctx, root, DataRel, nil)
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
		if got, err := IgnoredRowFiles(ctx, root, DataRel, nil); err != nil || len(got) != 0 {
			t.Fatalf("IgnoredRowFiles = %v, %v; want nothing", got, err)
		}
	})
}

// leftoverShape is the files a linked repo's ignored .lore/data still
// holds once every row moved to its store (issue #271 reopened): init's
// _meta.json, lore's bookkeeping rows (5 actors, 1 project, 1 tag) and 92
// v0.1.17 entity_tags links of rows that moved.
func leftoverShape() []string {
	out := []string{".lore/data/_meta.json", ".lore/data/projects/prj_0001.json", ".lore/data/tags/tag_0001.json"}
	for i := range 5 {
		out = append(out, ".lore/data/actors/act_"+strconv.Itoa(1000+i)+".json")
	}
	for i := range 92 {
		out = append(out, ".lore/data/entity_tags/etg_"+strconv.Itoa(1000+i)+".json")
	}
	return out
}

// TestIgnoredRowFilesLinkedLeftovers (devco:D-1083, issue #271 reopened):
// a repo that kept rows in .lore/data, then was linked to a store and had
// every row moved there, still holds lore's own files (_meta.json, actors,
// a project, a tag, 92 entity_tags links of moved rows). With /.lore/
// ignored none of them blocks anything: the repo's rows go to the store,
// so the rule reports nothing and never asks again. The same files in a
// repo that is not linked are its real rows, so all 100 are named.
// Break-verified: without the linked answer (v0.1.90's rule) the linked
// case names all 100 files.
func TestIgnoredRowFilesLinkedLeftovers(t *testing.T) {
	ctx := context.Background()
	files := leftoverShape()
	root := rowFilesRepo(t, "/.lore/\n", files...)
	asked := 0
	linked := func(context.Context) bool { asked++; return true }
	if got, err := IgnoredRowFiles(ctx, root, DataRel, linked); err != nil || len(got) != 0 {
		t.Fatalf("linked repo: IgnoredRowFiles = %d files, %v; want none (its rows live in the store)", len(got), err)
	}
	if asked != 1 {
		t.Fatalf("linked asked %d times, want once", asked)
	}
	got, err := IgnoredRowFiles(ctx, root, DataRel, func(context.Context) bool { return false })
	if err != nil || len(got) != len(files) {
		t.Fatalf("not linked: IgnoredRowFiles = %d files, %v; want all %d real files", len(got), err, len(files))
	}
	// nothing ignored: the link is never resolved
	plain := rowFilesRepo(t, "node_modules/\n", files...)
	asked = 0
	if got, err := IgnoredRowFiles(ctx, plain, DataRel, linked); err != nil || len(got) != 0 || asked != 0 {
		t.Fatalf("nothing ignored: got %v, %v, linked asked %d times; want none, never asked", got, err, asked)
	}
}
