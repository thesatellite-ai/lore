package wire

// storetrust_url_test.go — devco:D-1104 (bug hunt H-368): a store a
// repo's committed stores.yaml names on a host outside the org is never
// cloned before `lore store trust`, whichever command opens it and under
// whatever name it asks; and the empty .git a failed clone left is no
// "attached on this machine before".

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/repourl"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// trustHome is a lore home whose config names one org (acme) with its
// store on forge.example.test/acme.
func trustHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	cfg := "orgs:\n  - name: acme\n    identity:\n      key: human:alice@acme.example\n      name: Alice Doe\n    stores:\n      - url: git@forge.example.test:acme/team.git\n        org_folder: org\n    own:\n      - forge.example.test/acme/*\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

// outsideStore is a store url on the org's host under another owner.
const outsideStore = "git@forge.example.test:pat/kb.git"

// outsideCloneDir is where lore would clone outsideStore in home.
func outsideCloneDir(t *testing.T, home string) string {
	t.Helper()
	norm, err := repourl.NormalizeStore(outsideStore)
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := gitbackend.CloneDirFor(home, gitbackend.Remote{Norm: norm}, "")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestCommittedStoreKnownNeedsAFetchedClone: the .git a failed clone left
// (git init, no history) does not make an outside store trusted; a clone
// that fetched does.
func TestCommittedStoreKnownNeedsAFetchedClone(t *testing.T) {
	t.Parallel()
	home := trustHome(t)
	cfg, _, err := orgcfg.LoadConfig(home)
	if err != nil || cfg == nil {
		t.Fatalf("config: %v", err)
	}
	if committedStoreKnown(home, cfg, trustedStores{}, outsideStore) {
		t.Fatal("an outside store with no clone is known")
	}
	dir := outsideCloneDir(t, home)
	if err := os.MkdirAll(filepath.Join(dir, ".git", "refs", "remotes", "origin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committedStoreKnown(home, cfg, trustedStores{}, outsideStore) {
		t.Fatal("the empty .git a failed clone left made the outside store trusted")
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "refs", "remotes", "origin", "main"), []byte("0123456789012345678901234567890123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !committedStoreKnown(home, cfg, trustedStores{}, outsideStore) {
		t.Fatal("a clone that fetched is attached on this machine before")
	}
}

// TestOpenStoreRefusesAnUntrustedCommittedStore: a store the committed
// stores.yaml names outside the org is refused by every open by url
// (openStore, storeDir) with the trust step, whatever name the caller
// gives (none: lore fix's migrate step), and nothing is cloned.
func TestOpenStoreRefusesAnUntrustedCommittedStore(t *testing.T) {
	t.Parallel()
	home := trustHome(t)
	repo := gitRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, ".lore"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".lore", "stores.yaml"), []byte("stores:\n  - name: kb\n    url: "+outsideStore+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{RepoDir: repo, Home: home, FlagActor: testEmail, Wall: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	ctx := background()
	canon, err := canonical(attach.Store{URL: outsideStore})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kb", "", "other-name"} {
		if _, err := a.storeDir(ctx, attach.Store{Name: store.Source(name), URL: outsideStore}); !errs.Has(err, errs.NeedsConfirm) {
			t.Errorf("storeDir with name %q: err = %v, want E_NEEDS_CONFIRM", name, err)
		}
	}
	if _, err := a.openStore(ctx, canon, outsideStore); !errs.Has(err, errs.NeedsConfirm) {
		t.Fatalf("openStore: err = %v, want E_NEEDS_CONFIRM", err)
	}
	if _, err := os.Stat(filepath.Dir(outsideCloneDir(t, home))); !os.IsNotExist(err) {
		t.Fatalf("an untrusted store was cloned (stat: %v)", err)
	}
}
