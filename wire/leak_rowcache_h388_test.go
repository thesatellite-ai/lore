package wire

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/direction"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	opscheck "github.com/thesatellite-ai/lore/ops/check"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestConfigStampNamesNoBinary is devco:D-1126 (hunt H-388): the stamp
// every kept hook answer is checked against named lore's binary (its
// version, size and modification time), so the first commit after every
// upgrade built the whole leak index and read the secret rules again (7.7
// s on a laptop) though no store and no setup had changed.
func TestConfigStampNamesNoBinary(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a := &App{opts: Options{Home: t.TempDir(), RepoDir: t.TempDir(), Version: "9.8.7-h388"}}
	text := a.configStampText()
	for _, part := range []string{exe, fileStamp(exe), a.opts.Version} {
		if strings.Contains(text, part) {
			t.Errorf("the config stamp names lore's binary (%q): every upgrade builds every kept answer again\n%s", part, text)
		}
	}
	b := &App{opts: Options{Home: a.opts.Home, RepoDir: a.opts.RepoDir, Version: "9.8.8-h388"}}
	if a.configStamp() != b.configStamp() {
		t.Error("two lore versions stamp the same setup differently")
	}
}

// leakKeptSources are the files whose code decides what a kept leak index
// (leakRowsFormat) or kept secret rules file (hookSecretsFormat) holds.
var leakKeptSources = []string{
	"leakdocs.go", "leak_textallow.go", "leak_fullread.go", "leak_rowcache.go", "leak_layerrefs.go", "hooksecrets_kept.go",
	"../logic/leakcheck/leakcheck.go", "../logic/leakcheck/textallow.go",
}

// leakKeptPin is the digest of leakKeptSources' code (comments left out)
// and of CoreTables. Renew it together with a bump of leakRowsFormat or
// hookSecretsFormat, or for an edit that keeps nothing differently
// (devco:D-1131: leakCloneDirs, preload and hookSecretInputs open the
// stores row-only under a hook, the same rows read; devco:D-1139:
// LeakCheckDocsExplain asks git through one read cache per check, the same
// answers; devco:D-1142: a full build reads the clones at once, in chunks
// decoded while git reads the next, the same rows and stats; devco:D-1154:
// a purge record, a starter file or another folder's _meta.json updates a
// kept index instead of building it, the same rows; devco:D-1173: the
// check's one open attaches the leak index's extra folders before the
// secret rules are read, and the kept rules leave them out
// (hookSecretStores), the same rules as their own open read;
// devco:D-1180: a commit that cannot leave the machine asks no index, and
// findings are dropped or described after the index answered, the same
// rows kept; public issue #102: the stores are checked, and their clones
// snapshotted, side by side before the rules are read, the same rules and
// an earlier snapshot, which can only have the rules read again).
const leakKeptPin = "41d98952b20f4805b83b8362e00b0c2894e70008e97fc79cf1d11b30ed0e66ae"

