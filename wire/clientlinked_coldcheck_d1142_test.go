package wire

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
	opscheck "github.com/thesatellite-ai/lore/ops/check"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestColdCheckInLinkedClientRepoFillsNoCacheD1142 is devco:D-1142 (bug
// hunt H-405): in a client repo (no lore project of its own) that store
// links name by its remote, the first commit check after lore's caches
// were emptied filled the SQLite row cache of every attached store (2.2 s
// of a 2.6 s check on 16,000 row files). The secret allows' home
// (linkedAllows -> SettingsHomeStore) has no default target when the repo
// is linked to several folders and none is the default, so it asks
// RepoHomeStore -> remoteLinkedHome, which opened the stores through the
// full open that devco:D-1131 had taken out of every other step of the
// check. Both a repo with one link (the default target answers) and one
// with two links and no default keep the check's open row-only, and the
// check still reads every row (a store note's passage is refused).
func TestColdCheckInLinkedClientRepoFillsNoCacheD1142(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	for _, links := range [][]string{{"acme"}, {"acme", "acme-web"}} {
		t.Run(links[len(links)-1], func(t *testing.T) {
			coldCheckLinkedClient(t, links)
		})
	}
}

func coldCheckLinkedClient(t *testing.T, links []string) {
	w := newOrgWorld(t)
	mira := w.home(t, "mira")
	h := orgHostAt(t, w.repo, mira)
	setup := context.Background()
	if _, err := h.Create(setup, opsorgcmd.CreateIn{Org: "agency", Store: "agency", OrgFolder: "org", Own: []string{"github.com/agency/*"},
		Key: "human:mira@agency.example", Name: "Mira", Handle: "mira"}, true); err != nil {
		t.Fatalf("create: %v", err)
	}
	for _, p := range links { // never --default: with two links no folder is the default target
		if _, err := h.Link(setup, opsorgcmd.LinkIn{Org: "agency", Project: p}, true); err != nil {
			t.Fatalf("link %s: %v", p, err)
		}
	}
	app, err := New(StandaloneOptions(w.repo, mira, w.repo, "test"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, app, opsmemory.OpAdd, `{"body":"the harbor warehouse vendor is paid one week late on purpose every quarter","to":"agency/org"}`, true); err != nil {
		t.Fatalf("memory add --to agency/org: %v", err)
	}
	_ = app.Close()
	// a client repo: its .lore/ holds only the stores.yaml `lore store
	// init` writes (devco D-750), so the links name it by its remote
	lore := filepath.Join(w.repo, ".lore")
	stores, err := os.ReadFile(filepath.Join(lore, "stores.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(lore); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(lore, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lore, "stores.yaml"), stores, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(w.repo)
	// as runLocal runs `lore check leaks`, a read: no repo is set up there
	ctx := engine.WithAccess(WithNoCreate(context.Background()), op.AccessRead)
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	var inspect func(what string, st *state)
	check := func(what, text string) error {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(mira, cacheDir)); err != nil { // cold: every cache gone
			t.Fatal(err)
		}
		if err := os.WriteFile(msg, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		l, ok := StandaloneOptions(w.repo, mira, w.repo, "test").Local.Leaks.(*standaloneLeaks)
		if !ok {
			t.Fatal("no standalone leak checker")
		}
		// the check's open: inside withExtra when the leak index reads
		// folders the repo does not attach (devco:D-1173), else the App's
		var opened []*state
		withExtraClosing = func(st *state) { inspect(what, st); opened = append(opened, st) }
		defer func() { withExtraClosing = nil }()
		_, cerr := l.CheckLeaks(ctx, opscheck.LeaksIn{CommitMsg: msg})
		a, aerr := l.appOf()
		if aerr != nil {
			t.Fatal(aerr)
		}
		defer func() { _ = a.Close() }()
		a.mu.Lock()
		st := a.st
		a.mu.Unlock()
		if st != nil {
			inspect(what, st)
			opened = append(opened, st)
		}
		if len(opened) == 0 {
			t.Fatalf("%s: the check never opened the stores", what)
		}
		return cerr
	}
	inspect = func(what string, st *state) {
		t.Helper()
		if st.linkedByRemote == "" {
			t.Fatalf("%s: the repo is not linked by its remote here; the test no longer covers a linked client repo", what)
		}
		if !st.refreshPending {
			t.Errorf("%s: the commit check in a linked client repo filled the caches of the stores it opened; want a row-only open (no cache refresh)", what)
		}
		for _, name := range append(st.eng.Stores(), store.SourceRepo) {
			if cur, err := st.caches.Cursor(ctx, name); err == nil && cur != "" {
				t.Errorf("%s: store %s's cache was filled (cursor %q); want it left for a command that queries it", what, name, cur)
			}
		}
	}

	if err := check("a clean message", "Fix the checkout page"); err != nil {
		t.Fatalf("a clean message: %v", err)
	}
	err = check("a refused message", "Note: the harbor warehouse vendor is paid one week late on purpose every quarter")
	if !errs.Has(err, errs.LeakBlocked) {
		t.Fatalf("a message carrying a store note's passage passed (%v), want E_LEAK_BLOCKED: the row-only open must read every row", err)
	}
}
