//go:build stories && !windows

package stories

// R271_linked_ignored_lore_test.go — issue #271 from nothing, every shape it
// was reported in (devco:D-1081, D-1083; page R271-linked-repo-ignored-lore.md).
//
// A code repo whose .gitignore excludes /.lore/ is linked to an org store
// folder as its default (`lore org link --own --default`): its rows live in
// the store, so `lore sync` must exchange the store whatever its ignored
// .lore/ still holds. lore 0.1.89 refused there with E_SYNC_DATA_IGNORED
// naming probe files that did not exist; 0.1.90 fixed the empty case but
// still refused when .lore/data held files from before the link (init's
// _meta.json, lore's bookkeeping rows, 0.1.17 entity_tags links of moved
// rows), and the moved rows never reached the store remote.
//
// Each variant is its own world, from nothing: a fresh HOME, a bare repo as
// the org store's remote, a code repo, the real binary. Every variant ends
// the same way: the commit hook takes the ignore commit, `lore sync` exits 0
// without E_SYNC_DATA_IGNORED, every row the repo wrote or moved is on the
// store remote, and `lore doctor` warns about no ignored lore data.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/journeys"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

const (
	r271Org    = "acme"
	r271Own    = "github.com/acme-co/*"
	r271Folder = r271Org + "/demo-app"
	// r271NoRows starts the line `lore row move` prints once a linked repo
	// keeps no rows of its own (W_REPO_NO_ROWS).
	r271NoRows = "this repo keeps no rows of its own now: they live in " + r271Folder
)

// r271TaskID finds the task id a `lore task add` printed.
var r271TaskID = regexp.MustCompile(`tsk_[0-9a-f]+`)

// r271ID is a made-up row id of prefix p (lore's id shape).
func r271ID(p string, n int) string {
	return fmt.Sprintf("%s_019a0000000070008000%012x", p, n)
}

// r271World is one variant's world: alice's laptop, the org store's remote
// and the code repo's clone.
type r271World struct {
	s     *Story
	alice *journeys.Machine
	store *teamharness.Remote
	app   *teamharness.Clone
}

func r271New(t *testing.T) *r271World {
	s := New(t, "R271")
	w := &r271World{s: s, alice: s.Person("Alice Doe", "alice@acme.example"), store: s.Remote("github.com/acme-co/notes")}
	remote := s.Seed(s.Remote("github.com/acme-co/demo-app"), func(dir string) { PlainRepo(t, dir) })
	w.app = w.alice.Clone(remote, "demo-app")
	return w
}

func (w *r271World) lore(args ...string) teamharness.Result {
	w.s.T.Helper()
	return w.alice.LoreIn(w.app, args...)
}

// task adds a task (to: "" = where a write with no --to goes) and returns its id.
func (w *r271World) task(t *testing.T, title, to string) string {
	t.Helper()
	args := []string{"task", "add", "--title", title, "--commitment", "accepted", "--body", "r271"}
	if to != "" {
		args = append(args, "--to", to)
	}
	add := w.lore(args...).OK(t)
	id := r271TaskID.FindString(add.Out())
	if id == "" {
		t.Fatalf("no task id in:\n%s", add.Out())
	}
	return id
}

// link makes the org store and links the repo to its folder as its default.
func (w *r271World) link(t *testing.T) {
	t.Helper()
	w.lore("store", "init", "--name", r271Org, "--url", w.store.SSHURL(), "--yes").OK(t)
	w.lore("org", "create", "--org", r271Org, "--store", w.store.SSHURL(), "--own", r271Own,
		"--key", "human:alice@acme.example", "--name", "Alice", "--yes").OK(t)
	w.lore("org", "link", "--org", r271Org, "--project", "demo-app", "--own", "--default", "--yes").OK(t)
}

// ignoreLore makes .gitignore exclude /.lore/ (taking .lore out of the
// index when it was committed) and commits through the commit hook.
func (w *r271World) ignoreLore(t *testing.T) {
	t.Helper()
	if w.app.Git("ls-files", ".lore") != "" {
		w.app.Git("rm", "-r", "-q", "--cached", ".lore")
	}
	w.app.WriteFile(".gitignore", "/.lore/\n")
	w.app.CommitAll("lore rows live in the store")
}

