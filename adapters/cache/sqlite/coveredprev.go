package sqlite

import (
	"context"
	"database/sql"

	"github.com/thesatellite-ai/lore/schema"
)

// AsBeforeCoveredIndexes turns the cache file at path into what lore
// before bug hunt H-404 (devco:D-1147) left: each typed table that is
// current for reg gets back the indexes a longer index covers and the
// fingerprint that release recorded. It returns how many tables it
// changed; a file with no typed tables (not a row cache) is left as it is.
//
// Why it is exported: the journey that checks an upgraded machine
// (tests/journeys) drives the lore binary and must hand it a cache file of
// the previous release, which only this package knows how to describe.
// Meant for test harnesses only; the lore binary never calls it.
func AsBeforeCoveredIndexes(ctx context.Context, path string, reg *schema.Registry) (int, error) {
	dsn, err := fileDSNExisting(path)
	if err != nil {
		return 0, err
	}
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return 0, dbErr("open "+path, err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, dbErr("begin", err)
	}
	defer func() { _ = tx.Rollback() }()
	have, err := readRecorded(ctx, tx)
	if err != nil {
		if isMissingTable(err) {
			return 0, nil
		}
		return 0, err
	}
	c := &Cache{base: reg}
	st, err := c.loadState(ctx, tx)
	if err != nil {
		return 0, err
	}
	n := 0
	for name, p := range st.plans {
		rec, ok := have[name.String()]
		if !ok || rec.fingerprint != p.fingerprint || p.coveredFingerprint == "" {
			continue
		}
		idx, err := indexPlan(p.def)
		if err != nil {
			return 0, err
		}
		for _, ix := range idx {
			if !ix.covered {
				continue
			}
			if _, err := tx.ExecContext(ctx, ix.create); err != nil {
				return 0, dbErr("create "+ix.name, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE "`+tblTables+`" SET fingerprint = ? WHERE name = ?`, p.coveredFingerprint, name.String()); err != nil {
			return 0, dbErr("record table", err)
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return 0, dbErr("commit", err)
	}
	return n, nil
}