// TestLeakKeptAnswersArePinned is devco:D-1126 (hunt H-388): a kept leak
// index and kept secret rules outlive an upgrade (the config stamp no
// longer names the binary), so a change to what they hold must bump their
// format, or a new lore would check commits against an index an older one
// built. An edit to the sources fails here until the format is bumped (or
// the edit keeps nothing differently) and the pin renewed.
func TestLeakKeptAnswersArePinned(t *testing.T) {
	h := sha256.New()
	fset := token.NewFileSet()
	for _, name := range leakKeptSources {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		// the token stream, comments left out: the same under every Go
		// version, where gofmt's layout is not
		var sc scanner.Scanner
		sc.Init(fset.AddFile(name, -1, len(src)), src, nil, 0)
		h.Write([]byte(name + "\x00"))
		for {
			_, tok, lit := sc.Scan()
			if tok == token.EOF {
				break
			}
			h.Write([]byte(tok.String() + " " + lit + "\n"))
		}
		if sc.ErrorCount > 0 {
			t.Fatalf("%s does not scan", name)
		}
	}
	for _, tb := range CoreTables() {
		h.Write([]byte("table " + tb.String() + "\n"))
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != leakKeptPin {
		t.Fatalf("the code of the kept leak answers changed (leakRowsFormat = %d, hookSecretsFormat = %d). If a kept leak index or secret rules file can hold something else now (another row, text, token, field or table), bump that format so every kept file is built again; either way set leakKeptPin to %q", leakRowsFormat, hookSecretsFormat, got)
	}
}

// tableRecorder is a leakReader that records the tables a full build
// lists: one internal store holding one note.
type tableRecorder struct{ listed map[row.Table]bool }

func (r *tableRecorder) StoreIdentities(context.Context) ([]StoreIdentity, error) {
	return []StoreIdentity{{Name: "acme"}}, nil
}

func (r *tableRecorder) StoreClass(context.Context, store.Source) (direction.Class, error) {
	return direction.Internal, nil
}

func (r *tableRecorder) List(_ context.Context, _ store.Source, t row.Table) ([]row.Row, error) {
	r.listed[t] = true
	text := func(field, s string) []row.Row {
		v, err := value.TextOf(s)
		if err != nil {
			panic(err)
		}
		return []row.Row{{Fields: map[string]value.Value{field: v}}}
	}
	switch t {
	case schema.TableMemories:
		return text("body", "a note"), nil
	case schema.TableActors:
		return text(leakActorStableKey, "human:ada@acme.example"), nil
	}
	return nil, nil
}

// TestLeakTableUsesMatchFullBuild is devco:D-1126 (hunt H-388): a kept
// leak index treats a changed row file by its table (leakTableUses), so
// the table list must be the one a full build reads: a table it lists
// that leakTableUses calls unread would leave a change out of the index,
// and one it calls read that no full build lists builds for nothing.
func TestLeakTableUsesMatchFullBuild(t *testing.T) {
	ctx := context.Background()
	rec := &tableRecorder{listed: map[row.Table]bool{}}
	rows, _, err := leakRowsRead(ctx, rec, true, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leakTextAllowsRaw(ctx, rec, rows); err != nil {
		t.Fatal(err)
	}
	leakActorNames(ctx, rec, "acme")
	for tb := range rec.listed {
		if leakTableUses[tb.String()] == leakTableUnread {
			t.Errorf("a full build lists table %s, but a kept index treats its changes as unread: a change there never reaches the index", tb)
		}
	}
	for name, use := range leakTableUses {
		if use != leakTableUnread && use != leakTableSetup && !rec.listed[row.Table(name)] {
			t.Errorf("a kept index reads changes of table %s (use %d), but no full build lists it", name, use)
		}
	}
}

// TestKeptLeakIndexFollowsTeammateRows is devco:D-1126 (hunt H-388): a
// sync that brought a teammate's commits built the whole leak index again
// when one of them held a row of a table the index never reads (a session,
// a run) or the roster (1.6-5.5 s on a laptop). Now such a change keeps
// the index without opening a store, and a new roster address is still
// refused in a client repo's commit message.
func TestKeptLeakIndexFollowsTeammateRows(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	mira, check := keptCheckWorld(t)
	clean := func(what string) {
		t.Helper()
		opens, err := check("Fix the checkout page")
		if err != nil {
			t.Fatalf("%s: a clean message: %v", what, err)
		}
		if opens != 0 {
			t.Errorf("%s: the commit check opened the stores %d time(s), want none: the kept index follows the change", what, opens)
		}
	}
	if _, err := check("Fix the checkout page"); err != nil { // builds what is kept
		t.Fatalf("first check: %v", err)
	}
	clean("unchanged stores")

	// a teammate's session row arrives in the clone
	note := keptFile(t, mira, "/org/memories/", "harbor warehouse")
	b, err := os.ReadFile(note)
	if err != nil {
		t.Fatal(err)
	}
	oldID := strings.TrimSuffix(filepath.Base(note), ".json")
	sesID := "ses_" + strings.TrimPrefix(oldID, "mem_")
	sess := filepath.Join(filepath.Dir(filepath.Dir(note)), "sessions")
	if err := os.MkdirAll(sess, 0o700); err != nil {
		t.Fatal(err)
	}
	ses := strings.ReplaceAll(strings.Replace(string(b), `"memories"`, `"sessions"`, 1), oldID, sesID)
	if err := os.WriteFile(filepath.Join(sess, sesID+".json"), []byte(ses), 0o600); err != nil {
		t.Fatal(err)
	}
	clean("after a session row")

	// a teammate on the roster (a new actor and address)
	contact := keptFile(t, mira, "/org/actors/", "mira@agency.example")
	cb, err := os.ReadFile(contact)
	if err != nil {
		t.Fatal(err)
	}
	cid := strings.TrimSuffix(filepath.Base(contact), ".json")
	newID := cid[:len(cid)-4] + "beef"
	if newID == cid {
		newID = cid[:len(cid)-4] + "cafe"
	}
	added := strings.ReplaceAll(strings.ReplaceAll(string(cb), cid, newID), "mira@agency.example", "zed.ops@agency.example")
	if err := os.WriteFile(filepath.Join(filepath.Dir(contact), newID+".json"), []byte(added), 0o600); err != nil {
		t.Fatal(err)
	}
	clean("after a roster address")
	opens, err := check("Ask zed.ops@agency.example to review the release")
	if !errs.Has(err, errs.LeakBlocked) {
		t.Fatalf("a message naming the roster's new address passed (%v), want E_LEAK_BLOCKED", err)
	}
	if opens != 0 {
		t.Errorf("the refused check opened the stores %d time(s), want none", opens)
	}
}

// keptFile is the first row file under the lore home whose path holds
// part and whose text holds text.
func keptFile(t *testing.T, home, part, text string) string {
	t.Helper()
	var file string
	_ = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && file == "" && strings.Contains(filepath.ToSlash(p), part) {
			if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(b), text) {
				file = p
			}
		}
		return nil
	})
	if file == "" {
		t.Fatalf("no row file under %s holding %q", part, text)
	}
	return file
}

