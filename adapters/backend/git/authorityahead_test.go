package git

import (
	"os"
	"sync"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
)

// TestClientAndOrgStoreAreCheckedOnce: two reads that check a client
// store and its org's store from nothing at the same time check each
// history once (the client store's check waits for the org's roster
// instead of making its own), and both decide as a check of the whole
// history made on its own.
func TestClientAndOrgStoreAreCheckedOnce(t *testing.T) {
	early, late, spoofed := mustID[ids.Memory](t), mustID[ids.Memory](t), mustID[ids.Memory](t)
	const stamp = "2026-01-02T00:00:00.000Z"
	c := newClientTeam(t, true, map[string]string{"shop/readme.txt": "x"})
	c.client.commitDated(c.max.email, beforeLeft, beforeLeft, map[string]string{clientPath("memories", early): stampedRow(early, c.max.actor, stamp, "early")})
	c.client.commitDated(c.max.email, afterLeft, afterLeft, map[string]string{clientPath("memories", late): stampedRow(late, c.max.actor, stamp, "late")})
	c.client.commitDated(c.cy.email, beforeLeft, beforeLeft, map[string]string{clientPath("memories", spoofed): stampedRow(spoofed, c.boss.actor, stamp, "says the admin")})
	b := c.open(t)
	stores := []*Backend{b, c.org}
	heads := make([]string, len(stores))
	for i, s := range stores {
		var err error
		if heads[i], err = s.head(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for range 5 {
		for _, s := range stores {
			if p := s.authorityPath(); p != "" {
				for _, f := range []string{p, p + authorityBaseSuffix} {
					if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
				}
			}
			newProcess(s)
		}
		before := FullReplays()
		got, errs := make([]*authority, len(stores)), make([]error, len(stores))
		var wg sync.WaitGroup
		for i, s := range stores {
			wg.Go(func() { got[i], errs[i] = s.authorityOf(t.Context(), heads[i]) })
		}
		wg.Wait()
		if n := FullReplays() - before; n != len(stores) {
			t.Errorf("%d whole histories checked for %d stores, want each once", n, len(stores))
		}
		for i, s := range stores {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			commits, err := s.replayCommits(t.Context(), heads[i])
			if err != nil {
				t.Fatal(err)
			}
			want, err := s.replay(t.Context(), heads[i], commits)
			if err != nil {
				t.Fatal(err)
			}
			sameAuthority(t, got[i], want)
		}
		if len(got[0].held) == 0 {
			t.Fatal("the client store holds nothing back: the fixture lost its point")
		}
	}
}
