package wire

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
	"github.com/thesatellite-ai/lore/store"
)

// heldWhy is a held push's reason as the git backend words it.
const heldWhy = "you are marked as left in acme; 2 local commit(s) kept on this machine, not pushed"

// TestHeldStoreLine (devco:D-1065): a held folder's line says held, never
// "up to date"; commits that still came in stay on the line beside it.
func TestHeldStoreLine(t *testing.T) {
	t.Parallel()
	held := opsstores.PushHeldLine(heldWhy)
	if got := heldStoreLine("store acme/web: up to date", "acme/web", opssync.StoreStatusUpToDate, held); got != "store acme/web: held: "+heldWhy {
		t.Errorf("up to date + held = %q", got)
	}
	counts := "store acme/org: pulled (sent 0, received 3, merged 0, refused 0)"
	if got := heldStoreLine(counts, "acme/org", opssync.StoreStatusPulled, held); got != counts+"; held: "+heldWhy {
		t.Errorf("pulled + held = %q", got)
	}
}

// TestSetupSyncLineOfAHeldPush: outside a code repo the store's one line
// says held with the reason; the waiting org store push reports held, not
// a "store push:" problem printed again under it (devco:D-1065).
func TestSetupSyncLineOfAHeldPush(t *testing.T) {
	t.Parallel()
	r := opssync.StoreReport{Store: "acme", Status: opssync.StoreStatusHeld, Held: opsstores.PushHeldLine(heldWhy)}
	lines := syncStoreLines(r, "")
	if len(lines) != 1 || lines[0] != "store acme: held: "+heldWhy {
		t.Fatalf("lines = %q", lines)
	}
	p := orgPushReport("acme", opsstores.PushOut{}, storeNowPush{held: heldWhy}, errs.New(errs.Refused, "store push: "+heldWhy))
	if !p.PushHeld || len(p.Problems) != 0 || p.Held != "held: "+heldWhy {
		t.Fatalf("waiting org store push report = %+v", p)
	}
	w, code := waitingPushReport("https://example.com/acme/team", p)
	if w.Status != opssync.StoreStatusHeld || code != errs.Refused || w.Error != "" {
		t.Fatalf("waiting push report = %+v, code %s", w, code)
	}
}

// TestSayHeldQuietInsideSync: `lore sync` says a held push on the store's
// line, so the "lore: store …" note is not printed beside it; any other
// command that pushes still prints it.
func TestSayHeldQuietInsideSync(t *testing.T) {
	t.Parallel()
	if heldOnStoreLine(context.Background()) {
		t.Fatal("a plain command marked as lore sync")
	}
	if !heldOnStoreLine(withHeldOnStoreLine(context.Background())) {
		t.Fatal("lore sync not marked")
	}
	var b strings.Builder
	sp := &storePush{name: "acme", notes: &b}
	if _, err := sp.sayHeld(withHeldOnStoreLine(context.Background()), store.SyncReport{Held: heldWhy}, nil); err != nil || b.Len() != 0 {
		t.Fatalf("inside lore sync sayHeld printed %q", b.String())
	}
	_, _ = sp.sayHeld(context.Background(), store.SyncReport{Held: heldWhy}, nil)
	if !strings.Contains(b.String(), heldWhy) {
		t.Fatalf("outside lore sync sayHeld printed %q", b.String())
	}
}
