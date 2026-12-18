package sqlite

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Bug hunt H-404 (devco:D-1147): a typed table no longer builds an index
// whose fields lead the primary key (_source, id) or a longer index
// (_source; project_id beside (project_id, repo_id); kind beside (kind,
// name); ...). Every lookup such an index served still searches by an
// index, and a cache file built before keeps its rows: the upgrade drops
// the covered indexes instead of refilling every table.

// upgradeDef is a fixed table with both kinds of covered index (_source by
// the primary key, project_id by (project_id, kind)); its fingerprint as
// v0.1.99 recorded it is pinned below, so it must not change.
func upgradeDef() schema.TableDef {
	return schema.Table("upg_notes", ids.PrefixEntityTag,
		schema.Synced(),
		schema.Ref("project_id", ""),
		schema.Text("kind"),
		schema.Text("body"),
		schema.IndexOn("project_id", "kind"),
		schema.FTS("body"),
	)
}

// upgradeDefOldFingerprint is planFor(upgradeDef()).fingerprint computed by
// the code before H-404 (origin/dev at v0.1.99, layout 5).
const upgradeDefOldFingerprint = "07e7353b7b24cddec82209bde515ddf461658218f5d835aa2ab302c63566aa98"

// TestCoveredFingerprintIsTheOldOne: the fingerprint a plan recognises as
// "the same table with its covered indexes" is exactly what the previous
// release recorded, so an upgraded file takes the drop path, not a refill.
func TestCoveredFingerprintIsTheOldOne(t *testing.T) {
	t.Parallel()
	p := must(planFor(upgradeDef(), ""))
	if p.coveredFingerprint != upgradeDefOldFingerprint {
		t.Fatalf("covered fingerprint %s, the previous release recorded %s", p.coveredFingerprint, upgradeDefOldFingerprint)
	}
	if p.fingerprint == p.coveredFingerprint {
		t.Fatal("the fingerprint did not change with the covered indexes gone")
	}
	if want := []string{`"ix_upg_notes__0"`, `"ix_upg_notes__3"`}; !slices.Equal(p.covered, want) {
		t.Fatalf("covered %v, want %v (_source and project_id)", p.covered, want)
	}
	for _, def := range schema.Builtin() {
		q := must(planFor(def, ""))
		if q.coveredFingerprint == "" || len(q.covered) == 0 {
			t.Errorf("%s: no covered index (its _source index leads the primary key)", def.Name)
		}
	}
}

