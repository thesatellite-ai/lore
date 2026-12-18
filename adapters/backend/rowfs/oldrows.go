package rowfs

// oldrows.go — counting a folder's rows written in an older row format
// without decoding the rest (devco:D-1016, bug hunt H-278).
//
// lore doctor (and lore migrate status) counts the v1 rows of every store
// folder the repo does not attach. It read each such folder whole, which
// decoded every row file of it: ~3 s of a doctor on a 100k-commit store
// whose rows are all current, and every row held at once. A file names its
// format in its top-level "_v", so only a file that declares an older
// format (or none that reads as a number) is decoded; the counts are the
// same.

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/thesatellite-ai/lore/model/row"
)

// oldRowsDecodeHook, when set (tests only), is called with each file
// OldRows decodes in full.
var oldRowsDecodeHook func(rel string)

// OldRows counts, per table, the rows of f whose files decode to a row
// format below below (row.Row.SourceVersion), reading the files on disk
// as a full Read does; a file that does not decode is not counted.
func (f *Folder) OldRows(ctx context.Context, below int) (map[row.Table]int, error) {
	return f.OldRowsKept(ctx, below, "", nil)
}

// KnownOldRows is what a caller already knows of the row files of a
// folder's table folders without reading them from disk: the counts a
// read of their content made, for the files they had on disk at At. Why
// (bug hunt H-397, devco:D-1135): the first lore doctor after the lore
// home's cache was emptied built the cache from every row file of every
// store folder, then read each file of each unattached folder from disk
// again for these counts (13-22 s at 1.26M rows, about two minutes when
// the files were no longer in the page cache); the build's reads now
// count them (adapters/backend/git oldrowstap.go).
type KnownOldRows struct {
	// Below is the format the counts are below.
	Below int
	// At is when the files of Tables were the ones counted: a table
	// folder holding a file whose time is not older than At by
	// oldRowsSettle is read from disk (it may have changed since).
	At time.Time
	// Tables are the known table folders, by name.
	Tables map[string]KnownOldTable
}

// KnownOldTable is what is known of one table folder.
type KnownOldTable struct {
	// Names is NameSum over the folder-relative path (<table>/<file>) of
	// every row file counted: a table folder on disk with another set of
	// files is read.
	Names uint64
	// Files is how many files were counted.
	Files int
	// Old counts, per table name, the rows below the format.
	Old map[string]int
}

// NameSum adds the folder-relative path rel to the order-free sum of a
// set of row file paths (KnownOldTable.Names): the sum of each path's
// 64-bit FNV-1a.
func NameSum(sum uint64, rel string) uint64 {
	return sum + fnvString(fnvOffset, rel)
}

// FNV-1a 64 over strings and numbers without a hasher or a copy of the
// bytes: OldRowsKept and a full read's tap sum a name (and a size and a
// time) per row file, 1.26M at a time in a big store, where a hasher and
// a []byte(rel) were two allocations per file (devco:D-1135). The sums
// are hash/fnv's New64a ones, byte for byte (kept files stay valid).
const (
	fnvOffset uint64 = 14695981039346656037
	fnvPrime  uint64 = 1099511628211
)

// fnvString is h with the bytes of s added.
func fnvString(h uint64, s string) uint64 {
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime
	}
	return h
}

// fnvUint64 is h with the 8 little-endian bytes of v added.
func fnvUint64(h, v uint64) uint64 {
	for range 8 {
		h ^= v & 0xff
		h *= fnvPrime
		v >>= 8
	}
	return h
}

// OldRowTable is the table of the row file rel whose content is doc when
// OldRows counts it (a row in a format below below), "" when it does
// not: the same answer OldRows gives for a file holding doc.
func OldRowTable(rel string, doc []byte, below int) row.Table {
	if v, ok := declaredVersion(doc); ok && v >= below {
		return "" // current: nothing to count, nothing to decode
	}
	if oldRowsDecodeHook != nil {
		oldRowsDecodeHook(rel)
	}
	sr, err := decodeImportable(rel, doc)
	if err != nil {
		return ""
	}
	if r, err := sr.Decode(); err == nil && r.SourceVersion < below {
		return sr.Table
	}
	return ""
}

// oldRowsKnown counts the table folders OldRowsKept took from a
// KnownOldRows, for the tests.
var oldRowsKnown atomic.Int64

// oldRowsFormat is the layout and the rules of an oldRowsFile: bump it
// when either changes (what a file's format is: declaredVersion,
// decodeImportable), so counts kept by old rules are passed over.
const oldRowsFormat = 1

// oldRowsSettle is how old every file of a table must be before its count
// is kept: a file written in the same instant as its stat was taken could
// change again without changing its stat (git's racy-file guard, as the
// status stamp of adapters/backend/git keeps it).
const oldRowsSettle = 2 * time.Second

// oldRowsFile is what OldRowsKept keeps for one folder.
type oldRowsFile struct {
	Format int
	Below  int
	// Tables are the counts per table folder, with the sum of its files'
	// names, sizes and times they were read at
	Tables map[string]oldRowsTable
}

// oldRowsTable is one table folder's kept count.
type oldRowsTable struct {
	Sum uint64
	Old map[string]int // row.Table ─▶ rows below the format
}

// oldRowsRead counts the row files OldRowsKept read, for the tests.
var oldRowsRead atomic.Int64

