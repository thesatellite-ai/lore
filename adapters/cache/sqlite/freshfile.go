package sqlite

// freshfile.go — a cache file this process made and alone wrote is sound
// as SQLite wrote it (bug hunt H-394, devco:D-1132).
//
// The first lore doctor after the cache folder is gone builds every cache
// file from nothing, then ran PRAGMA quick_check over each one it had just
// written: on a 1.26M-row store about 12 s of CPU reading GBs of pages to
// learn that a file nobody else touched since this process wrote it is
// sound. A handle that created its file (the open found no file) notes,
// after each of its stamps, what the file looked like then (fileState); a
// later quick check in this process of the same file, still looking exactly
// like that, has nothing to recheck: QuickCheckKept answers ok and keeps
// that answer, as it keeps one it read (quickcheckkept.go). Any write by
// another connection (another lore process, an older lore) changes the
// file's look, and one seen through this handle's own connection
// (PRAGMA data_version) ends the note for good, so the file is read in
// full again.

import (
	"context"
	"path/filepath"
	"sync"
)

// freshFiles maps a cache file's absolute path to what it looked like
// after the last stamp of the handle that created it in this process.
var freshFiles struct {
	sync.Mutex
	m map[string]stampedFiles
}

// noteFresh records s as the look of c's file after a stamp, when c
// created the file and no other connection wrote it since; otherwise it
// drops any note of the file.
func (c *Cache) noteFresh(ctx context.Context, s stampedFiles) {
	if !c.createdHere || c.writes.path == "" {
		return
	}
	abs, err := filepath.Abs(c.writes.path)
	if err != nil {
		return
	}
	if v, err := connDataVersion(ctx, c); err != nil || v != c.createdVersion || s.main == "" {
		// another connection committed to the file (or its look is
		// unknown): from now on it is checked like any other
		c.createdHere = false
		freshFiles.Lock()
		delete(freshFiles.m, abs)
		freshFiles.Unlock()
		return
	}
	freshFiles.Lock()
	defer freshFiles.Unlock()
	if freshFiles.m == nil {
		freshFiles.m = map[string]stampedFiles{}
	}
	freshFiles.m[abs] = s
}

// freshAsWritten reports whether the file at abs is one this process
// created and alone wrote, and still looks as it did after its last stamp
// (main and wal: fileState now).
func freshAsWritten(abs, main, wal string) bool {
	freshFiles.Lock()
	defer freshFiles.Unlock()
	s, ok := freshFiles.m[abs]
	return ok && s.main == main && s.wal == wal
}

// connDataVersion is PRAGMA data_version on c's one connection: it moves
// when another connection commits to the file, never for c's own commits.
func connDataVersion(ctx context.Context, c *Cache) (int64, error) {
	var v int64
	if err := c.db.QueryRowContext(ctx, "PRAGMA data_version").Scan(&v); err != nil {
		return 0, dbErr("read data version", err)
	}
	return v, nil
}
