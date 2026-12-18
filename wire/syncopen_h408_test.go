package wire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestFirstSyncAfterCommitChecksFillsNoCacheD1145 is devco:D-1145 (bug
// hunt H-408): since the commit checks open the stores row-only
// (devco:D-1131), the first full open after them, most often the next
// `lore sync`, built the SQLite row cache of every attached store (8 s on
// a laptop with a store of the measured shape A), though a sync exchanges
// row files at the git level and reads no cache. lore sync opens row-only
// now; the first command that queries a cache builds it, with every row.
func TestFirstSyncAfterCommitChecksFillsNoCacheD1145(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	w := newOrgWorld(t)
	ctx := context.Background()
	mira := w.home(t, "mira")
	h := orgHostAt(t, w.repo, mira)
	if _, err := h.Create(ctx, opsorgcmd.CreateIn{Org: "agency", Store: "agency", OrgFolder: "org", Own: []string{"github.com/agency/*"},
		Key: "human:mira@agency.example", Name: "Mira", Handle: "mira"}, true); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := h.Link(ctx, opsorgcmd.LinkIn{Org: "agency", Project: "acme"}, true); err != nil {
		t.Fatalf("link: %v", err)
	}
	const note = "the harbor warehouse dock schedule moves to the east gate"
	app, err := New(StandaloneOptions(w.repo, mira, w.repo, "test"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, app, opsmemory.OpAdd, `{"body":"`+note+`","to":"agency/org"}`, true); err != nil {
		t.Fatalf("memory add --to agency/org: %v", err)
	}
	_ = app.Close()
	t.Chdir(w.repo)

	// caches emptied (an upgrade, a cleared cache), then lore sync
	if err := os.RemoveAll(filepath.Join(mira, cacheDir)); err != nil {
		t.Fatal(err)
	}
	opts := StandaloneOptions(w.repo, mira, w.repo, "test")
	opts.Sync = coreStub{}
	a, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	if _, err := run(t, a, opssync.OpRun, `{}`, false); err != nil {
		t.Fatalf("lore sync: %v", err)
	}
	a.mu.Lock()
	st := a.st
	a.mu.Unlock()
	if st == nil {
		t.Fatal("lore sync never opened the stores")
	}
	if !st.refreshPending {
		t.Error("lore sync filled the caches of the stores it opened; want the row-only open (no cache refresh)")
	}
	stores := append(st.eng.Stores(), store.SourceRepo)
	if len(stores) < 2 {
		t.Fatalf("stores %v: want the org store attached", stores)
	}
	for _, name := range stores {
		if cur, err := st.caches.Cursor(ctx, name); err == nil && cur != "" {
			t.Errorf("store %s's cache was filled by lore sync (cursor %q); want it left for a command that queries it", name, cur)
		}
	}

	// the next command that queries a cache builds it, with the store's row
	out, err := run(t, a, opsmemory.OpSearch, `{"query":"harbor warehouse"}`, false)
	if err != nil {
		t.Fatalf("memory search after the sync: %v", err)
	}
	if !strings.Contains(out, "dock schedule") {
		t.Errorf("memory search after the sync did not find the store's note:\n%s", out)
	}
}
