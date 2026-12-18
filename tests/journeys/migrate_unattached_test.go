//go:build journeys && !windows

package journeys

// migrate_unattached_test.go — devco P-9: a store folder lore 0.1.17 made
// from a repo (`--to <org>/<folder> --create`) that the repo does not
// attach. Ana's repo attaches the root of the store "acme"; a 0.1.17
// teammate's folder billing/ (one `_v: 1` memory and its project row)
// arrives with a pull. migrate status names it as its own place with
// `lore migrate run`, doctor warns about it (never "current", never "a
// lore older than 0.1.18"), and the run upgrades it, keeps the store
// commit local (push mode manual, devco D-612) and names the push command,
// after which nothing is pending.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	muMemID = "mem_01a1dc0d2dae7306a6ad9f99e786245d"
	muPrjID = "prj_dada87779c777e1899961f60829dc2d9"
)

// muV1Files are the files a lore 0.1.17 write leaves in a new folder of a
// store (the store layout's <folder>/<table>/<id>.json): its _meta.json,
// the folder's project row and one memory, all `_v: 1`.
var muV1Files = map[string]string{
	"billing/_meta.json": `{"_v": 1, "project_id": "` + muPrjID + `"}`,
	"billing/projects/" + muPrjID + ".json": `{"_table": "projects", "_v": 1, "id": "` + muPrjID + `", "name": "billing",` +
		` "created_at": "2026-11-04T08:09:56.252002659Z", "updated_at": "2026-11-04T08:09:56.252002894Z"}`,
	"billing/memories/" + muMemID + ".json": `{"_table": "memories", "_v": 1, "id": "` + muMemID + `", "project_id": "` + muPrjID + `",` +
		` "kind": "retrieved", "body": "billing deploys on tuesdays", "source_kind": "manual",` +
		` "created_at": "2026-11-04T08:09:56.252002659Z", "updated_at": "2026-11-04T08:09:56.252002894Z"}`,
}

func TestJourneyMigrateUnattachedFolder(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	lap := w.Persona("Ana Ruiz", "ana@example.test").Laptop()
	bare := filepath.Join(w.Root, "srv", "git", "acme-notes.git")
	w.Git(w.Root, "init", "-q", "--bare", "-b", "main", bare)
	app := lap.Clone(w.Remote("github.com/acme-mu/app"), "app")

	w.Step("day1/attach-the-store-root", func() {
		lap.LoreIn(app, "init", "--non-interactive", "--name=app").OK(t)
		// devco D-613: creating a git store pushes its first commit, and says so
		lap.LoreIn(app, "store", "init", "acme", bare, "--yes").OK(t).Says(t, "on "+bare+": pushed its first commit (the store marker)")
		lap.LoreIn(app, "memory", "add", "--body", "the api runs on port 8080", "--to", "acme").OK(t)
		lap.LoreIn(app, "sync").OK(t)
	})

	w.Step("day2/a-0.1.17-folder-arrives", func() {
		seed := filepath.Join(w.Root, "seed")
		w.Git(w.Root, "clone", "-q", bare, seed)
		for rel, body := range muV1Files {
			p := filepath.Join(seed, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		w.Git(seed, "add", "-A")
		w.Git(seed, "-c", "user.name=Old Teammate", "-c", "user.email=old@example.test", "commit", "-q", "-m", "lore: write 3 row(s) in billing")
		w.Git(seed, "push", "-q", "origin", "HEAD:main")
		w.AdvanceDays(1)
		lap.LoreIn(app, "sync").OK(t)
		lap.LoreIn(app, "migrate", "status").OK(t).
			Says(t, "acme/billing", "acme/billing (a folder of the store this repo does not attach): memories 1 row, projects 1 row at v1; lore migrate run upgrades them", "--folder billing")
		lap.LoreIn(app, "doctor").
			Says(t, "row_format: row files at _v: 1 in store folders this repo does not attach", "fix: lore migrate run").
			Never(t, "older than 0.1.18")
	})

	// devco:D-1135 (bug hunt H-397): the first lore doctor after the cache
	// is gone counts the unattached folder's v1 rows from the reads of the
	// cache build that read every folder of the store (the sql lens), not
	// from the files again; a row file changed by hand earlier (not
	// committed, same name) is counted as it is on disk
	w.Step("day2/after-the-cache-is-gone-the-counts-hold-also-with-a-hand-edit", func() {
		emptyCache := func() {
			if err := os.RemoveAll(lap.LorePath("cache")); err != nil {
				t.Fatal(err)
			}
		}
		emptyCache()
		lap.LoreIn(app, "doctor").
			Says(t, "acme/billing (a folder of the store this repo does not attach): memories 1 row, projects 1 row at v1")
		var memFile string
		_ = filepath.WalkDir(lap.LorePath("stores"), func(p string, _ fs.DirEntry, err error) error {
			if err == nil && filepath.Base(p) == muMemID+".json" && filepath.Base(filepath.Dir(filepath.Dir(p))) == "billing" {
				memFile = p
			}
			return nil
		})
		if memFile == "" {
			t.Fatal("the billing memory is in no store clone")
		}
		orig, err := os.ReadFile(memFile)
		if err != nil {
			t.Fatal(err)
		}
		earlier := time.Now().Add(-time.Hour)
		if err := os.WriteFile(memFile, []byte(`{"_table": "memories", "_v": 1, "body": "half an edit`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(memFile, earlier, earlier); err != nil {
			t.Fatal(err)
		}
		emptyCache()
		lap.LoreIn(app, "doctor").
			Says(t, "acme/billing (a folder of the store this repo does not attach): projects 1 row at v1").
			Never(t, "memories 1 row")
		if err := os.WriteFile(memFile, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(memFile, earlier, earlier); err != nil {
			t.Fatal(err)
		}
		emptyCache()
		lap.LoreIn(app, "doctor").
			Says(t, "acme/billing (a folder of the store this repo does not attach): memories 1 row, projects 1 row at v1")
	})

	// devco D-612: the store is in the default push mode (manual), so the
	// run commits locally, says so and prints the command that sends it;
	// the remote moves only when that command runs
	w.Step("day2/migrate-run-upgrades-it-and-the-printed-push-sends-it", func() {
		before := w.Git(w.Root, "--git-dir", bare, "rev-parse", "main")
		lap.LoreIn(app, "migrate", "run").OK(t).
			Says(t, "Upgraded 2 rows", muMemID, muPrjID, "not pushed: store acme is in push mode manual; lore sync sends it; this store alone: lore store push --store acme").
			Never(t, ", pushed")
		if after := w.Git(w.Root, "--git-dir", bare, "rev-parse", "main"); after != before {
			t.Fatalf("lore migrate run pushed to a store in push mode manual: %s -> %s", before, after)
		}
		lap.LoreIn(app, "store", "push", "--store", "acme").OK(t).Says(t, "sent 1 commit")
		for _, rel := range []string{"billing/memories/" + muMemID + ".json", "billing/projects/" + muPrjID + ".json"} {
			if got := w.Git(w.Root, "--git-dir", bare, "show", "main:"+rel); !strings.Contains(got, `"_v": 2`) {
				t.Fatalf("the store remote still has %s at v1:\n%s", rel, got)
			}
		}
		lap.LoreIn(app, "migrate", "status").OK(t).Never(t, "pending:", "acme/billing")
		lap.LoreIn(app, "doctor").Never(t, "row_format")
	})
}
