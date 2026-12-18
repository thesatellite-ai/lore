package sqlite

// quickcheckkept.go — lore doctor's quick_check answers, kept while the
// file they read did not change (bug hunt H-385, devco:D-1123).
//
// PRAGMA quick_check reads every page of a cache file: on a 1.25M-row
// store's caches (GBs) 12 s to a minute of every lore doctor, to learn
// again that a file nobody wrote since the last check is sound. An ok
// answer is kept with the file's identity, size and time and its WAL's
// state (fileState, the same signature a cache stamp uses); the next check
// of the same file reuses it while that signature holds and the answer is
// younger than quickCheckMaxAge. Any write to the file (a refresh, a
// rebuild, a copy over it) changes the signature, and damage is never kept.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// quickCheckMaxAge is how long a kept ok answer stands for an unchanged
// file: a weekly full read still finds damage that left the file's stat
// as it was (a disk fault).
const quickCheckMaxAge = 7 * 24 * time.Hour

// QuickCheckKeptFile is the file name, under the lore home's cache
// folder, that keeps the answers (QuickCheckKept).
const QuickCheckKeptFile = "quickcheck.json"

// keptCheck is one kept ok answer.
type keptCheck struct {
	// File is fileState's signature of the main file, WAL is the WAL's
	File string `json:"file"`
	WAL  string `json:"wal"`
	// At is when the check ran (Unix seconds)
	At int64 `json:"at"`
}

// quickCheckKeep serializes this process's updates of a keep file (the
// doctor checks its caches at once).
var quickCheckKeep sync.Mutex

// quickChecksRun counts the quick_check reads QuickCheckKept ran, for the
// tests.
var quickChecksRun int64

// QuickCheckKept is QuickCheck with its ok answers kept in the file keep
// (a JSON file in the lore home's cache; "" keeps nothing): a file whose
// signature is the one its last ok answer was kept with, within
// quickCheckMaxAge, is not read again.
func QuickCheckKept(ctx context.Context, path, keep string) (string, error) {
	before, beforeWAL, ok := fileState(path)
	abs, err := filepath.Abs(path)
	if !ok || err != nil {
		return quickCheckCounted(ctx, path)
	}
	now := time.Now()
	if freshAsWritten(abs, before, beforeWAL) {
		// freshfile.go: this process made the file and alone wrote it, and
		// it is still as written: nothing to recheck (H-394)
		if keep != "" {
			keepQuickCheck(keep, abs, keptCheck{File: before, WAL: beforeWAL, At: now.Unix()})
		}
		return QuickCheckOK, nil
	}
	if keep == "" {
		return quickCheckCounted(ctx, path)
	}
	quickCheckKeep.Lock()
	k, found := readQuickChecks(keep)[abs]
	quickCheckKeep.Unlock()
	if found && k.File == before && k.WAL == beforeWAL && now.Sub(time.Unix(k.At, 0)) < quickCheckMaxAge {
		return QuickCheckOK, nil
	}
	res, err := quickCheckCounted(ctx, path)
	if err != nil || res != QuickCheckOK {
		return res, err
	}
	// kept only when the file did not change while it was read
	if after, afterWAL, ok := fileState(path); ok && after == before && afterWAL == beforeWAL {
		keepQuickCheck(keep, abs, keptCheck{File: before, WAL: beforeWAL, At: now.Unix()})
	}
	return res, nil
}

// keepQuickCheck keeps k as the ok answer of the file at abs in keep.
func keepQuickCheck(keep, abs string, k keptCheck) {
	quickCheckKeep.Lock()
	defer quickCheckKeep.Unlock()
	all := readQuickChecks(keep)
	for p := range all {
		if _, serr := os.Stat(p); serr != nil {
			delete(all, p) // a removed cache's answer goes with it
		}
	}
	all[abs] = k
	writeQuickChecks(keep, all)
}

// quickCheckCounted is QuickCheck, counted in quickChecksRun.
func quickCheckCounted(ctx context.Context, path string) (string, error) {
	quickCheckKeep.Lock()
	quickChecksRun++
	quickCheckKeep.Unlock()
	return QuickCheck(ctx, path)
}

// readQuickChecks is the answers kept in p (empty when none or unreadable).
func readQuickChecks(p string) map[string]keptCheck {
	all := map[string]keptCheck{}
	raw, err := os.ReadFile(p)
	if err != nil || json.Unmarshal(raw, &all) != nil {
		return map[string]keptCheck{}
	}
	return all
}

// writeQuickChecks writes all to p through a temp file and a rename (a
// failure only costs the next doctor a read).
func writeQuickChecks(p string, all map[string]keptCheck) {
	raw, err := json.Marshal(all)
	if err != nil || os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".tmp-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(bytes.TrimSpace(raw))
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), p) != nil {
		_ = os.Remove(tmp.Name())
	}
}
