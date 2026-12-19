package engine

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/logic/scan"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/store/memstore"
)

// meetingReads is what the stores of TestListReadsOtherStoresAtOnceD1156
// share: the reads running now, the most that ran at once, and the order
// the stores' reads were prepared in.
type meetingReads struct {
	mu       sync.Mutex
	now, max int
	prepared []store.Source
	meet     chan struct{} // closed when two reads first ran at once
	met      bool
}

// meetingBackend is one store of that test: each Read waits (up to wait)
// for another store's read to run beside it, so reads made one after
// another never overlap and reads made at once always do.
type meetingBackend struct {
	store.Backend
	name store.Source
	m    *meetingReads
	wait time.Duration
}

func (b *meetingBackend) Unwrap() store.Backend { return b.Backend }

func (b *meetingBackend) PrepareRead(context.Context) {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	b.m.prepared = append(b.m.prepared, b.name)
}

func (b *meetingBackend) Read(ctx context.Context, cursor store.Cursor) ([]store.Row, store.Cursor, error) {
	b.m.mu.Lock()
	b.m.now++
	if b.m.now > b.m.max {
		b.m.max = b.m.now
	}
	if b.m.now == 2 && !b.m.met {
		b.m.met = true
		close(b.m.meet)
	}
	meet := b.m.meet
	b.m.mu.Unlock()
	select {
	case <-meet:
	case <-time.After(b.wait):
	}
	defer func() {
		b.m.mu.Lock()
		b.m.now--
		b.m.mu.Unlock()
	}()
	return b.Backend.Read(ctx, cursor)
}

// TestListReadsOtherStoresAtOnceD1156 (devco:D-1156, bug hunt H-415): a
// List looks at every other attached store's table for move leftovers.
// After PrepareReads (each store's first-read work, in the stores' order)
// and under WithConcurrentReads those reads run at once and list the same
// rows; without the mark they stay one after another, as a command's
// first reads (a store's fetch and merge) must.
func TestListReadsOtherStoresAtOnceD1156(t *testing.T) {
	t.Parallel()
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("one CPU: nothing can read at once")
	}
	ctx := context.Background()
	reg, err := schema.NewRegistry(schema.Builtin()...)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := scan.NewRegexScanner([]scan.Rule{{ID: awsRule, Regex: `AKIA[0-9A-Z]{16}`, Keywords: []string{"akia"}, Source: scan.SourceBuiltin}})
	if err != nil {
		t.Fatal(err)
	}
	def, _ := reg.Table(schema.TableMemories)
	names := []store.Source{store.SourceRepo}
	for i := range 5 {
		names = append(names, store.Source(fmt.Sprintf("acme/folder%d", i)))
	}
	build := func(wait time.Duration) (*Engine, *meetingReads) {
		m := &meetingReads{meet: make(chan struct{})}
		opts := []Option{WithCache(newFakeCache()), WithRegistry(reg), WithScanner(sc), WithActor(testActor), WithAudit(&auditLog{})}
		for _, n := range names {
			data := memstore.NewData()
			w := &f15World{data: map[store.Source]*memstore.Data{n: data}}
			for range 3 {
				w.place(t, schema.TableMemories, mustID(t, def.Prefix), "", false, n)
			}
			mw := wait
			if n == store.SourceRepo {
				mw = 0 // the List's own store is read alone, before the others
			}
			opts = append(opts, WithStore(Attached{Name: n, Backend: &meetingBackend{Backend: data.Open(store.OpenOptions{}), name: n, m: m, wait: mw}}))
		}
		eng, err := New(opts...)
		if err != nil {
			t.Fatal(err)
		}
		return eng, m
	}

	// one after another (no mark): no two reads overlap
	serial, ms := build(100 * time.Millisecond)
	want, err := serial.List(ctx, store.SourceRepo, schema.TableMemories)
	if err != nil {
		t.Fatal(err)
	}
	if ms.max != 1 {
		t.Errorf("a List with no WithConcurrentReads read %d stores at once, want 1 (a command's first reads stay in order)", ms.max)
	}

	at, ma := build(5 * time.Second)
	at.PrepareReads(ctx)
	if !slices.Equal(ma.prepared, names) {
		t.Errorf("PrepareReads prepared %v, want each store once in the stores' order %v", ma.prepared, names)
	}
	start := time.Now()
	got, err := at.List(WithConcurrentReads(ctx), store.SourceRepo, schema.TableMemories)
	if err != nil {
		t.Fatal(err)
	}
	if ma.max < 2 {
		t.Errorf("a List under WithConcurrentReads read the other stores one after another (%d at once, %s)", ma.max, time.Since(start))
	}
	if len(got) != len(want) || len(got) != 3 {
		t.Errorf("the List read at once gave %d rows, one after another %d, want 3 each", len(got), len(want))
	}
}
