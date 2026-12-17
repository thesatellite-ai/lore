package wire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	opsmigrate "github.com/thesatellite-ai/lore/ops/migrate"
)

// repoDBAppWith is repoDBApp with the App's options changed by edit first
// (a link target, devco:D-1120).
func repoDBAppWith(t *testing.T, meta string, edit func(*Options)) (*App, string) {
	t.Helper()
	repo := gitRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, ".lore", "data"), 0o750); err != nil {
		t.Fatal(err)
	}
	v017SharedDB(t, filepath.Join(repo, ".lore", "lore.db"))
	if meta != "" {
		if err := os.WriteFile(filepath.Join(repo, ".lore", "data", "_meta.json"), []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	actor, err := ids.Parse[ids.Actor](testActor)
	if err != nil {
		t.Fatal(err)
	}
	o := Options{RepoDir: repo, Home: t.TempDir(), Actor: actor, ModeB: V017ModeB{}}
	edit(&o)
	a, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() }) // test teardown
	return a, repo
}

// dataRowFiles lists every row file under repo's .lore/data (not _meta.json).
func dataRowFiles(t *testing.T, repo string) []string {
	t.Helper()
	var out []string
	data := filepath.Join(repo, ".lore", "data")
	err := filepath.WalkDir(data, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "_meta.json" {
			return err
		}
		rel, _ := filepath.Rel(data, p)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestMigrateRepoDBNeverFillsAMigratedOrLinkedRepo (devco:D-1120, H-382):
// `lore fix --all --migrate` wrote a linked store's task_lists and actors
// from a client repo's old .lore/lore.db into its .lore/data. lore.db is
// a source only for a repo still on the 0.1.17 format and not linked:
// a repo whose _meta.json records format 2 (its .lore/data empty after
// every row moved to the store) and a linked repo get no row from it, and
// migrate status names nothing pending; an unlinked 0.1.17 repo still
// imports its own rows.
func TestMigrateRepoDBNeverFillsAMigratedOrLinkedRepo(t *testing.T) {
	t.Parallel()
	format2 := `{"_v": 2, "format": 2, "project_id": "` + v17ProjA + `"}` + "\n"
	v1 := `{"_v": 1, "project_id": "` + v17ProjA + `"}` + "\n"
	link := func(o *Options) {
		o.RepoLinkTarget = func(context.Context) string { return "acme/demo-app" }
	}
	none := func(*Options) {}
	for _, c := range []struct {
		name, meta string
		edit       func(*Options)
		want       int
	}{
		{"format 2 recorded, .lore/data empty", format2, none, 0},
		{"linked, 0.1.17 _meta.json", v1, link, 0},
		{"linked, format 2", format2, link, 0},
		{"unlinked 0.1.17 repo imports its own rows", v1, none, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a, repo := repoDBAppWith(t, c.meta, c.edit)
			raw, err := run(t, a, opsmigrate.OpStatus, `{}`, false)
			if err != nil {
				t.Fatal(err)
			}
			if names := strings.Contains(raw, ".lore/lore.db: "); names != (c.want > 0) {
				t.Fatalf("migrate status names lore.db rows = %v, want %v:\n%s", names, c.want > 0, raw)
			}
			raw, err = run(t, a, opsmigrate.OpRun, `{}`, false)
			if err != nil {
				t.Fatal(err)
			}
			files := dataRowFiles(t, repo)
			if c.want == 0 && len(files) != 0 {
				t.Fatalf("migrate wrote %d lore.db row(s) into .lore/data: %v\n%s", len(files), files, raw)
			}
			if got := migrateOut(t, raw); got.Count != c.want {
				t.Fatalf("migrate run counted %d rows, want %d: %+v", got.Count, c.want, got)
			}
		})
	}
}
