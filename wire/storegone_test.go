package wire

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	"github.com/thesatellite-ai/lore/store"
)

// TestGoneFolderStoreLeftOut (H-366, devco:D-1101): a repo whose committed
// stores.yaml attaches a folder store that was removed since (another
// repo's folder, migrated or deleted) still opens. Reads go on without the
// store; a write that names it, or that names no target (it could belong
// to it), is refused E_NOT_A_STORE with the steps (drop it, or point it
// elsewhere); a write to the repo store lands; doctor reports a warning
// finding. An emptied folder is left out the same way. Before the fix the
// first read failed: "attach: store northwind could not be opened".
func TestGoneFolderStoreLeftOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		empty bool
		why   string
	}{
		{name: "removed", why: "no longer exists"},
		{name: "emptied", empty: true, why: "is empty now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, storeDir, _, _ := folderStoreRepo(t)
			a := newTestApp(t, repo)
			withProject(t, a)
			if _, err := run(t, a, opsmemory.OpAdd, `{"body":"repo note","to":"repo"}`, false); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(storeDir); err != nil {
				t.Fatal(err)
			}
			if tc.empty {
				if err := os.Mkdir(storeDir, 0o750); err != nil {
					t.Fatal(err)
				}
			}
			var notices []string
			b := newTestAppWith(t, repo, func(o *Options) {
				o.Notice = func(n string) { notices = append(notices, n) }
				o.RepoIsClient = func(context.Context) (bool, error) { return false, nil }
			})
			out, err := run(t, b, opsmemory.OpList, `{}`, false)
			if err != nil {
				t.Fatalf("a read with the store folder gone: %v", err)
			}
			if !strings.Contains(out, "repo note") {
				t.Errorf("the repo's own rows are still read: %s", out)
			}
			if !strings.Contains(strings.Join(notices, "\n"), "store northwind is attached by this repo's .lore/stores.yaml at "+storeDir) {
				t.Errorf("the open names the left-out store in a notice: %q", notices)
			}
			steps := "lore store remove --name northwind"
			for _, in := range []string{`{"body":"x"}`, `{"body":"x","to":"northwind"}`} {
				_, err := run(t, b, opsmemory.OpAdd, in, false)
				var le *errs.Error
				if !errs.Has(err, errs.NotAStore) || !errors.As(err, &le) || !strings.Contains(le.Message, tc.why) || !strings.Contains(le.Hint, steps) {
					t.Errorf("write %s: %v, want E_NOT_A_STORE %q with the step %q", in, err, tc.why, steps)
				}
			}
			if _, err := run(t, b, opsmemory.OpAdd, `{"body":"second repo note","to":"repo"}`, false); err != nil {
				t.Errorf("a write to an internal repo's store: %v", err)
			}
			// a client repo's write is checked against the internal rows,
			// and the gone store's cannot be read: fail closed
			c := newTestAppWith(t, repo, func(o *Options) { o.RepoIsClient = func(context.Context) (bool, error) { return true, nil } })
			if _, err := run(t, c, opsmemory.OpAdd, `{"body":"client note","to":"repo"}`, false); !errs.Has(err, errs.NotAStore) || !strings.Contains(err.Error(), "cannot check this write for internal content") {
				t.Errorf("a client repo's write: %v, want refused", err)
			}
			fs, err := b.DoctorStoreAccess(background())
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, f := range fs {
				if f.Level == DoctorWarning && strings.Contains(f.Message, "store northwind") && strings.Contains(f.Message, tc.why) && strings.Contains(f.Fix, steps) {
					found = true
				}
			}
			if !found {
				t.Errorf("doctor finding for the gone store: %+v", fs)
			}
		})
	}
}

// TestGoneFolderStores covers the split itself: only a file:// folder
// that is certainly gone (missing, a dangling link) or empty is left out,
// a relative path is read from the repo top, and every other entry (a git
// url, a folder that holds something, a relative path whose folder is
// there, a host-qualified file url) reaches the open, which reports it.
func TestGoneFolderStores(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	top := filepath.Join(root, "app")
	mk := func(p string, file bool) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o750); err != nil {
			t.Fatal(err)
		}
		if file {
			writeT(t, filepath.Join(p, "lore-store.yaml"), "x\n")
		}
		return p
	}
	mk(top, false)
	full := mk(filepath.Join(root, "full"), true)
	empty := mk(filepath.Join(root, "empty"), false)
	mk(filepath.Join(root, "acme", ".lore", "x"), false)
	dangling := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(root, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	u := func(p string) string { return "file://" + filepath.ToSlash(p) }
	in := []attach.Store{
		{Name: "missing", URL: u(filepath.Join(root, "acme", ".lore", "stores"))},
		{Name: "dangling", URL: u(dangling)},
		{Name: "empty", URL: u(empty)},
		{Name: "rel_missing", URL: "file://../acme/.lore/stores"},
		{Name: "full", URL: u(full)},
		{Name: "rel_full", URL: "file://../full"},
		{Name: "git", URL: "git@github.com:acme/notes.git"},
		{Name: "host", URL: "file://server/share"},
	}
	keep, gone := goneFolderStores(top, in)
	var kept []string
	for _, s := range keep {
		kept = append(kept, string(s.Name))
	}
	if strings.Join(kept, ",") != "full,rel_full,git,host" {
		t.Errorf("kept %v", kept)
	}
	want := map[store.Source]goneStore{
		"missing":     {Name: "missing", Path: filepath.Join(root, "acme", ".lore", "stores")},
		"dangling":    {Name: "dangling", Path: dangling},
		"empty":       {Name: "empty", Path: empty, Empty: true},
		"rel_missing": {Name: "rel_missing", Path: filepath.Join(root, "acme", ".lore", "stores")},
	}
	if len(gone) != len(want) {
		t.Fatalf("gone %+v", gone)
	}
	for _, g := range gone {
		if want[g.Name] != g {
			t.Errorf("gone %+v, want %+v", g, want[g.Name])
		}
	}
	// the other repo still has its .lore: its `lore store list` is named
	if s := gone[0].steps(); !strings.Contains(s, "lore store list in "+filepath.Join(root, "acme")) {
		t.Errorf("steps %q", s)
	}
	if s := (goneStore{Name: "x", Path: filepath.Join(root, "gone", ".lore", "stores")}).steps(); strings.Contains(s, "store list in") {
		t.Errorf("a repo that is gone too is not named: %q", s)
	}
}