// OldRowsKept is OldRows with its counts kept in the file keep (a file in
// the lore home's cache; "" keeps nothing): a table folder whose files
// have the names, sizes and times they had when it was last counted is
// not read again. Why (bug hunt H-385, devco:D-1123): lore doctor read
// every row file of every unattached folder on each run, ~10 s of a
// doctor on a 1.25M-row store whose rows had not changed. A table folder
// that is not kept but known (known, nil for none: the same set of files,
// none changed since its At) takes the known counts, and keeps them.
// known is asked only when a table folder is not kept: what it knows may
// cost a git process (devco:D-1135), which a run with every count kept
// does not start.
func (f *Folder) OldRowsKept(ctx context.Context, below int, keep string, known func() *KnownOldRows) (map[row.Table]int, error) {
	files, _, err := f.scan()
	if err != nil {
		return nil, err
	}
	rels := sortedKeys(files)
	now := time.Now()
	type table struct {
		sum     uint64
		names   uint64 // NameSum of rels
		newest  int64  // the newest file time
		settled bool
		rels    []string
	}
	tables := map[string]*table{}
	var order []string
	for _, rel := range rels { // sorted: each table's files are in name order
		name := rel[:strings.IndexByte(rel, '/')]
		t := tables[name]
		if t == nil {
			t = &table{settled: true}
			tables[name] = t
			order = append(order, name)
		}
		t.rels = append(t.rels, rel)
	}
	for _, name := range order {
		t := tables[name]
		h := fnvOffset
		for _, rel := range t.rels {
			e := files[rel]
			h = fnvUint64(fnvUint64(fnvString(h, rel), uint64(e.size)), uint64(e.mtime))
			if now.Sub(time.Unix(0, e.mtime)) < oldRowsSettle {
				t.settled = false
			}
			t.names = NameSum(t.names, rel)
			t.newest = max(t.newest, e.mtime)
		}
		t.sum = h
	}
	kept := readOldRows(keep, below)
	next := oldRowsFile{Format: oldRowsFormat, Below: below, Tables: map[string]oldRowsTable{}}
	out := map[row.Table]int{}
	var read []string // the files of the tables not kept
	var knew *KnownOldRows
	asked := false
	for _, name := range order {
		t := tables[name]
		if k, ok := kept.Tables[name]; ok && t.settled && k.Sum == t.sum {
			for tb, n := range k.Old {
				out[row.Table(tb)] += n
			}
			next.Tables[name] = k
			continue
		}
		if !asked && known != nil {
			knew, asked = known(), true
		}
		if k, ok := knownTable(knew, below, name, t.names, len(t.rels), t.newest); ok {
			oldRowsKnown.Add(1)
			for tb, n := range k.Old {
				out[row.Table(tb)] += n
			}
			if t.settled {
				next.Tables[name] = oldRowsTable{Sum: t.sum, Old: maps.Clone(k.Old)}
			}
			continue
		}
		read = append(read, t.rels...)
	}
	old := make([]row.Table, len(read)) // the table of an old row, "" otherwise
	if err := parallel(ctx, len(read), func(i int) {
		oldRowsRead.Add(1)
		b, err := readCapped(filepath.Join(f.dataDir, filepath.FromSlash(read[i])), read[i])
		if err != nil {
			return
		}
		old[i] = OldRowTable(read[i], b, below)
	}); err != nil {
		return nil, err
	}
	fresh := map[string]map[string]int{} // table folder ─▶ its counts read now
	for i, rel := range read {
		name := rel[:strings.IndexByte(rel, '/')]
		if fresh[name] == nil {
			fresh[name] = map[string]int{}
		}
		if old[i] != "" {
			out[old[i]]++
			fresh[name][old[i].String()]++
		}
	}
	for name, counts := range fresh {
		if t := tables[name]; t.settled {
			next.Tables[name] = oldRowsTable{Sum: t.sum, Old: counts}
		}
	}
	writeOldRows(keep, next)
	return out, nil
}

// knownTable is known's table folder name when it may stand in for a
// read of the table folder whose files on disk have the name sum names,
// number files and newest time newest: known for below, the same files,
// and none changed within oldRowsSettle of known.At.
func knownTable(known *KnownOldRows, below int, name string, names uint64, files int, newest int64) (KnownOldTable, bool) {
	if known == nil || known.Below != below {
		return KnownOldTable{}, false
	}
	k, ok := known.Tables[name]
	if !ok || k.Names != names || k.Files != files || !time.Unix(0, newest).Before(known.At.Add(-oldRowsSettle)) {
		return KnownOldTable{}, false
	}
	return k, true
}

// readOldRows is the counts kept in p for below (empty when none, of
// another format or for another format version).
func readOldRows(p string, below int) oldRowsFile {
	if p == "" {
		return oldRowsFile{}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return oldRowsFile{}
	}
	var f oldRowsFile
	if gob.NewDecoder(bytes.NewReader(raw)).Decode(&f) != nil || f.Format != oldRowsFormat || f.Below != below {
		return oldRowsFile{}
	}
	return f
}

// writeOldRows keeps f in p (written whole, then renamed; a failure only
// costs the next run a read).
func writeOldRows(p string, f oldRowsFile) {
	if p == "" {
		return
	}
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(&f) != nil || os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".tmp-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(buf.Bytes())
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), p) != nil {
		_ = os.Remove(tmp.Name())
	}
}

// declaredVersion is the integer a row document's top-level "_v" holds,
// read without decoding the rest; false when the document has none that
// reads as one (it is then decoded, which says why).
func declaredVersion(doc []byte) (int, bool) {
	dec := json.NewDecoder(bytes.NewReader(row.TrimBOM(doc)))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return 0, false
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return 0, false
		}
		if k != row.KeyVersion {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return 0, false
			}
			continue
		}
		v, err := dec.Token()
		if err != nil {
			return 0, false
		}
		n, ok := v.(json.Number)
		if !ok {
			return 0, false
		}
		i, err := strconv.Atoi(n.String())
		return i, err == nil
	}
	return 0, false
}
