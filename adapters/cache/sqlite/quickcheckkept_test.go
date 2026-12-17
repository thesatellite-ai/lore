package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/logic/fileuri"
)

// keptCheckCache writes a real SQLite file of several pages at p.
func keptCheckCache(t *testing.T, p string) {
	t.Helper()
	db, err := sql.Open(driverName, fileuri.URL(p, "_pragma=journal_mode(delete)"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"CREATE TABLE t(a TEXT)", "CREATE INDEX ta ON t(a)",
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 3000) INSERT INTO t SELECT hex(randomblob(40)) FROM n"} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestQuickCheckKeptReadsOnlyChangedFiles is devco:D-1123 (bug hunt
// H-385): lore doctor ran quick_check over every page of every cache on
// every run (12 s to a minute on a 1.25M-row store's caches). An ok answer
// is kept while the file's signature holds: a second check reads nothing;
// a write to the file, damage, an answer past quickCheckMaxAge or no keep
// file reads it again; damage is never kept.
func TestQuickCheckKeptReadsOnlyChangedFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "c.db")
	keep := filepath.Join(dir, "cache", QuickCheckKeptFile)
	keptCheckCache(t, p)
	check := func(step string, wantRun int64, wantOK bool) {
		t.Helper()
		quickCheckKeep.Lock()
		before := quickChecksRun
		quickCheckKeep.Unlock()
		res, err := QuickCheckKept(ctx, p, keep)
		quickCheckKeep.Lock()
		ran := quickChecksRun - before
		quickCheckKeep.Unlock()
		if ran != wantRun {
			t.Fatalf("%s: %d quick_check reads, want %d", step, ran, wantRun)
		}
		if ok := err == nil && res == QuickCheckOK; ok != wantOK {
			t.Fatalf("%s: answer %q %v, want ok=%v", step, res, err, wantOK)
		}
	}
	check("first check", 1, true)
	check("unchanged", 0, true)
	check("unchanged again", 0, true)
	db, err := sql.Open(driverName, fileuri.URL(p, "_pragma=journal_mode(delete)"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO t VALUES ('one more row')"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	check("after a write", 1, true)
	check("unchanged after the write", 0, true)
	// an answer past quickCheckMaxAge is read again
	all := readQuickChecks(keep)
	abs, _ := filepath.Abs(p)
	k := all[abs]
	k.At = time.Now().Add(-quickCheckMaxAge - time.Hour).Unix()
	all[abs] = k
	writeQuickChecks(keep, all)
	check("an old answer", 1, true)
	check("unchanged after the old answer", 0, true)
	// damage past the header (the file still opens): read and reported,
	// never kept
	b, err := os.ReadFile(filepath.Clean(p))
	if err != nil {
		t.Fatal(err)
	}
	for i := 8192; i < len(b)-4096; i++ {
		b[i] = 0x5a
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	check("damaged", 1, false)
	check("damaged again", 1, false)
	if raw, err := os.ReadFile(keep); err != nil || json.Valid(raw) == false {
		t.Fatalf("keep file: %v %q", err, raw)
	}
	// no keep file: every check reads
	quickCheckKeep.Lock()
	before := quickChecksRun
	quickCheckKeep.Unlock()
	for range 2 {
		_, _ = QuickCheckKept(ctx, p, "")
	}
	quickCheckKeep.Lock()
	defer quickCheckKeep.Unlock()
	if quickChecksRun-before != 2 {
		t.Fatalf("without a keep file %d reads, want 2", quickChecksRun-before)
	}
}
