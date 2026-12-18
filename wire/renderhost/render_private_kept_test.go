package renderhost

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/folder"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/internal/testenv"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire"
)

// keptGit runs git in dir and fails the test on an error.
func keptGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Alice", "GIT_AUTHOR_EMAIL=alice@example.com",
		"GIT_COMMITTER_NAME=Alice", "GIT_COMMITTER_EMAIL=alice@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// keptCloneApp is an App over a fresh git repo whose internal store
// "inner" is a git remote lore clones (the shape the kept files need),
// holding a project and one memory.
func keptCloneApp(t *testing.T) (*wire.App, string, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	hosts := filepath.Join(base, "hosts")
	gc := filepath.Join(base, "gitconfig")
	cfg := testenv.GitConfigQuiet + "[user]\n\tname = Alice\n\temail = alice@example.com\n[init]\n\tdefaultBranch = main\n[url \"" +
		filepath.ToSlash(hosts) + "/\"]\n\tinsteadOf = git@github.com:\n"
	if err := os.WriteFile(gc, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", gc)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	remote := filepath.Join(hosts, "acme", "inner.git")
	if err := os.MkdirAll(remote, 0o700); err != nil {
		t.Fatal(err)
	}
	keptGit(t, remote, "init", "-q", "--bare", "-b", "main")
	seed := filepath.Join(base, "seed")
	keptGit(t, base, "clone", "-q", remote, seed)
	sid, err := ids.Parse[ids.Store](privTestInnerID)
	if err != nil {
		t.Fatal(err)
	}
	if err = folder.Init(seed, rowfs.Marker{Version: rowfs.MarkerVersion, ID: sid, Visibility: rowfs.VisibilityInternal}); err != nil {
		t.Fatal(err)
	}
	keptGit(t, seed, "add", "-A")
	keptGit(t, seed, "commit", "-q", "-m", "store")
	keptGit(t, seed, "push", "-q", "origin", "HEAD:main")

	repo := filepath.Join(base, "repo")
	keptGit(t, base, "init", "-q", repo)
	if err = os.MkdirAll(filepath.Join(repo, ".lore"), 0o750); err != nil {
		t.Fatal(err)
	}
	yaml := "stores:\n  - name: inner\n    url: git@github.com:acme/inner.git\n"
	if err = os.WriteFile(filepath.Join(repo, filepath.FromSlash(attach.FileName)), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	a := keptOpen(t, repo, home)
	if _, err = a.Create(ctx, store.SourceRepo, schema.TableProjects, map[string]value.Value{"name": text(t, "p-repo")}); err != nil {
		t.Fatal(err)
	}
	p, err := a.Create(ctx, "inner", schema.TableProjects, map[string]value.Value{"name": text(t, "p-inner")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Create(ctx, "inner", schema.TableMemories, map[string]value.Value{
		"project_id": text(t, p.Row.ID.String()), "kind": text(t, schema.MemoryKindCore),
		"body": text(t, "the harbor dock opens at six"), "source_kind": text(t, "manual")}); err != nil {
		t.Fatal(err)
	}
	return a, repo, home
}

// keptOpen is a new App over repo and home, as the next lore command
// opens them.
func keptOpen(t *testing.T, repo, home string) *wire.App {
	t.Helper()
	a, err := wire.New(wire.Options{RepoDir: repo, Home: home, FlagActor: "human:alice@example.com",
		RepoIsClient: func(context.Context) (bool, error) { return false, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// keptRender is one private render as the sync's re-render runs it (kept
// store files allowed) and what its plan did.
func keptRender(t *testing.T, h *Host, repo string) privateReuseRec {
	t.Helper()
	ctx := withPrivateReuse(context.Background())
	var w strings.Builder
	if err := h.renderPrivate(ctx, &w, repo, false, true); err != nil {
		t.Fatal(err)
	}
	return *privateReuseOf(ctx)
}

// keptFiles is every private file of the plan's folder by name.
func keptFilesOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range ents {
		b, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			t.Fatal(rerr)
		}
		out[e.Name()] = string(b)
	}
	return out
}

// TestSyncRerenderKeepsPrivateFilesD1148 is devco:D-1148 (bug hunt H-409):
// after every `lore sync` the private render listed every row of the
// internal stores' tables from the row files (1.2 s of a 1.8 s sync on the
// measured shape A) to write the same files again. The re-render after a
// sync now keeps the store files when nothing they are made from changed,
// and its files are byte for byte what a render from the rows writes; a
// new row, a row file edited by hand in the store clone, a private file
// changed or removed, and a store that is not a git clone each render
// from the rows again.
func TestSyncRerenderKeepsPrivateFilesD1148(t *testing.T) {
	ctx := context.Background()
	a, repo, home := keptCloneApp(t)
	h := New(Options{App: a, Home: home})

	first := keptRender(t, h, repo)
	if !first.planned || first.kept || first.why != privateWhyNoFile {
		t.Fatalf("first render: %+v, want built from the rows (%s)", first, privateWhyNoFile)
	}
	p, err := h.planPrivate(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	full := keptFilesOf(t, p.dir)
	if f := full[p.fileFor(t, privTestInnerID)]; !strings.Contains(f, "harbor dock opens at six") {
		t.Fatalf("store file after the first render:\n%s", f)
	}

	// nothing changed: the store files are kept, the files as they were
	again := keptRender(t, h, repo)
	if !again.kept {
		t.Fatalf("re-render with nothing changed: %+v, want the store files kept (no row read)", again)
	}
	if got := keptFilesOf(t, p.dir); !mapsEqualText(got, full) {
		t.Fatalf("kept render changed the files:\n got %v\nwant %v", got, full)
	}
	// and they are what a render from the rows writes now
	fresh, err := h.planPrivate(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fresh.files {
		if full[filepath.Base(f.path)] != f.body {
			t.Fatalf("%s kept differs from a render from the rows:\nkept:\n%s\nfrom the rows:\n%s", filepath.Base(f.path), full[filepath.Base(f.path)], f.body)
		}
	}

	// a new row: rendered from the rows, the row is in the file
	if _, err = a.Create(ctx, "inner", schema.TableRules, map[string]value.Value{
		"body": text(t, "always lock the loading bay"), "severity": text(t, "must"),
		"activation": text(t, "always"), "source_kind": text(t, "manual")}); err != nil {
		t.Fatal(err)
	}
	changed := keptRender(t, h, repo)
	if changed.kept || changed.why != privateWhyInputs {
		t.Fatalf("re-render after a new row: %+v, want built from the rows (%s)", changed, privateWhyInputs)
	}
	storeFile := filepath.Join(p.dir, p.fileFor(t, privTestInnerID))
	if b, _ := os.ReadFile(storeFile); !strings.Contains(string(b), "always lock the loading bay") {
		t.Fatalf("the new rule is not in the store file:\n%s", b)
	}
	if r := keptRender(t, h, repo); !r.kept {
		t.Fatalf("re-render after the render of the new row: %+v, want kept", r)
	}

	// a row file edited by hand in the store clone (not committed)
	edited := false
	clones := filepath.Join(home, "stores")
	_ = filepath.WalkDir(clones, func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil || !strings.Contains(string(b), "harbor dock opens at six") {
			return nil
		}
		edited = os.WriteFile(path, []byte(strings.ReplaceAll(string(b), "opens at six", "opens at seven")), 0o600) == nil
		return nil
	})
	if !edited {
		t.Fatalf("no row file with the memory under %s", clones)
	}
	a = keptOpen(t, repo, home) // the next command reads the clone again
	h = New(Options{App: a, Home: home})
	hand := keptRender(t, h, repo)
	if hand.kept {
		t.Fatalf("re-render after a hand edit in the store clone: %+v, want built from the rows", hand)
	}
	if b, _ := os.ReadFile(storeFile); !strings.Contains(string(b), "opens at seven") {
		t.Fatalf("the hand edit is not in the store file:\n%s", b)
	}

	// a private file changed or removed: rendered from the rows again
	if err = os.WriteFile(storeFile, []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := keptRender(t, h, repo); r.kept || r.why != privateWhyFiles {
		t.Fatalf("re-render after the store file was edited: %+v, want built from the rows (%s)", r, privateWhyFiles)
	}
	if err = os.Remove(storeFile); err != nil {
		t.Fatal(err)
	}
	if r := keptRender(t, h, repo); r.kept || r.why != privateWhyFiles {
		t.Fatalf("re-render after the store file was removed: %+v, want built from the rows (%s)", r, privateWhyFiles)
	}
	if b, _ := os.ReadFile(storeFile); !strings.Contains(string(b), "always lock the loading bay") {
		t.Fatalf("the store file was not written again:\n%s", b)
	}

	// a row of the repo itself (a reference a private row expands may name it)
	pid, err := a.Project(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Create(ctx, store.SourceRepo, schema.TableMemories, map[string]value.Value{
		"project_id": text(t, pid.String()), "kind": text(t, schema.MemoryKindCore), "body": text(t, "repo note"), "source_kind": text(t, "manual")}); err != nil {
		t.Fatal(err)
	}
	if r := keptRender(t, h, repo); r.kept {
		t.Fatalf("re-render after a repo row changed: %+v, want built from the rows", r)
	}
}

// TestSyncRerenderFolderStoreReadsRowsD1148: a store that is not a git
// clone cannot be told from git status, so its re-render reads the rows,
// as before (devco:D-1148).
func TestSyncRerenderFolderStoreReadsRowsD1148(t *testing.T) {
	a, repo := privApp(t)
	h := New(Options{App: a, Home: t.TempDir()})
	for range 2 {
		if r := keptRender(t, h, repo); r.kept || r.why != privateWhyUnknown {
			t.Fatalf("re-render over a folder store: %+v, want built from the rows (%s)", r, privateWhyUnknown)
		}
	}
}

// mapsEqualText reports whether a and b hold the same files and texts.
func mapsEqualText(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
