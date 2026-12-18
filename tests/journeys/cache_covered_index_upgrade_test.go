//go:build journeys && !windows

package journeys

// cache_covered_index_upgrade_test.go — devco:D-1147 (bug hunt H-404): the
// cache no longer builds an index whose fields lead a longer index or the
// (_source, id) primary key (_source, project_id beside (project_id,
// repo_id), ...). That changes every typed table's fingerprint, so the
// first command after the upgrade brings each cache file in line once: it
// drops those indexes and keeps the rows (no refill). Every command must
// answer as it did on the previous release's cache, and the cache must
// hold no covered index afterwards.

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // the cache's own driver, to read its indexes

	cachesqlite "github.com/thesatellite-ai/lore/adapters/cache/sqlite"
	"github.com/thesatellite-ai/lore/schema"
)

func TestJourneyCacheUpgradeDropsCoveredIndexesD1147(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	uma := w.Persona("Uma Reyes", "uma@acme-co.example")
	lap := uma.Laptop()
	me := w.Remote("github.com/uma-reyes/lore-me")
	memID := regexp.MustCompile(`"id": "(mem_[0-9a-f]{32})"`)
	reads := [][]string{
		{"search", "--query", "deploy", "--json"},
		{"memory", "list", "--store", "me", "--json"},
		{"task", "list", "--store", "me", "--json"},
		{"sql", "--store", "me", "--query", "select count(*) from memories_all"},
		{"sql", "--store", "me", "--query", "select count(*) from tasks_all where parent_id is not null"},
	}
	answers := func() []string {
		t.Helper()
		var out []string
		for _, args := range reads {
			out = append(out, lap.Lore(lap.Home, args...).OK(t).Stdout)
		}
		return out
	}
	caches := func() []string {
		t.Helper()
		var out []string
		err := filepath.WalkDir(lap.LorePath("cache"), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".db") {
				out = append(out, p)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	var want []string
	w.Step("day1/notes-and-tasks-on-the-previous-release", func() {
		lap.Lore(lap.Home, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
		for _, body := range []string{"The deploy gateway retries twice on 502.", "Dana reviews the deploy checklist on Mondays."} {
			lap.Lore(lap.Home, "memory", "add", "--body", body, "--to", "me", "--yes").OK(t)
		}
		cited := memID.FindStringSubmatch(lap.Lore(lap.Home, "memory", "add", "--body", "Gateway timeouts are 30 s.", "--to", "me", "--json").OK(t).Stdout)
		if cited == nil {
			t.Fatal("no memory id")
		}
		citing := memID.FindStringSubmatch(lap.Lore(lap.Home, "memory", "add", "--body", "See ${row:"+cited[1]+"} before a deploy.", "--to", "me", "--json").OK(t).Stdout)
		if citing == nil {
			t.Fatal("no memory id")
		}
		reads = append(reads, []string{"show", "--id", citing[1], "--store", "me", "--json"})
		parent := jID(t, lap.Lore(lap.Home, "task", "add", "Ship the gateway fix", "--to", "me", "--json").OK(t))
		lap.Lore(lap.Home, "task", "add", "Write the gateway test", "--parent", parent, "--to", "me", "--json").OK(t)
		want = answers()
		// the cache files as the previous release left them
		reg, err := schema.NewRegistry(schema.Builtin()...)
		if err != nil {
			t.Fatal(err)
		}
		changed := 0
		for _, p := range caches() {
			n, err := cachesqlite.AsBeforeCoveredIndexes(context.Background(), p, reg)
			if err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			changed += n
		}
		if changed == 0 {
			t.Fatal("no cache file to turn into the previous release's")
		}
		if n := coveredIndexes(t, caches()); len(n) == 0 {
			t.Fatal("the previous release's cache holds no covered index")
		}
	})

	w.Step("day2/the-upgraded-lore-answers-the-same-and-drops-the-covered-indexes", func() {
		got := answers()
		for i := range reads {
			if got[i] != want[i] {
				t.Errorf("lore %v after the upgrade answers differently:\nbefore: %s\nnow:    %s", reads[i], want[i], got[i])
			}
		}
		if n := coveredIndexes(t, caches()); len(n) != 0 {
			t.Errorf("covered indexes left after the upgrade: %v", n)
		}
		lap.Lore(lap.Home, "doctor").OK(t)
		if got := answers(); !slices.Equal(got, want) {
			t.Error("a second round of reads answers differently")
		}
	})
}

// coveredIndexes lists, over the cache files, every index of a typed table
// whose columns lead the primary key or another index of the same table.
func coveredIndexes(t *testing.T, files []string) []string {
	t.Helper()
	var out []string
	for _, f := range files {
		db, err := sql.Open("sqlite", "file:"+f+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		tables := queryStrings(t, db, `SELECT name FROM "_tables"`)
		for _, tb := range tables {
			idx := map[string][]string{}
			for _, ix := range queryStrings(t, db, `SELECT name FROM pragma_index_list(?)`, tb) {
				idx[ix] = queryStrings(t, db, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, ix)
			}
			for n, cols := range idx {
				for m, other := range idx {
					if n != m && len(other) > len(cols) && slices.Equal(other[:len(cols)], cols) {
						out = append(out, filepath.Base(f)+":"+tb+"."+n)
					}
				}
			}
		}
		_ = db.Close()
	}
	return out
}

// queryStrings reads a one-column string result; a missing table reads as
// no rows (a cache file that holds no typed tables).
func queryStrings(t *testing.T, db *sql.DB, q string, args ...any) []string {
	t.Helper()
	rs, err := db.Query(q, args...)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil
		}
		t.Fatalf("%s: %v", q, err)
	}
	defer func() { _ = rs.Close() }()
	var out []string
	for rs.Next() {
		var s string
		if err := rs.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
