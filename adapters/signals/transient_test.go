package signals

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitremote"
	"github.com/thesatellite-ai/lore/adapters/gitremote/gitremotetest"
	"github.com/thesatellite-ai/lore/logic/clock"
)

// holdDecide asks for the hold name on the board for c, the decision the
// migration team lock makes.
func holdDecide(s *Store, c Caller, name string) Decide {
	return func(v View) (Change, error) {
		tok, err := s.Tokens.New()
		if err != nil {
			return Change{}, err
		}
		sig, err := DecideHold(v, HoldRequest{Caller: c, Folder: folder, Name: name, TTL: 10 * time.Minute, Token: tok})
		if err != nil {
			return Change{}, err
		}
		return Change{Put: map[string]Signal{ResourcePath(folder, name): sig}}, nil
	}
}

// TestRacedTransferIsNotOffline (devco:D-1109, H-373): a fetch or push of
// the signals ref that git could not confirm while the remote still
// answers ls-remote is a raced transfer, not an unreachable remote. The
// write fetches again and decides again: it takes the hold when it is
// free, stops with the holder's *HeldError when a teammate has it (the
// migration team lock's E_MIGRATE_LOCKED), and only a transfer that keeps
// failing maxTransient times in a row is an *OfflineError, one that names
// git's line. A remote that does not answer stays "remote unreachable".
func TestRacedTransferIsNotOffline(t *testing.T) {
	ctx := context.Background()
	const lock = "lore-migrate"
	cases := []struct {
		name  string
		setup func(f *gitremote.FaultRemote)
	}{
		{"fetch fails once", func(f *gitremote.FaultRemote) { f.UnconfirmFetch(1) }},
		{"push fails once", func(f *gitremote.FaultRemote) { f.UnconfirmPush(1) }},
		{"fetch then push fail", func(f *gitremote.FaultRemote) { f.UnconfirmFetch(1); f.UnconfirmPush(1) }},
	}
	for _, tc := range cases {
		t.Run("free/"+tc.name, func(t *testing.T) {
			w := gitremotetest.NewWorld(t)
			a := w.Clone("a")
			f := gitremote.NewFaultRemote(a.Remote)
			s := newStore(t, a, f, clock.NewFake(t0))
			tc.setup(f)
			res, err := s.Write(ctx, holdDecide(s, me, lock))
			if err != nil {
				t.Fatalf("a raced transfer on a reachable remote must be retried, got %v", err)
			}
			if res.Attempts < 2 {
				t.Fatalf("attempts = %d, want a retry", res.Attempts)
			}
			b, _, _ := originSignals(t, w)
			if _, ok := b[ResourcePath(folder, lock)]; !ok {
				t.Fatal("the hold is not on the remote")
			}
		})
		t.Run("held/"+tc.name, func(t *testing.T) {
			w := gitremotetest.NewWorld(t)
			a, b := w.Clone("a"), w.Clone("b")
			clk := clock.NewFake(t0)
			sb := newStore(t, b, b.Remote, clk)
			if _, err := sb.Write(ctx, holdDecide(sb, other, lock)); err != nil {
				t.Fatal(err)
			}
			f := gitremote.NewFaultRemote(a.Remote)
			s := newStore(t, a, f, clk)
			tc.setup(f)
			_, err := s.Write(ctx, holdDecide(s, me, lock))
			var he *HeldError
			if !errors.As(err, &he) {
				t.Fatalf("a teammate holds the lock: want *HeldError (E_MIGRATE_LOCKED), got %v", err)
			}
		})
	}

	t.Run("keeps failing", func(t *testing.T) {
		w := gitremotetest.NewWorld(t)
		a := w.Clone("a")
		f := gitremote.NewFaultRemote(a.Remote)
		s := newStore(t, a, f, clock.NewFake(t0))
		for i := 1; i <= maxTransient; i++ {
			f.UnconfirmPush(i)
		}
		_, err := s.Write(ctx, holdDecide(s, me, lock))
		var off *OfflineError
		if !errors.As(err, &off) || off.RacesLost {
			t.Fatalf("want an *OfflineError that is not RacesLost, got %v", err)
		}
		if f.Pushes() != maxTransient {
			t.Fatalf("pushes = %d, want %d", f.Pushes(), maxTransient)
		}
		if !strings.Contains(err.Error(), "cannot lock ref") || strings.Contains(err.Error(), "remote unreachable") {
			t.Fatalf("the error must name git's line and not claim the remote is unreachable: %v", err)
		}
		if w.OriginRef(CodeRepoRef) != "" {
			t.Fatal("a failed coordination write must leave the remote untouched")
		}
	})

	t.Run("unreachable stays offline", func(t *testing.T) {
		w := gitremotetest.NewWorld(t)
		a := w.Clone("a")
		f := gitremote.NewFaultRemote(a.Remote)
		s := newStore(t, a, f, clock.NewFake(t0))
		f.SetOffline(true)
		_, err := s.Write(ctx, holdDecide(s, me, lock))
		var off *OfflineError
		if !errors.As(err, &off) || off.Reason != "remote unreachable" {
			t.Fatalf("want \"remote unreachable\", got %v", err)
		}
	})

	t.Run("read falls back", func(t *testing.T) {
		w := gitremotetest.NewWorld(t)
		a := w.Clone("a")
		f := gitremote.NewFaultRemote(a.Remote)
		s := newStore(t, a, f, clock.NewFake(t0))
		if _, err := s.Write(ctx, holdDecide(s, me, lock)); err != nil {
			t.Fatal(err)
		}
		f.UnconfirmFetch(f.Fetches() + 1)
		v, err := s.Read(ctx)
		if err != nil {
			t.Fatalf("a read never fails on a raced fetch: %v", err)
		}
		if _, ok := v.Board[ResourcePath(folder, lock)]; !ok {
			t.Fatal("the read did not fall back to the last fetched copy")
		}
	})

	t.Run("drop leaves the ref", func(t *testing.T) {
		w := gitremotetest.NewWorld(t)
		a := w.Clone("a")
		f := gitremote.NewFaultRemote(a.Remote)
		s := newStore(t, a, f, clock.NewFake(t0))
		if _, err := s.Write(ctx, holdDecide(s, me, lock)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Write(ctx, func(v View) (Change, error) {
			p, err := DecideUnhold(v, me, folder, lock)
			return Change{Delete: []string{p}}, err
		}); err != nil {
			t.Fatal(err)
		}
		f.UnconfirmFetch(f.Fetches() + 1)
		if dropped, err := s.DropIfEmpty(ctx); err != nil || dropped {
			t.Fatalf("raced fetch: dropped=%v err=%v, want false, nil", dropped, err)
		}
		f.UnconfirmPush(f.Pushes() + 1)
		if dropped, err := s.DropIfEmpty(ctx); err != nil || dropped {
			t.Fatalf("raced push: dropped=%v err=%v, want false, nil", dropped, err)
		}
		if dropped, err := s.DropIfEmpty(ctx); err != nil || !dropped {
			t.Fatalf("then: dropped=%v err=%v, want true", dropped, err)
		}
	})
}
