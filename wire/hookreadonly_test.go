package wire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/value"
	opscheck "github.com/thesatellite-ai/lore/ops/check"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	opssettings "github.com/thesatellite-ai/lore/ops/settings"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// hookWorld is an org whose store holds two project folders: the client
// repo w.repo (acme/app, linked to project acme) and a second client repo
// web (acme/web, linked to project billing), with a note and a secret
// rule in billing's folder. From w.repo, billing is a folder the leak
// index reads that the repo does not attach (leakScope.Extra).
func hookWorld(t *testing.T) (w *orgWorld, home, web string) {
	t.Helper()
	w = newOrgWorld(t)
	ctx := context.Background()
	home = w.home(t, "mira")
	h := orgHostAt(t, w.repo, home)
	if _, err := h.Create(ctx, opsorgcmd.CreateIn{Org: "agency", Store: "agency", OrgFolder: "org", Own: []string{"github.com/agency/*"},
		Key: "human:mira@agency.example", Name: "Mira", Handle: "mira"}, true); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := h.Link(ctx, opsorgcmd.LinkIn{Org: "agency", Project: "acme"}, true); err != nil {
		t.Fatalf("link acme: %v", err)
	}
	web = filepath.Join(w.root, "web")
	orgGit(t, w.root, "init", "-q", "--bare", "-b", "main", filepath.Join(w.hosts, "acme/web.git"))
	orgGit(t, w.root, "clone", "-q", "https://github.com/acme/web", web)
	orgGit(t, web, "commit", "-q", "--allow-empty", "-m", "init")
	orgGit(t, web, "push", "-q", "origin", "main")
	if _, err := orgHostAt(t, web, home).Link(ctx, opsorgcmd.LinkIn{Org: "agency", Project: "billing"}, true); err != nil {
		t.Fatalf("link billing: %v", err)
	}
	app, err := New(StandaloneOptions(web, home, web, "test"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()
	if _, err := run(t, app, opsmemory.OpAdd, `{"body":"the billing desk closes the ledger on the second friday of each month","to":"agency/billing"}`, true); err != nil {
		t.Fatalf("memory add --to agency/billing: %v", err)
	}
	if _, err := run(t, app, opssettings.OpSecretRuleAdd, `{"id":"billing-token","regex":"BILLTOK-[0-9]{12}","to":"agency/billing"}`, true); err != nil {
		t.Fatalf("secrets rule add --to agency/billing: %v", err)
	}
	return w, home, web
}

// TestClientCommitCheckOpensTheStoresOnce is devco:D-1173 (bug hunt
// H-434): the first commit check after the leak index is emptied opened
// the stores twice in a client repo: once for the secret rules, then again
// with the org's extra folders for the leak index (withExtra set the first
// open aside). It opens them once now, with the extra folders attached
// from the start, and answers as before: a message quoting a note of an
// extra folder is refused, and that folder's own secret rule (a rule of
// another project, never this repo's) still does not refuse this repo's
// commit, while it does in the repo linked to that folder.
func TestClientCommitCheckOpensTheStoresOnce(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	w, home, web := hookWorld(t)
	ctx := context.Background()
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	// check is a cold commit-msg check in repo, as a hook process runs it
	// (a new App), with how often that App opened the stores
	check := func(repo, text string) (int64, error) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(home, cacheDir, leakRowsCacheDir)); err != nil { // nothing kept: the rules and the index read afresh
			t.Fatal(err)
		}
		if err := os.WriteFile(msg, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(repo)
		l, ok := StandaloneOptions(repo, home, repo, "test").Local.Leaks.(*standaloneLeaks)
		if !ok {
			t.Fatal("no standalone leak checker")
		}
		_, err := l.CheckLeaks(ctx, opscheck.LeaksIn{CommitMsg: msg})
		a, aerr := l.appOf()
		if aerr != nil {
			t.Fatal(aerr)
		}
		defer func() { _ = a.Close() }()
		if extra := a.leakDocsExtra(ctx, l.res); repo == w.repo && len(extra) == 0 {
			t.Fatal("the client repo's leak index reads no extra folder: the world does not hold the case")
		}
		return a.stateOpens.Load(), err
	}
	token := "BILLTOK-" + strings.Repeat("4", 12)

	opens, err := check(w.repo, "FYI the billing desk closes the ledger on the second friday of each month")
	if !errs.Has(err, errs.LeakBlocked) || !strings.Contains(err.Error(), "matches internal note") {
		t.Fatalf("a message quoting a note of an extra folder: %v, want E_LEAK_BLOCKED naming the note", err)
	}
	if opens != 1 {
		t.Errorf("the cold commit check opened the stores %d times, want 1: the secret rules and the leak index read one open", opens)
	}
	opens, err = check(w.repo, "Deploy the checkout page with "+token)
	if err != nil {
		t.Errorf("the extra folder's secret rule refused this repo's commit: %v (its rules are another project's)", err)
	}
	if opens != 1 {
		t.Errorf("a passing cold commit check opened the stores %d times, want 1", opens)
	}
	if _, err = check(web, "Deploy the ledger export with "+token); !errs.Has(err, errs.LeakBlocked) || !strings.Contains(err.Error(), "billing-token") {
		t.Errorf("in the repo linked to billing its secret rule passed the commit: %v, want the billing-token refusal", err)
	}
}

// TestHookReadOnlyOpenRefusesWrites (devco:D-1173): a git hook's row-only
// open skips the write gates (the writing actor's contact match, the left,
// contractor and bot gates), so it must refuse every write; a full open of
// the same App afterwards is a new open with every gate, and writes.
func TestHookReadOnlyOpenRefusesWrites(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	w, home, _ := hookWorld(t)
	ctx := context.Background()
	t.Chdir(w.repo)
	app, err := New(StandaloneOptions(w.repo, home, w.repo, "test"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()
	hook := gitbackend.WithHookRead(ctx)
	st, err := app.hookRowsState(hook)
	if err != nil {
		t.Fatal(err)
	}
	if !st.readOnly {
		t.Fatal("a git hook's row-only open is not read-only")
	}
	if _, err := st.eng.Create(hook, store.SourceRepo, schema.TableMemories, map[string]value.Value{}); !errs.Has(err, errs.StoreReadOnly) {
		t.Errorf("a write through the hook's open: %v, want E_STORE_READ_ONLY", err)
	}
	if _, err := st.eng.Create(hook, "agency", schema.TableMemories, map[string]value.Value{}); !errs.Has(err, errs.StoreReadOnly) {
		t.Errorf("a write to an org folder through the hook's open: %v, want E_STORE_READ_ONLY", err)
	}
	if _, err := run(t, app, opsmemory.OpAdd, `{"body":"the loading dock opens at six"}`, true); err != nil {
		t.Fatalf("a write on the same App after the hook's open: %v, want it written through a full open", err)
	}
	if app.st == nil || app.st.readOnly {
		t.Error("the App's open after a write is still the hook's read-only one")
	}
}
