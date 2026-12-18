//go:build journeys && !windows

package journeys

// realshape_world_test.go — devco:D-1124 (hunt H-386): one team store of
// a measured real shape (tests/realshape, shapes A to D), made the way the
// real ones came to be, for the performance budget journeys:
//
//   - a laptop whose admin made the store with lore (store init, org
//     create, the folders, a seed note in each), so the row format, the
//     roster and the org file are the current lore's;
//   - the shape's history imported in one git fast-import: its exact
//     commits, rows, big commits (up to ~5,500 files), agent-signed
//     commits, open and trashed branch layers;
//   - the history rewritten once: lore store compact --agent-commits
//     (epoch 1, every agent commit re-signed as its person);
//   - the remote's other refs, to the shape's count;
//   - every remote reached through an access rule (the store's alias
//     stands for the local bare repository);
//   - a client repo linked to up to 7 of the store's folders, and an own
//     repo of the org.
//
// The counts are checked against the shape after the build, so the
// store cannot drift from what was measured. Generation is stated in the
// log; a journey builds each shape once and runs every measurement on it.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/tests/realshape"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// jRSOrg is the org of a real-shape world.
const jRSOrg = "acme"

// jRSOrgFolder is the org's own folder of the store (the roster, teams
// and company rules): its rows count, it is not one of the shape's folders.
const jRSOrgFolder = "org"

// jRSMaxLinks is how many folders a real-shape client repo reads.
const jRSMaxLinks = 7

// jRSWorld is one real-shape store and the repos that read it.
type jRSWorld struct {
	shape realshape.Shape
	w     *World
	lap   *Machine
	notes *teamharness.Remote
	shop  *teamharness.Clone // a client repo linked to up to 7 folders
	app   *teamharness.Clone // an own repo of the org
	store *teamharness.Clone // the laptop's store clone
	mate  *teamharness.Clone // a teammate's clone of the store, on another laptop
	// seeds is each folder's seed row file; folders the folders that hold
	// generated rows, in order
	seeds   map[string]string
	folders []string
	counts  realshape.Counts
	// gen is how long the history took to generate and import, build the
	// whole world
	gen, build time.Duration
}

var jRSIDRe = regexp.MustCompile(`mem_[0-9a-f]{32}`)

