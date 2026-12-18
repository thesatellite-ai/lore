package engine

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/store/memstore"
)

// overlapSafety is how long overlapCache's Apply waits for the read-ahead
// before it gives up. Not a speed bar: a read-ahead that exists arrives at
// once, and only an engine that reads one store after another waits it
// out, so it is long enough for the slowest runner (3 s was not on a
// loaded one, devco:D-1055).
const overlapSafety = time.Minute

// overlapCache is fakeCache whose Apply of the first source waits until
// the next source's cursor was read: it returns only when the engine reads
// ahead while it applies (RefreshAll), and gives up after overlapSafety
// otherwise.
type overlapCache struct {
	*fakeCache
	first, next store.Source
	nextRead    chan struct{}
	once        sync.Once
	overlapped  bool
}

func (c *overlapCache) Cursor(ctx context.Context, src store.Source) (store.Cursor, error) {
	if src == c.next {
		c.once.Do(func() { close(c.nextRead) })
	}
	return c.fakeCache.Cursor(ctx, src)
}

func (c *overlapCache) Apply(ctx context.Context, src store.Source, rows []store.Row, next store.Cursor) error {
	if src == c.first {
		select {
		case <-c.nextRead:
			c.overlapped = true
		case <-time.After(overlapSafety):
		}
	}
	return c.fakeCache.Apply(ctx, src, rows, next)
}