// indexColumns reads one index's columns in key order.
func indexColumns(t *testing.T, c *Cache, index string) []string {
	t.Helper()
	rs, err := c.db.QueryContext(context.Background(), `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
	if err != nil {
		t.Fatal(err)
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

// tableIndexes maps every index of table to its columns in key order.
func tableIndexes(t *testing.T, c *Cache, table string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, n := range strings1(t, c, `SELECT name FROM pragma_index_list(?)`, table) {
		out[n] = indexColumns(t, c, n)
	}
	return out
}

// TestNoCoveredIndexBuilt: in a cache file, no index of a typed table is
// led by the columns of another one or of the primary key, and every index
// the plan keeps is there.
func TestNoCoveredIndexBuilt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.reg = must(f.reg.With(upgradeDef()))
	c := f.open("c.db")
	for name, p := range c.st.plans {
		idx := tableIndexes(t, c, name.String())
		for n, cols := range idx {
			for m, other := range idx {
				if n != m && len(other) > len(cols) && slices.Equal(other[:len(cols)], cols) {
					t.Errorf("%s: index %s %v is covered by %s %v", name, n, cols, m, other)
				}
			}
		}
		for _, ix := range must(indexPlan(p.def)) {
			if _, built := idx[unquoteName(ix.name)]; built == ix.covered {
				t.Errorf("%s: index %s built=%v, covered=%v", name, ix.name, built, ix.covered)
			}
		}
	}
}

// explainPlan returns the EXPLAIN QUERY PLAN details of q, one per line.
func explainPlan(t *testing.T, c *Cache, q string, args ...any) string {
	t.Helper()
	rs, err := c.db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer func() { _ = rs.Close() }()
	var lines []string
	for rs.Next() {
		var id, parent, notused int
		var detail string
		if err := rs.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

// TestEveryIndexedLookupStillSearches: every lookup one of a table's
// indexes served before H-404 (the covered ones included) still searches
// the table by an index, and the statements the cache runs by source
// (Rebuild's clear, a row's delete, the FTS and reference clears) search
// by the primary key, never scan the table.
func TestEveryIndexedLookupStillSearches(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.reg = must(f.reg.With(upgradeDef()))
	c := f.open("c.db")
	for name, p := range c.st.plans {
		tq := must(ident(name.String()))
		for _, ix := range must(indexPlan(p.def)) {
			cols := ix.create[strings.LastIndex(ix.create, "(")+1 : len(ix.create)-1]
			var where []string
			args := []any{}
			for _, col := range strings.Split(cols, ", ") {
				where = append(where, col+" = ?")
				args = append(args, "x")
			}
			q := "SELECT * FROM " + tq + " WHERE " + strings.Join(where, " AND ")
			got := explainPlan(t, c, q, args...)
			if !strings.Contains(got, "SEARCH "+name.String()+" USING ") {
				t.Errorf("%s (index %s, covered=%v): %s\n%s", name, ix.name, ix.covered, q, got)
			}
		}
		bySource := map[string]string{"clearSource": p.sql.clearSource}
		byKey := map[string]string{"deleteID": p.sql.deleteID}
		if p.fts != "" {
			bySource["ftsClearSource"] = p.sql.ftsClearSource
			bySource["typedRowidsOf"] = p.sql.typedRowidsOf
			byKey["ftsDeleteID"] = p.sql.ftsDeleteID
			byKey["typedRowid"] = p.sql.typedRowid
		}
		for what, q := range bySource {
			if got := explainPlan(t, c, q, "src"); strings.Contains(got, "SCAN "+name.String()) || !strings.Contains(got, "PRIMARY KEY") && !strings.Contains(got, "sqlite_autoindex_"+name.String()) {
				t.Errorf("%s %s does not search by the primary key:\n%s", name, what, got)
			}
		}
		for what, q := range byKey {
			if got := explainPlan(t, c, q, "src", "id"); strings.Contains(got, "SCAN "+name.String()) {
				t.Errorf("%s %s scans:\n%s", name, what, got)
			}
		}
		if got := explainPlan(t, c, p.sql.refsClearSource, name.String(), "src"); strings.Contains(got, "SCAN "+name.String()) {
			t.Errorf("%s refsClearSource scans:\n%s", name, got)
		}
	}
	// lens_kindarms reads resources by kind: (kind, name) serves it now
	q := `SELECT COUNT(*) FROM (SELECT 1 FROM "` + schema.TableResources + `" WHERE "` + fieldResKind + `" = ? LIMIT 1)`
	if got := explainPlan(t, c, q, "k"); !strings.Contains(got, "USING COVERING INDEX") {
		t.Errorf("resources by kind: %s", got)
	}
}

// TestUpgradeDropsCoveredIndexesWithoutRefill: a cache file the previous
// release built (every covered index there, its fingerprint recorded) is
// brought in line by dropping those indexes: its typed rows are kept as
// they are, not refilled, also when that release left a bulk fill
// unfinished. A recorded fingerprint that is neither still refills.
func TestUpgradeDropsCoveredIndexesWithoutRefill(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.reg = must(f.reg.With(upgradeDef()))
	prj := newPrj()
	c := f.open("u.db")
	f.apply(c, store.SourceRepo, "1", f.memory(newMem(), prj, "the deploy runbook"))
	// the previous release's file: the covered indexes built and its
	// fingerprints recorded; a sentinel row only the typed table holds
	// tells a refill (which rebuilds the table from `_rows`) from a drop
	plans := c.st.plans
	for name, p := range plans {
		for _, ix := range must(indexPlan(p.def)) {
			if ix.covered {
				if _, err := c.db.Exec(ix.create); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := c.db.Exec(`UPDATE "`+tblTables+`" SET fingerprint = ? WHERE name = ?`, p.coveredFingerprint, name.String()); err != nil {
			t.Fatal(err)
		}
		tq := must(ident(name.String()))
		if _, err := c.db.Exec(`INSERT INTO ` + tq + ` ("` + colID + `", "` + colSource + `", "` + colHLC + `") VALUES ('sentinel', 'sentinel', '0')`); err != nil {
			t.Fatal(err)
		}
	}
	mem := row.Table(schema.TableMemories)
	if _, err := c.db.Exec(`INSERT INTO "`+tblDeferred+`" (name, sql) VALUES (?, ?)`, `"ix_memories__0"`, `CREATE INDEX IF NOT EXISTS "ix_memories__0" ON "memories" ("_source")`); err != nil {
		t.Fatal(err)
	}
	// a table recorded with some other fingerprint is refilled as before
	if _, err := c.db.Exec(`UPDATE "`+tblTables+`" SET fingerprint = 'older' WHERE name = ?`, schema.TableProjects); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	c = f.open("u.db")
	if err := c.ensureInit(f.ctx); err != nil { // what the first read that needs the tables does
		t.Fatal(err)
	}
	if len(c.st.plans) != len(plans) {
		t.Fatalf("%d tables after the upgrade, %d before", len(c.st.plans), len(plans))
	}
	for name, p := range c.st.plans {
		if got := strings1(t, c, `SELECT fingerprint FROM "`+tblTables+`" WHERE name = ?`, name.String()); !slices.Equal(got, []string{p.fingerprint}) {
			t.Errorf("%s: recorded fingerprint %v, want %s", name, got, p.fingerprint)
		}
		idx := tableIndexes(t, c, name.String())
		for _, nq := range p.covered {
			if _, ok := idx[unquoteName(nq)]; ok {
				t.Errorf("%s: covered index %s still there after the upgrade", name, nq)
			}
		}
		tq := must(ident(name.String()))
		sentinel := count(t, c, `SELECT COUNT(*) FROM `+tq+` WHERE "`+colID+`" = 'sentinel'`)
		switch {
		case name == schema.TableProjects && sentinel != 0:
			t.Errorf("%s: recorded with an unknown fingerprint, yet not refilled", name)
		case name != schema.TableProjects && sentinel != 1:
			t.Errorf("%s: refilled (%d sentinel rows), the upgrade should only drop its covered indexes", name, sentinel)
		}
	}
	if n := count(t, c, `SELECT COUNT(*) FROM "`+tblDeferred+`" WHERE name = ?`, `"ix_memories__0"`); n != 0 {
		t.Error("the unfinished fill of the previous release was not completed")
	}
	if hits := must(c.Search(f.ctx, mem, "runbook", 5)); len(hits) != 1 {
		t.Fatalf("search after the upgrade = %v", hits)
	}
}
