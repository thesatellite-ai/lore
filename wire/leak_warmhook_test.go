package wire

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/scanner/gitleaks"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/errs"
	opscheck "github.com/thesatellite-ai/lore/ops/check"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestCommitCheckOpensNoStoreWhenKept is devco:D-1106 (hunt H-370): the
// commit hooks of a client repo (`lore check leaks --commit-msg`, and the
// pre-commit check) kept their leak index since H-369, but telling whether
// it still held, and building the secret scanner, opened every attached
// store each time: seconds per hook on a team store with a long history
// and many branch layers. A check whose stores did not change, and one
// after a new note or a hand edit in the store clone, now opens no store
// and still refuses a message that quotes an internal note.
func TestCommitCheckOpensNoStoreWhenKept(t *testing.T) {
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
	note := func(body string) {
		t.Helper()
		app, err := New(StandaloneOptions(w.repo, mira, w.repo, "test"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = app.Close() }()
		if _, err := run(t, app, opsmemory.OpAdd, `{"body":"`+body+`","to":"agency/org"}`, true); err != nil {
			t.Fatalf("memory add --to agency/org: %v", err)
		}
	}
	note("the harbor warehouse vendor is paid one week late on purpose every quarter")
	t.Chdir(w.repo)
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	// check runs the commit-msg check as a hook process does: a new App
	// from the process's options; it returns how many times that App
	// opened the stores
	check := func(text string) (int64, error) {
		t.Helper()
		if err := os.WriteFile(msg, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		l, ok := StandaloneOptions(w.repo, mira, w.repo, "test").Local.Leaks.(*standaloneLeaks)
		if !ok {
			t.Fatal("no standalone leak checker")
		}
		_, err := l.CheckLeaks(ctx, opscheck.LeaksIn{CommitMsg: msg})
		a, aerr := l.appOf()
		if aerr != nil {
			t.Fatal(aerr)
		}
		defer func() { _ = a.Close() }()
		return a.stateOpens.Load(), err
	}
	refused := func(what, text string) {
		t.Helper()
		if _, err := check(text); !errs.Has(err, errs.LeakBlocked) {
			t.Fatalf("%s: a message quoting it passed (%v), want E_LEAK_BLOCKED", what, err)
		}
	}
	clean := func(what string) {
		t.Helper()
		opens, err := check("Fix the checkout page")
		if err != nil {
			t.Fatalf("%s: a clean message: %v", what, err)
		}
		if opens != 0 {
			t.Errorf("%s: the commit check opened the stores %d time(s), want none: what it read is kept", what, opens)
		}
	}

	if _, err := check("Fix the checkout page"); err != nil { // builds what is kept
		t.Fatalf("first check: %v", err)
	}
	clean("unchanged stores")
	refused("the org's note", "FYI the harbor warehouse vendor is paid one week late on purpose every quarter")

	note("the lighthouse cluster backup keys sit in the second drawer of the night desk")
	clean("after a new note")
	refused("a note written after the index was kept", "the lighthouse cluster backup keys sit in the second drawer of the night desk")

	// a row file edited by hand in the store clone, not committed
	clone := mira // the lore home: its stores/ holds the clone
	var file string
	_ = filepath.WalkDir(clone, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(filepath.ToSlash(p), "/org/memories/") && file == "" {
			if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(b), "harbor warehouse") {
				file = p
			}
		}
		return nil
	})
	if file == "" {
		t.Fatal("no row file of the first note in the store clone")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	edited := "the spare badge for the loading dock hangs behind the second fridge"
	if err := os.WriteFile(file, []byte(strings.Replace(string(b), "the harbor warehouse vendor is paid one week late on purpose every quarter", edited, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	clean("after a hand edit")
	refused("a hand edit in the store clone", "FYI "+edited)
	refused("the note's text before the hand edit", "FYI the harbor warehouse vendor is paid one week late on purpose every quarter")
}

// TestKeptHookFilesRoundTrip (devco:D-1106): both kept files come back
// exactly as written with every field set. A field the encoder cannot
// write fails the write silently (it is best effort), which would leave
// every commit hook opening the stores again.
func TestKeptHookFilesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	snap := storeSnap{Config: "c", Clones: []cloneSnap{{Dir: "/x", Head: "h", Dirty: []string{"org/memories/a.json"}, Stamp: "s", Refs: "r"}}}
	rows := leakRowsFile{Format: leakRowsFormat, Scope: "scope", Snap: snap, Layered: true, Built: 1,
		Stores:    []leakStoreRec{{Name: "acme", Dir: "/x", Folder: "org", Label: "store acme", WithMeta: true, Keys: map[string]leakKeyRec{"key_1": {Type: "text", Internal: true}}}},
		Rows:      []leakcheck.IndexRow{{ID: "mem_1", Table: "memories", Label: "store acme", Source: "acme", Texts: []string{"a note"}, Tokens: []leakcheck.Token{{Value: "v", Key: "k"}}}},
		Allows:    []leakcheck.TextAllow{{ID: "sal_1", RowID: "mem_1", Hash: 7, Path: "README.md", Reason: "public", By: "Ada"}},
		RepoKeys:  []leakRepoKey{{ID: "key_2", Name: "region", Scope: "repo"}},
		LayerRefs: map[string]map[string]string{"/x": {"refs/lore/layer/acme/feature": "abc"}}, LayerRefsKept: true}
	p := filepath.Join(dir, "rows.gob")
	writeLeakRowsFile(p, rows)
	got, ok := readLeakRowsFile(p, "scope")
	if !ok || !reflect.DeepEqual(got, rows) {
		t.Fatalf("leak rows file: read %v\n%+v\nwant\n%+v", ok, got, rows)
	}
	sec := hookSecretsKept{Format: hookSecretsFormat, Scope: "scope", Snap: snap, Layered: true, RepoTop: "/repo",
		Rules:  []keptRule{{Store: "acme", Level: "folder", Row: gitleaks.RuleRow{RuleID: "r", Regex: "x+", Keywords: []string{"x"}, Entropy: 3, State: "on"}}},
		Linked: []keptAllow{{RowID: "", Field: "file:a.txt", RuleID: "r", MatchHash: 9}}, LinkedHome: "acme/shop",
		LayerRefs: map[string]map[string]string{"/x": {"refs/lore/layer/acme/feature": "abc"}}, LayerRefsKept: true}
	q := filepath.Join(dir, "secrets.gob")
	writeHookSecrets(q, sec)
	back, ok := readHookSecrets(q, "scope")
	if !ok || !reflect.DeepEqual(back, sec) {
		t.Fatalf("secrets file: read %v\n%+v\nwant\n%+v", ok, back, sec)
	}
}