// TestLayerMovesOnlyReadLayers is devco:D-1126 (hunt H-388): on a code
// branch that reads a branch layer, any move of any layer ref of the store
// clone (a teammate's layer fetched by a sync, `git pack-refs`) built the
// whole leak index again. Only a move of a layer the read went through is
// a change now, and it names the commits to read the changed files from.
func TestLayerMovesOnlyReadLayers(t *testing.T) {
	dir := t.TempDir()
	gitT := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@acme.example", "GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=ada@acme.example")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitT("init", "-q", "-b", "main")
	gitT("commit", "-q", "--allow-empty", "-m", "one")
	one := gitT("rev-parse", "HEAD")
	gitT("commit", "-q", "--allow-empty", "-m", "two")
	two := gitT("rev-parse", "HEAD")
	read := "refs/lore/layer/acme/client01/feature-x"
	other := "refs/lore/layer/acme/client01/feature-y"
	gitT("update-ref", read, one)
	gitT("update-ref", other, one)
	kept := keptLayers{layered: true, kept: true, refs: map[string]map[string]string{dir: {read: one, layerTrackingRef(read): ""}}}
	moved := map[string]bool{dir: true}

	gitT("update-ref", other, two)
	gitT("pack-refs", "--all")
	if moves, _, why := layerMoves(kept, moved); why != "" || len(moves) != 0 {
		t.Fatalf("another layer moved: got moves %v, rebuild %q; want neither", moves, why)
	}
	gitT("update-ref", read, two)
	moves, now, why := layerMoves(kept, moved)
	if why != "" || len(moves) != 1 || moves[0].was != one || moves[0].now != two {
		t.Fatalf("the read layer moved: got moves %v, rebuild %q; want one move %s..%s", moves, why, one, two)
	}
	if now[dir][read] != two {
		t.Errorf("the refs now: %v, want %s at %s", now[dir], read, two)
	}
	gitT("update-ref", "-d", read)
	if _, _, why := layerMoves(kept, moved); why != leakWhyLayerMade {
		t.Errorf("the read layer removed: rebuild %q, want %q", why, leakWhyLayerMade)
	}
	if _, _, why := layerMoves(keptLayers{layered: true}, moved); why != leakWhyLayerMoved {
		t.Errorf("an index kept without its layer refs: rebuild %q, want %q", why, leakWhyLayerMoved)
	}
	if moves, _, why := layerMoves(keptLayers{layered: false}, moved); why != "" || moves != nil {
		t.Errorf("no layered read: got moves %v, rebuild %q; want neither", moves, why)
	}
}

// keptCheckWorld is TestCommitCheckOpensNoStoreWhenKept's world: an org
// store with one note in its org folder and a client repo linked to it.
// check runs the commit-msg check as a hook process does and returns how
// many times its App opened the stores.
func keptCheckWorld(t *testing.T) (home string, check func(text string) (int64, error)) {
	t.Helper()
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
	app, err := New(StandaloneOptions(w.repo, mira, w.repo, "test"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, app, opsmemory.OpAdd, `{"body":"the harbor warehouse vendor is paid one week late on purpose every quarter","to":"agency/org"}`, true); err != nil {
		t.Fatalf("memory add --to agency/org: %v", err)
	}
	_ = app.Close()
	t.Chdir(w.repo)
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	return mira, func(text string) (int64, error) {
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
}