// dataFile writes a file under the repo's .lore/data.
func (w *r271World) dataFile(t *testing.T, rel, body string) string {
	t.Helper()
	p := filepath.Join(w.app.Dir, ".lore", "data", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// tagLink writes a 0.1.17 entity_tags link file tagging task id with tag,
// as a migrated repo keeps it (lore today carries tags in each row's
// tag_ids; these files are what the older lore left), and returns its path.
func (w *r271World) tagLink(t *testing.T, n int, task, tag string) string {
	t.Helper()
	link := r271ID("etg", n)
	return w.dataFile(t, "entity_tags/"+link+".json", `{"_table": "entity_tags", "_v": 2, "created_at": "2026-11-01T09:00:00.000000000Z", "entity_id": "`+task+
		`", "entity_table": "tasks", "id": "`+link+`", "tag_id": "`+tag+`", "updated_at": "2026-11-01T09:00:00.000000000Z"}`+"\n")
}

// syncs is the end every variant shares: sync exits 0 with no
// E_SYNC_DATA_IGNORED, each id is on the store remote, doctor is quiet
// about ignored lore data.
func (w *r271World) syncs(t *testing.T, ids ...string) {
	t.Helper()
	r := w.lore("sync", "run")
	if r.Code != 0 || strings.Contains(r.Out(), "E_SYNC_DATA_IGNORED") {
		t.Fatalf("#271: lore sync in a linked repo that ignores /.lore/ exited %d:\n%s", r.Code, r.Out())
	}
	for _, id := range ids {
		if len(w.store.FilesMatching("main", id)) == 0 {
			t.Fatalf("#271: %s is not on the store remote after lore sync: a teammate never receives it", id)
		}
	}
	w.lore("doctor").Never(t, "git ignores lore files under .lore/data", ".lore/data is gitignored")
}

// r271Count counts the .json files under the repo's .lore/data.
func r271Count(t *testing.T, app *teamharness.Clone) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(filepath.Join(app.Dir, ".lore", "data"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".json") {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStoryR271LinkedRepoIgnoredLore(t *testing.T) {
	t.Parallel()

	// The owner's ask: /.lore/ ignored from the start, lore init before the
	// link, tagged tasks written into the repo (with the entity_tags links
	// a migrated repo keeps), link, every row moved, sync.
	t.Run("ignored-init-tagged-rows-moved", func(t *testing.T) {
		w := r271New(t)
		w.s.Step("R271/ignored-init-tagged-rows-moved", func() {
			w.app.WriteFile(".gitignore", "/.lore/\n")
			w.app.CommitAll("keep lore files out of the repo")
			w.lore("init").OK(t)
			first := w.task(t, "Fix the login page", "repo")
			second := w.task(t, "Rate-limit the login API", "repo")
			w.lore("tag", "add", "--name", "ui", "--to", "repo").OK(t)
			w.lore("tag", "attach", "--on-id", first, "--tag", "ui").OK(t)
			w.lore("tag", "attach", "--on-id", second, "--tag", "ui").OK(t)
			links := []string{w.tagLink(t, 1, first, r271ID("tag", 1)), w.tagLink(t, 2, second, r271ID("tag", 1))}
			w.link(t)
			moved := w.lore("row", "move", "--from", "repo", "--to", r271Folder, "--yes").OK(t)
			w.ignoreLore(t)
			w.syncs(t, first, second)
			moved.Says(t, r271NoRows)
			for _, l := range links {
				if _, err := os.Stat(l); err == nil {
					t.Fatalf("a moved task's entity_tags link stayed in .lore/data: %s", filepath.Base(l))
				}
			}
		})
	})

	// lore init, then the link: .lore/data holds only what init wrote.
	t.Run("init-files-only", func(t *testing.T) {
		w := r271New(t)
		w.s.Step("R271/init-files-only", func() {
			w.lore("init").OK(t)
			w.app.CommitAll("lore init")
			w.link(t)
			w.ignoreLore(t)
			id := w.task(t, "Rotate the session keys", "")
			if n := r271Count(t, w.app); n == 0 {
				t.Fatalf("lore init wrote nothing into .lore/data: the variant has no init files")
			}
			w.syncs(t, id)
		})
	})

	// Only entity_tags links an older move left (their rows long in the store).
	t.Run("leftover-entity-tags-only", func(t *testing.T) {
		w := r271New(t)
		w.s.Step("R271/leftover-entity-tags-only", func() {
			w.lore("init").OK(t)
			w.link(t)
			for i := range 92 {
				w.tagLink(t, i+1, r271ID("tsk", i+1), r271ID("tag", 1))
			}
			w.ignoreLore(t)
			id := w.task(t, "Rotate the session keys", "")
			w.syncs(t, id)
			if n := r271Count(t, w.app); n < 92 {
				t.Fatalf("the leftover links were deleted unasked: %d files left in .lore/data", n)
			}
		})
	})

	// The reporter's script from the reopen comment, step for step.
	t.Run("reporter-script", func(t *testing.T) {
		w := r271New(t)
		w.s.Step("R271/reporter-script", func() {
			w.lore("init").OK(t)
			id := w.task(t, "Fix the login page", "repo")
			w.lore("tag", "add", "--name", "ui", "--to", "repo").OK(t)
			w.lore("tag", "attach", "--on-id", id, "--tag", "ui").OK(t)
			w.app.CommitAll("lore rows in the repo")
			w.app.Git("push", "-q", "origin", "main")
			w.link(t)
			w.lore("row", "move", "--from", "repo", "--to", r271Folder, "--dry-run").OK(t)
			moved := w.lore("row", "move", "--from", "repo", "--to", r271Folder, "--yes").OK(t)
			w.lore("row", "move", "--from", "repo", "--to", r271Folder, "--dry-run").OK(t).Says(t, "nothing to move")
			w.ignoreLore(t)
			w.app.Git("push", "-q", "origin", "main")
			w.syncs(t, id)
			moved.Says(t, r271NoRows)
		})
	})

	// The real repo's shape: after every row moved, .lore/data held
	// _meta.json, 5 actors, 92 entity_tags links of moved rows, 1 project
	// and 1 tag.
	t.Run("owner-real-shape", func(t *testing.T) {
		w := r271New(t)
		w.s.Step("R271/owner-real-shape", func() {
			w.lore("init").OK(t)
			id := w.task(t, "Fix the login page", "repo")
			w.app.CommitAll("lore rows in the repo")
			w.link(t)
			w.lore("row", "move", "--from", "repo", "--to", r271Folder, "--yes").OK(t)
			w.ignoreLore(t) // from here on .lore/ is out of git, as in the real repo
			data := filepath.Join(w.app.Dir, ".lore", "data")
			entries, err := os.ReadDir(data)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries { // keep init's _meta.json; lay out the rest as the real repo had it
				if e.Name() != "_meta.json" {
					if err := os.RemoveAll(filepath.Join(data, e.Name())); err != nil {
						t.Fatal(err)
					}
				}
			}
			for i := range 5 {
				w.dataFile(t, "actors/"+r271ID("act", i+1)+".json", "{}\n")
			}
			for i := range 92 {
				w.tagLink(t, i+1, id, r271ID("tag", 1))
			}
			w.dataFile(t, "projects/"+r271ID("prj", 1)+".json", "{}\n")
			w.dataFile(t, "tags/"+r271ID("tag", 1)+".json", "{}\n")
			if n := r271Count(t, w.app); n != 100 {
				t.Fatalf(".lore/data holds %d files, want the real shape's 100 (_meta.json, 5 actors, 92 links, a project, a tag)", n)
			}
			w.app.CommitAll("a commit beside the leftovers") // the commit hook with the real shape on disk
			w.syncs(t, id)
		})
	})
}
