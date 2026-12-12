package host

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
)

// dataIgnoreTask is the one task row file dataIgnoreRepo holds.
const dataIgnoreTask = ".lore/data/tasks/tsk_0001.json"

// dataIgnoreRepo is a git checkout with a lore project at its top that
// holds real row files (_meta.json and one task): only files that exist
// are ever reported (devco:D-1081).
func dataIgnoreRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	gitT(t, root, "init", "-q")
	writeIgnore(t, root, ".lore/data/_meta.json", "{}\n")
	writeIgnore(t, root, dataIgnoreTask, "{}\n")
	return root
}

func writeIgnore(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestEnsureDataNotIgnored: OWNERQ-9 / G-DECIDE-9 over the ignore rules a
// repo really has: which ones the re-include block fixes (and only then
// .gitignore changes), which stay ignored with their rule named, and that
// an edit that helped nothing is undone byte for byte.
func TestEnsureDataNotIgnored(t *testing.T) {
	cases := []struct {
		name      string
		files     map[string]string // repo-relative path -> content
		changed   bool
		stillHas  string // substring of one still-ignored line; "" = none
		gitignore string // "" = .gitignore must equal its original (or stay absent)
	}{
		{name: "nothing ignored", files: map[string]string{".gitignore": "node_modules/\n"}},
		{name: "*.json at the top", files: map[string]string{".gitignore": "*.json\n"}, changed: true, gitignore: "!.lore/data/**"},
		{name: "_* hides _meta.json", files: map[string]string{".gitignore": "_*\n"}, changed: true, gitignore: "!.lore/data/**"},
		{name: "snapshots/ folder rule", files: map[string]string{".gitignore": "snapshots/\n"}, changed: true, gitignore: "!.lore/data/**"},
		{name: "rule only in info/exclude: .gitignore created", files: map[string]string{".git/info/exclude": "*.json\n"}, changed: true, gitignore: "!.lore/data/**"},
		{name: "whole .lore/ excluded: edit undone", files: map[string]string{".gitignore": "# mine\n.lore/\n"}, stillHas: ".gitignore:2:.lore/"},
		{name: "whole .lore/ in exclude: no .gitignore made", files: map[string]string{".git/info/exclude": ".lore/\n"}, stillHas: "exclude:1:.lore/"},
		{name: "nested rule wins over the block: edit undone", files: map[string]string{".lore/data/tasks/.gitignore": "*.json\n"}, stillHas: dataIgnoreTask + " (ignored by .lore/data/tasks/.gitignore:1:*.json)"},
		{name: "negation already there", files: map[string]string{".gitignore": "*.json\n!.lore/data/**\n"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := dataIgnoreRepo(t)
			for p, body := range c.files {
				writeIgnore(t, root, p, body)
			}
			gi := filepath.Join(root, ".gitignore")
			before, berr := os.ReadFile(filepath.Clean(gi))
			changed, still, err := EnsureDataNotIgnored(context.Background(), root, nil)
			if err != nil {
				t.Fatal(err)
			}
			if changed != c.changed {
				t.Fatalf("changed = %v, want %v (still %v)", changed, c.changed, still)
			}
			joined := strings.Join(still, "\n")
			if (c.stillHas == "") != (len(still) == 0) || !strings.Contains(joined, c.stillHas) {
				t.Fatalf("still ignored:\n%s\nwant one containing %q", joined, c.stillHas)
			}
			after, aerr := os.ReadFile(filepath.Clean(gi))
			if c.gitignore == "" {
				if (berr == nil) != (aerr == nil) || string(before) != string(after) {
					t.Fatalf(".gitignore changed:\n%q\n->\n%q", before, after)
				}
				return
			}
			if !strings.Contains(string(after), c.gitignore) {
				t.Fatalf(".gitignore lacks %q:\n%s", c.gitignore, after)
			}
			// Run twice: the block is never added a second time.
			if again, _, _ := EnsureDataNotIgnored(context.Background(), root, nil); again {
				t.Fatal("a second run changed .gitignore again")
			}
		})
	}
}

// TestSyncRefusesIgnoredData: `lore sync` fails closed with
// E_SYNC_DATA_IGNORED (exit 23) while a row file stays ignored, also with
// LORE_SYNC_GIT=0 (checked, .gitignore not edited), and passes once fixed.
func TestSyncRefusesIgnoredData(t *testing.T) {
	ctx := context.Background()
	for _, off := range []bool{false, true} {
		root := dataIgnoreRepo(t)
		if off {
			t.Setenv(EnvSyncGit, envOff)
		}
		l := liveSync{h: &liveHost{cfg: LiveConfig{WorkDir: root}}}
		writeIgnore(t, root, ".lore/data/tasks/.gitignore", "*.json\n")
		err := l.refuseIgnoredData(ctx)
		if errs.CodeOf(err) != errs.SyncDataIgnored || errs.DefOf(errs.CodeOf(err)).Exit != 23 || !strings.Contains(err.Error(), "nothing was pushed") {
			t.Fatalf("off=%v: got %v", off, err)
		}
		if _, gerr := os.Stat(filepath.Join(root, ".gitignore")); off && gerr == nil {
			t.Fatal("LORE_SYNC_GIT=0 edited .gitignore")
		}
		if err := os.Remove(filepath.Join(root, ".lore/data/tasks/.gitignore")); err != nil {
			t.Fatal(err)
		}
		if err := l.refuseIgnoredData(ctx); err != nil {
			t.Fatalf("off=%v, fixed: %v", off, err)
		}
	}
	// Not a lore project: nothing to check.
	if err := (liveSync{h: &liveHost{cfg: LiveConfig{WorkDir: t.TempDir()}}}).refuseIgnoredData(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestSyncLinkedRepoIgnoredLoreDir (devco:D-1081, issue #271): in a repo
// linked to a store, whose .lore/ holds only stores.yaml and whose
// .gitignore excludes /.lore/ on purpose, `lore sync` refused with
// E_SYNC_DATA_IGNORED naming .lore/data files that did not exist, and
// pushed not even the store, while the commit hook's wiring called the
// same repo private and carried on. Now both ask one rule over real
// files: nothing is ignored there, the sync goes on, the re-include step
// leaves .gitignore alone. A repo whose rows do live in its ignored
// .lore/data is still refused, naming exactly its real files.
// Break-verified: with ignoredData/stillIgnoredData on the probes again
// the linked case fails (every probe path) and the own-rows case lists
// _purged.json and <table>/sample.json, which do not exist.
func TestSyncLinkedRepoIgnoredLoreDir(t *testing.T) {
	ctx := context.Background()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	linked := t.TempDir()
	gitT(t, linked, "init", "-q")
	writeIgnore(t, linked, ".lore/stores.yaml", "stores: []\n")
	writeIgnore(t, linked, ".gitignore", "/.lore/\n")
	l := liveSync{h: &liveHost{cfg: LiveConfig{WorkDir: linked}}}
	if err := l.refuseIgnoredData(ctx); err != nil {
		t.Fatalf("linked repo: sync refused: %v", err)
	}
	for _, fix := range []bool{false, true} { // the wiring's read and install look
		if still, err := stillIgnoredData(ctx, linked, fix, nil); err != nil || len(still) != 0 {
			t.Fatalf("linked repo, fix=%v: still ignored %v, %v; want none", fix, still, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(linked, ".gitignore")); string(b) != "/.lore/\n" {
		t.Fatalf("linked repo: .gitignore changed to %q", b)
	}

	own := dataIgnoreRepo(t)
	writeIgnore(t, own, ".gitignore", "/.lore/\n")
	err := (liveSync{h: &liveHost{cfg: LiveConfig{WorkDir: own}}}).refuseIgnoredData(ctx)
	if errs.CodeOf(err) != errs.SyncDataIgnored {
		t.Fatalf("own rows ignored: got %v, want E_SYNC_DATA_IGNORED", err)
	}
	want := "nothing was pushed:\n  .lore/data/_meta.json (ignored by .gitignore:1:/.lore/)\n  " + dataIgnoreTask + " (ignored by .gitignore:1:/.lore/)"
	if msg := err.Error(); !strings.Contains(msg, want) || strings.Contains(msg, "sample.json") || strings.Contains(msg, "_purged.json") || strings.Contains(msg, "more") {
		t.Fatalf("own rows ignored: refusal must name exactly the real files:\n%s", msg)
	}
	hook, herr := stillIgnoredData(ctx, own, false, nil)
	if herr != nil || len(hook) != 2 {
		t.Fatalf("own rows ignored: the wiring's look = %v, %v; want the same 2 real files as sync", hook, herr)
	}
}

// TestSyncLinkedRepoLeftoverData (devco:D-1083, issue #271 reopened): a
// repo that kept rows in .lore/data before it was linked to a store, then
// moved every row there, still holds lore's own files (_meta.json, 5
// actors, a project, a tag, 92 entity_tags links of moved rows). With
// /.lore/ ignored, `lore sync` refused E_SYNC_DATA_IGNORED naming them and
// pushed not even the store, while the commit hook called the repo
// private and carried on. Now sync, the wiring's read and install looks
// (the hook's) all ask the one rule: linked, so nothing is ignored, and
// .gitignore is left as it is. The same files in a repo that is not
// linked are real rows: still refused, naming them.
// Break-verified: with v0.1.90's rule (no link answer) the linked sync
// refuses naming .lore/data/_meta.json and "and 95 more".
func TestSyncLinkedRepoLeftoverData(t *testing.T) {
	ctx := context.Background()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	shape := func() string {
		root := t.TempDir()
		gitT(t, root, "init", "-q")
		writeIgnore(t, root, ".lore/data/_meta.json", "{}\n")
		writeIgnore(t, root, ".lore/data/projects/prj_0001.json", "{}\n")
		writeIgnore(t, root, ".lore/data/tags/tag_0001.json", "{}\n")
		for i := range 5 {
			writeIgnore(t, root, ".lore/data/actors/act_"+strconv.Itoa(1000+i)+".json", "{}\n")
		}
		for i := range 92 {
			writeIgnore(t, root, ".lore/data/entity_tags/etg_"+strconv.Itoa(1000+i)+".json", "{}\n")
		}
		writeIgnore(t, root, ".gitignore", "/.lore/\n")
		return root
	}
	linkedFn := func(context.Context) bool { return true }
	linked := shape()
	l := liveSync{h: &liveHost{cfg: LiveConfig{WorkDir: linked, RepoLinked: linkedFn}}}
	if err := l.refuseIgnoredData(ctx); err != nil {
		t.Fatalf("linked repo with leftovers: sync refused: %v", err)
	}
	for _, fix := range []bool{false, true} { // the hook's and a write's read look, the install step
		if still, err := stillIgnoredData(ctx, linked, fix, linkedFn); err != nil || len(still) != 0 {
			t.Fatalf("linked repo, fix=%v: still ignored %d files, %v; want none", fix, len(still), err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(linked, ".gitignore")); string(b) != "/.lore/\n" {
		t.Fatalf("linked repo: .gitignore changed to %q", b)
	}

	own := shape()
	err := (liveSync{h: &liveHost{cfg: LiveConfig{WorkDir: own, RepoLinked: func(context.Context) bool { return false }}}}).refuseIgnoredData(ctx)
	if errs.CodeOf(err) != errs.SyncDataIgnored {
		t.Fatalf("not linked: got %v, want E_SYNC_DATA_IGNORED", err)
	}
	if msg := err.Error(); !strings.Contains(msg, ".lore/data/_meta.json (ignored by .gitignore:1:/.lore/)") || !strings.Contains(msg, "and 95 more") {
		t.Fatalf("not linked: refusal must name the real files:\n%s", msg)
	}
	hook, herr := stillIgnoredData(ctx, own, false, nil)
	if herr != nil || len(hook) != 100 {
		t.Fatalf("not linked: the wiring's look = %d files, %v; want the same 100 as sync", len(hook), herr)
	}
}