// jRealShape builds a world holding one store of shape s (see the file
// comment). It runs as one step of w.
func jRealShape(t *testing.T, w *World, s realshape.Shape) *jRSWorld {
	t.Helper()
	start := time.Now()
	ada := w.Persona("Ada Lund", "ada@acme.example")
	rs := &jRSWorld{shape: s, w: w, lap: ada.Laptop(), seeds: map[string]string{}}
	desk := ada.NewLaptop("desk")
	lap := rs.lap
	rs.notes = w.Remote("github.com/acme-co/notes")
	rs.shop = lap.Clone(w.Remote("github.com/globex/shop"), "shop")
	rs.app = jPlainRepo(t, lap, w.Remote("github.com/acme-co/app"), filepath.Join(lap.Home, "work", "app"))
	ctx := context.Background()

	w.Step(fmt.Sprintf("shape-%s/the-admin-makes-the-store-with-lore", s.Label), func() {
		shop := rs.shop
		lap.LoreIn(shop, "store", "init", "--name", jRSOrg, "--url", rs.notes.SSHURL(), "--yes").OK(t)
		lap.LoreIn(shop, "org", "create", "--org", jRSOrg, "--store", rs.notes.SSHURL(), "--own", "github.com/acme-co/*",
			"--key", "human:ada@acme.example", "--name", "Ada Lund", "--yes").OK(t)
		// folders, each with a seed note, until the store holds the shape's
		// folders of rows (the org's own folder counts when it holds rows)
		for i := 1; ; i++ {
			if rs.store != nil {
				rows, err := realshape.RowCounts(ctx, rs.store.Dir, lap.Environ(), "HEAD")
				if err != nil {
					t.Fatal(err)
				}
				delete(rows, jRSOrgFolder)
				if len(rows) >= s.Folders {
					break
				}
			}
			f := fmt.Sprintf("client%02d", i)
			lap.LoreIn(shop, "store", "folder", "add", jRSOrg, f).OK(t)
			out := lap.LoreIn(shop, "memory", "add", "--to", jRSOrg+"/"+f, "--body", jRSSeedBody(f), "--yes").OK(t)
			id := jRSIDRe.FindString(out.Out())
			if id == "" {
				t.Fatalf("no memory id in: %s", out.Out())
			}
			rs.seeds[f] = strings.TrimSpace(lap.LoreIn(shop, "path", "--id", id).OK(t).Stdout)
			rs.folders = append(rs.folders, f)
			if rs.store == nil {
				rs.store = &teamharness.Clone{A: lap.Actor, Dir: filepath.Dir(filepath.Dir(filepath.Dir(rs.seeds[f])))}
			}
		}
		// the client repo reads up to 7 folders: its own link first, the
		// default, then folders of the store
		links := min(jRSMaxLinks, len(rs.folders))
		lap.LoreIn(shop, "org", "link", "--org", jRSOrg, "--project", rs.folders[0], "--default", "--yes").OK(t)
		for _, f := range rs.folders[1:links] {
			lap.LoreIn(shop, "org", "link", "--org", jRSOrg, "--project", f, "--yes").OK(t)
		}
		lap.LoreIn(rs.app, "init", "--non-interactive", "--name=app").OK(t)
		lap.LoreIn(rs.app, "org", "link", "--org", jRSOrg, "--project", "app", "--own", "--yes").OK(t)
		rs.app.CommitAll("lore files")
		lap.LoreIn(rs.app, "sync").OK(t)
		// the release that verifies epochs, for the rewrite below
		lap.LoreIn(shop, "org", "config", "set", "--org", jRSOrg, "--key", "min_lore_version", "--value", "0.1.93", "--push", "--yes").OK(t)
		lap.LoreIn(shop, "sync").OK(t)
	})

	w.Step(fmt.Sprintf("shape-%s/years-of-history-arrive-and-are-re-signed-once", s.Label), func() {
		env := lap.Environ()
		dir := rs.store.Dir
		rs.store.Git("pull", "-q", "--rebase", "origin", "main")
		rows, err := realshape.RowCounts(ctx, dir, env, "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		base := realshape.Base{EpochCommits: 1}
		for _, n := range rows {
			base.Rows += n
		}
		fmt.Sscan(rs.store.Git("rev-list", "--count", "HEAD"), &base.Commits)
		plan, err := realshape.MakePlan(s, base)
		if err != nil {
			t.Fatal(err)
		}
		in := realshape.Input{Branch: "main", Admin: realshape.Person{Name: "Ada Lund", Email: "ada@acme.example"}, Tool: "codex",
			Repos: []string{"github.com/acme-co/app", "github.com/acme-co/web", "github.com/acme-co/api"},
			End:   lap.Now().Add(-time.Hour), SeedUpdated: jRSSeedUpdated(t, rs.seeds[rs.folders[0]])}
		for _, f := range rs.folders[:min(len(rs.folders), s.Folders)] {
			b, err := os.ReadFile(rs.seeds[f])
			if err != nil {
				t.Fatal(err)
			}
			in.Folders = append(in.Folders, realshape.Folder{Name: f, SeedID: strings.TrimSuffix(filepath.Base(rs.seeds[f]), ".json"),
				SeedBody: jRSSeedBody(f), Seed: string(b), Table: filepath.Base(filepath.Dir(rs.seeds[f]))})
		}
		// a shape with fewer folders than the store holds rows in (the org
		// folder's roster) puts its rows in the seed folders it has
		plan.Shape.Folders = len(in.Folders)
		genStart := time.Now()
		if _, err := realshape.Import(ctx, dir, env, plan, in); err != nil {
			t.Fatal(err)
		}
		rs.gen = time.Since(genStart)
		rs.store.Git("reset", "-q", "--hard", "main")
		rs.store.Git("push", "-q", "origin", "main", "+refs/lore/layer/*:refs/lore/layer/*", "+refs/lore/layer-trash/*:refs/lore/layer-trash/*")
		lap.LoreIn(rs.shop, "sync").OK(t)
		// the epoch: every agent commit re-signed as its person
		lap.LoreIn(rs.shop, "store", "compact", "--store", jRSOrg, "--agent-commits", "--yes").OK(t)
		lap.LoreIn(rs.shop, "sync").OK(t)
		if err := realshape.TopUpRefs(ctx, rs.notes.Dir, env, "main", s.RemoteRefs); err != nil {
			t.Fatal(err)
		}
		lap.LoreIn(rs.shop, "sync").OK(t)
		rs.counts, err = realshape.Measure(ctx, dir, rs.notes.Dir, env, "main", jRSOrgFolder)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("shape %s: %s (history generated and imported in %s)", s.Label, rs.counts, rs.gen.Round(time.Millisecond))
		rs.mate = desk.Clone(rs.notes, "notes")
	})

	w.Step(fmt.Sprintf("shape-%s/every-remote-is-reached-through-an-access-rule", s.Label), func() {
		cfg := lap.LorePath("config.yaml")
		was, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		// the alias stands for the same bare repos the harness reaches
		jWrite(t, cfg, string(was)+"access:\n  - url: git@github.com:acme-co/\n    via: "+filepath.Dir(rs.notes.Dir)+"/\n  - url: git@github.com:globex/\n    via: "+filepath.Dir(rs.shop.Dir)+"/\n")
		lap.LoreIn(rs.shop, "sync").OK(t)
		lap.LoreIn(rs.app, "sync").OK(t)
	})
	rs.build = time.Since(start)
	t.Logf("shape %s world built in %s", s.Label, rs.build.Round(time.Millisecond))
	return rs
}

// jRSSeedBody is the seed note of folder f.
func jRSSeedBody(f string) string { return "seed note of folder " + f + " about the quarterly plan" }

// jRSSeedUpdated is the updated_at of a seed row file.
func jRSSeedUpdated(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`"updated_at":\s*"([^"]+)"`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("no updated_at in %s:\n%s", path, b)
	}
	return string(m[1])
}

// TestJourneyRealShapeWorldIsTheShape: the built stores of shapes D and C
// (the small ones; A and B are built by the budget journeys) hold exactly
// the measured counts after lore made them, the history was imported and
// re-signed, and the remote's refs were topped up.
func TestJourneyRealShapeWorldIsTheShape(t *testing.T) {
	t.Parallel()
	for _, s := range []realshape.Shape{realshape.D, realshape.C} {
		t.Run(s.Label, func(t *testing.T) {
			t.Parallel()
			w := NewWorld(t)
			rs := jRealShape(t, w, s)
			if err := s.Check(rs.counts); err != nil {
				t.Error(err)
			}
		})
	}
}
