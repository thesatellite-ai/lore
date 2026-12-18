package gitfast

// deltabase.go — the delta-base cache of a pack reader, as git's own
// core.deltaBaseCacheLimit: the decoded objects a delta chain passes
// through, kept by pack and offset so the next object whose chain shares
// them inflates only its own delta.
//
// Why (bug hunt H-274, devco:D-1118): every OFS delta read inflated and
// applied its whole chain from the chain's root again. git packs a store's
// row files in chains up to 50 deep (they look alike), so a first lore
// doctor on a 100k-commit store (it fills the row cache by reading every
// row) inflated ~25 objects per row: 30 s of a 63 s run in zlib.

import "container/list"

// deltaBaseCacheMaxBytes bounds the decoded bytes the cache keeps (a var
// only so a test can lower it). Row files are a few hundred bytes, so 16
// MB holds tens of thousands of bases; git's default limit is 96 MB, too
// much for a command that must stay small on any store (doctor's bound).
var deltaBaseCacheMaxBytes = 16 << 20

// baseKey is one pack entry: its pack and its offset there.
type baseKey struct {
	p   *pack
	off int64
}

// baseEntry is one cached base and its place in the use order.
type baseEntry struct {
	key baseKey
	o   object
}

// deltaBases is a least-recently-used cache of decoded pack entries; the
// zero value is ready. Its owner's lock guards it (objectStore.mu, held
// for each get and put, never across the read of an entry).
type deltaBases struct {
	order *list.List // front = most recently used *baseEntry
	byKey map[baseKey]*list.Element
	bytes int
	// hits and misses count lookups (tests read them)
	hits, misses int
}

// get returns the cached entry at k.
func (c *deltaBases) get(k baseKey) (object, bool) {
	e, ok := c.byKey[k]
	if !ok {
		c.misses++
		return object{}, false
	}
	c.hits++
	c.order.MoveToFront(e)
	return e.Value.(*baseEntry).o, true
}

// put keeps o as the entry at k, dropping the least recently used ones
// past deltaBaseCacheMaxBytes. An object bigger than a quarter of the
// bound is not kept (one blob must not empty the cache).
func (c *deltaBases) put(k baseKey, o object) {
	if len(o.data) > deltaBaseCacheMaxBytes/4 {
		return
	}
	if c.byKey == nil {
		c.byKey, c.order = map[baseKey]*list.Element{}, list.New()
	}
	if e, ok := c.byKey[k]; ok {
		c.order.MoveToFront(e)
		return
	}
	c.byKey[k] = c.order.PushFront(&baseEntry{key: k, o: o})
	c.bytes += len(o.data)
	for c.bytes > deltaBaseCacheMaxBytes {
		last := c.order.Back()
		be := last.Value.(*baseEntry)
		c.order.Remove(last)
		delete(c.byKey, be.key)
		c.bytes -= len(be.o.data)
	}
}

// reset drops every entry (a store starting over, or closed).
func (c *deltaBases) reset() {
	clear(c.byKey)
	if c.order != nil {
		c.order.Init()
	}
	c.bytes = 0
}