// TestRefreshAllReadsAheadInOrder (bug hunt H-282, devco:D-1020): the
// cache build of several stores reads the next store while the cache
// applies the current one, applies them in order with the same rows a
// Refresh per store applies, and stops at a store that fails, naming it,
// with the stores before it applied.
func TestRefreshAllReadsAheadInOrder(t *testing.T) {
	t.Parallel()
	oc := &overlapCache{fakeCache: newFakeCache(), next: agency, nextRead: make(chan struct{})}
	f := setup(t, WithCache(oc))
	oc.first = store.SourceRepo // armed after setup's own write
	ctx := context.Background()
	id, err := uuidIDs{}.NewID(ids.PrefixProject)
	if err != nil {
		t.Fatal(err)
	}
	sr, err := store.FromRow(row.Row{Table: schema.TableProjects, ID: id, HLC: hlc.Next(hlc.HLC{}, time.Now(), testActor), Fields: map[string]value.Value{"name": txt("pulled")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.agency.Open(store.OpenOptions{}).Write(ctx, []store.Change{{Row: sr}}); err != nil {
		t.Fatal(err)
	}
	if failed, err := f.eng.RefreshAll(ctx, []store.Source{store.SourceRepo, agency}); err != nil {
		t.Fatalf("RefreshAll: %s: %v", failed, err)
	}
	if !oc.overlapped {
		t.Fatal("the next store was not read while the first one was applied")
	}
	oc.mu.Lock()
	_, got := oc.rows[agency][store.Key{Table: schema.TableProjects, ID: id}]
	_, own := oc.rows[store.SourceRepo][store.Key{Table: schema.TableProjects, ID: f.project}]
	oc.mu.Unlock()
	if !got || !own {
		t.Fatalf("rows applied: agency row %v, repo row %v", got, own)
	}
	// every cursor moved: a second pass applies nothing
	for _, s := range []store.Source{store.SourceRepo, agency} {
		if n, err := f.eng.Refresh(ctx, s); err != nil || n != 0 {
			t.Fatalf("refresh of %s after RefreshAll applied %d rows (%v)", s, n, err)
		}
	}
	// an unknown store fails, named; the one before it is applied
	if err := oc.Rebuild(ctx, store.SourceRepo); err != nil {
		t.Fatal(err)
	}
	failed, err := f.eng.RefreshAll(ctx, []store.Source{store.SourceRepo, "nowhere", agency})
	if failed != "nowhere" || !errs.Has(err, errs.NotFound) {
		t.Fatalf("RefreshAll with an unknown store: %q %v, want nowhere and E_NOT_FOUND", failed, err)
	}
	if c, _ := oc.Cursor(ctx, store.SourceRepo); c == "" {
		t.Fatal("the store before the failing one was not applied")
	}
}

// gateSafety is how long a gated read or Apply waits for the other
// readers before it gives up (and the test fails).
const gateSafety = 20 * time.Second

// gateBackend is a backend whose full reads wait at a gate until every
// reader the test expects is inside one, or gateSafety passed: they
// return at once only when the engine reads that many stores at the same
// time.
type gateBackend struct {
	store.Backend
	g *readGate
}

// readGate counts the readers inside gateBackend reads, once armed.
type readGate struct {
	armed   atomic.Bool
	mu      sync.Mutex
	in, max int
	want    int
	full    bool // all is closed
	all     chan struct{}
}

// wait waits until the gate is full or gateSafety passed; a wait that
// timed out opens the gate, so a run that never reads stores at the same
// time fails after one wait, not one per store.
func (g *readGate) wait() {
	select {
	case <-g.all:
	case <-time.After(gateSafety):
		g.mu.Lock()
		if !g.full {
			g.full = true
			close(g.all)
		}
		g.mu.Unlock()
	}
}

func (b gateBackend) Read(ctx context.Context, cur store.Cursor) ([]store.Row, store.Cursor, error) {
	if !b.g.armed.Load() {
		return b.Backend.Read(ctx, cur)
	}
	b.g.mu.Lock()
	b.g.in++
	b.g.max = max(b.g.max, b.g.in)
	if b.g.in == b.g.want && !b.g.full {
		b.g.full = true
		close(b.g.all)
	}
	b.g.mu.Unlock()
	b.g.wait()
	defer func() { b.g.mu.Lock(); b.g.in--; b.g.mu.Unlock() }()
	return b.Backend.Read(ctx, cur)
}

// holdCache is fakeCache whose Apply holds its lock until the gate is
// full: a reader that asked the cache for its cursor while a source was
// applied waited for that Apply, so the reads ran behind the writer.
type holdCache struct {
	*fakeCache
	g *readGate
	// writer is held by an armed Apply while it waits at the gate
	writer sync.Mutex
	omu    sync.Mutex
	order  []store.Source // the sources applied while armed, in order
	// applying: an Apply began while armed; late: a cursor was asked for
	// after that (a reader that waited for the writer)
	applying, late atomic.Bool
}

func (c *holdCache) Apply(ctx context.Context, src store.Source, rows []store.Row, next store.Cursor) error {
	if c.g.armed.Load() {
		c.applying.Store(true)
		c.writer.Lock()
		c.g.wait()
		c.writer.Unlock()
		c.omu.Lock()
		c.order = append(c.order, src)
		c.omu.Unlock()
	}
	return c.fakeCache.Apply(ctx, src, rows, next)
}

func (c *holdCache) Cursor(ctx context.Context, src store.Source) (store.Cursor, error) {
	if c.applying.Load() {
		c.late.Store(true)
	}
	c.writer.Lock() // as the SQLite cache: no cursor while an Apply runs
	defer c.writer.Unlock()
	return c.fakeCache.Cursor(ctx, src)
}

// TestRefreshAllReadsSeveralAtOnce (bug hunt H-294, devco:D-1119): a cache
// built from nothing reads several stores at the same time, none of them
// waiting for the cache to finish applying another, and applies them in
// their order: one reader alone was as slow as the one cache writer.
func TestRefreshAllReadsSeveralAtOnce(t *testing.T) {
	t.Parallel()
	g := &readGate{want: 3, all: make(chan struct{})}
	hc := &holdCache{fakeCache: newFakeCache(), g: g}
	var extra []Option
	var names []store.Source
	var datas []*memstore.Data
	for i := range 5 {
		d := memstore.NewData()
		name := store.Source("folder" + string(rune('a'+i)))
		datas = append(datas, d)
		names = append(names, name)
		extra = append(extra, WithStore(Attached{Name: name, Backend: gateBackend{Backend: d.Open(store.OpenOptions{}), g: g}}))
	}
	f := setup(t, append(extra, WithCache(hc))...)
	f.eng.readers = 3
	ctx := context.Background()
	want := map[store.Source]ids.AnyID{}
	for i, d := range datas {
		id, err := uuidIDs{}.NewID(ids.PrefixProject)
		if err != nil {
			t.Fatal(err)
		}
		sr, err := store.FromRow(row.Row{Table: schema.TableProjects, ID: id, HLC: hlc.Next(hlc.HLC{}, time.Now(), testActor), Fields: map[string]value.Value{"name": txt("p")}})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Open(store.OpenOptions{}).Write(ctx, []store.Change{{Row: sr}}); err != nil {
			t.Fatal(err)
		}
		want[names[i]] = id
	}
	g.armed.Store(true)
	start := time.Now()
	if failed, err := f.eng.RefreshAll(ctx, names); err != nil {
		t.Fatalf("RefreshAll: %s: %v", failed, err)
	}
	if g.max < 3 || time.Since(start) >= gateSafety {
		t.Fatalf("at most %d stores were read at once, want 3 (reads ran one after another, or behind the cache's Apply)", g.max)
	}
	if hc.late.Load() {
		t.Fatal("a store's cursor was read after the first Apply began: its read waited for the cache writer")
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	for name, id := range want {
		if _, ok := hc.rows[name][store.Key{Table: schema.TableProjects, ID: id}]; !ok {
			t.Fatalf("%s's row was not applied", name)
		}
	}
	if !slices.Equal(hc.order, names) {
		t.Fatalf("applied in the order %v, want %v", hc.order, names)
	}
}

// TestRefreshAllCountsReadersWithTheBuildsCores is devco:D-1134 (bug hunt
// H-396): a cache built from nothing gets more cores for its build phase
// (lore doctor: eight instead of four), but RefreshAll counted its
// readers before the phase began, with the command's four: two readers,
// and the one cache writer waited on them. The phase now begins before
// the readers are counted, so the build reads four stores at once.
func TestRefreshAllCountsReadersWithTheBuildsCores(t *testing.T) {
	t.Parallel()
	g := &readGate{want: 4, all: make(chan struct{})}
	hc := &holdCache{fakeCache: newFakeCache(), g: g}
	var extra []Option
	var names []store.Source
	var datas []*memstore.Data
	for i := range 6 {
		d := memstore.NewData()
		name := store.Source("folder" + string(rune('a'+i)))
		datas = append(datas, d)
		names = append(names, name)
		extra = append(extra, WithStore(Attached{Name: name, Backend: gateBackend{Backend: d.Open(store.OpenOptions{}), g: g}}))
	}
	f := setup(t, append(extra, WithCache(hc))...)
	var procs atomic.Int32
	procs.Store(4) // the command's cap
	f.eng.procs = func() int { return int(procs.Load()) }
	ctx := WithCacheBuildPace(context.Background(), func() func() {
		procs.Store(8) // the build's cores
		return func() { procs.Store(4) }
	})
	for _, d := range datas {
		id, err := uuidIDs{}.NewID(ids.PrefixProject)
		if err != nil {
			t.Fatal(err)
		}
		sr, err := store.FromRow(row.Row{Table: schema.TableProjects, ID: id, HLC: hlc.Next(hlc.HLC{}, time.Now(), testActor), Fields: map[string]value.Value{"name": txt("p")}})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Open(store.OpenOptions{}).Write(ctx, []store.Change{{Row: sr}}); err != nil {
			t.Fatal(err)
		}
	}
	g.armed.Store(true)
	if failed, err := f.eng.RefreshAll(ctx, names); err != nil {
		t.Fatalf("RefreshAll: %s: %v", failed, err)
	}
	if g.max < 4 {
		t.Fatalf("at most %d stores were read at once while the build had eight cores, want 4", g.max)
	}
}
