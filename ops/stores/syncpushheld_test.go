package stores

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// TestSyncAllSaysAHeldPushOnce (devco:D-1065, bug hunt H-328): a push lore
// kept on this machine (store.SyncReport.Held: a roster hold, a writer
// with no actor row, a removed member's commits …) is no "up to date".
// The first folder of the clone says held with the reason, its sibling
// points at it, and HeldPushError names the store once with E_REFUSED.
// A store whose push went out is untouched.
func TestSyncAllSaysAHeldPushOnce(t *testing.T) {
	t.Parallel()
	why := "you are marked as left in acme; 2 local commit(s) kept on this machine, not pushed"
	s := fakeSyncer{
		names: []store.Source{store.SourceRepo, "me", "acme/web", "acme/org"},
		reps: map[store.Source]store.SyncReport{
			"me":       {Clone: "c-me", Sent: 1, Pushed: true},
			"acme/web": {Clone: "c-acme", Held: why},
			"acme/org": {Clone: "c-acme", Held: why, Received: 3},
		},
	}
	out, err := SyncAll(context.Background(), s, "")
	if err != nil {
		t.Fatalf("SyncAll err = %v; the sync's caller decides the exit after every store", err)
	}
	got := map[string]Report{}
	for _, r := range out.Stores {
		got[r.Store] = r
	}
	if r := got["me"]; r.PushHeld || r.Held != "" {
		t.Errorf("a store whose push went out says held: %+v", r)
	}
	if r := got["acme/web"]; !r.PushHeld || r.HeldBy != "" || r.Held != "held: "+why {
		t.Errorf("first folder of the held clone: %+v", r)
	}
	if r := got["acme/org"]; !r.PushHeld || r.HeldBy != "acme/web" || strings.Contains(r.Held, why) || r.Received != 3 {
		t.Errorf("sibling folder must point at acme/web, not repeat the reason, and keep its counts: %+v", r)
	}
	herr := HeldPushError(out.Stores)
	if !errs.Has(herr, errs.Refused) || strings.Count(herr.Error(), "acme/") != 1 || !strings.Contains(herr.Error(), "held the push of store acme/web") {
		t.Fatalf("HeldPushError = %v, want one E_REFUSED naming acme/web once", herr)
	}
	if strings.Contains(herr.Error(), why) {
		t.Errorf("the error repeats the reason the store line already says: %v", herr)
	}
}

// TestHeldPushErrorNilWhenNothingHeld: a normal sync exits 0 as before.
func TestHeldPushErrorNilWhenNothingHeld(t *testing.T) {
	t.Parallel()
	if err := HeldPushError([]Report{{Store: "me", Sent: 2, Pushed: true}, {Store: "acme", HeldBy: "acme/web", Held: "held: waiting on acme/web's conflict"}}); err != nil {
		t.Fatalf("HeldPushError = %v on a sync with no push kept on the machine", err)
	}
}
