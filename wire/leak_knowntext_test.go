package wire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/leakcheck"
)

// TestKnownPassageIsNotNew (#267, devco:D-1078): a text finding whose whole
// passage is already in a file of a commit the remote has, in any path,
// is let through and named; a run that grows past that passage, a passage
// no such commit holds, a non-text finding, a passage held only in a file
// a text allow let it into (D-906: the allow covers that file only), and
// every finding of a check with no known commits still refuse. In the
// finding's own file (#268, devco:D-1080) only a changed line whose
// replaced text held the passage against every base passes; a new line
// repeating the file's text (D-720, D-728), a line that gains the
// passage and another line's old text refuse. Break-verified: with
// onItsOldLine answering false the changed-line case refuses. Break-verified: with the
// splitKnownPassages call in leakCheckDocsAllowed removed, the story
// TestStoryOLeakKnownPassage is refused at its first commit; with
// knownPassages answering nothing, this test fails.
func TestKnownPassageIsNotNew(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const msg = "the requested element is null which the schema does not allow"
	gitT(t, dir, "init", "-q")
	if err := os.MkdirAll(filepath.Join(dir, "graph"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "graph", "prelude.go"), []byte("package graph\n\n// "+strings.ToUpper(msg[:1])+msg[1:]+".\nfunc x() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "add", ".")
	gitT(t, dir, "-c", "user.name=Ann", "-c", "user.email=ann@example.test", "commit", "-q", "-m", "generated")

	words := func(s string) string { return strings.Join(leakcheck.Words(s), " ") }
	text := func(path, passage string) leakcheck.Finding {
		return leakcheck.Finding{Rule: leakcheck.RuleText, Path: path, RowID: "mem_x", Words: len(leakcheck.Words(passage)), Passage: words(passage)}
	}
	fs := []leakcheck.Finding{
		text("graph/media.go", msg),
		text("graph/longer.go", "failed with "+msg),
		text("graph/feed.go", "every widget export waits for the nightly price feed"),
		{Rule: leakcheck.RuleID, Path: "graph/media.go", RowID: "mem_x"},
	}
	ctx := WithKnownText(context.Background(), dir, func() []string { return []string{"HEAD"} })
	block, known := splitKnownPassages(ctx, fs, nil)
	if len(known) != 1 || known[0].Path != "graph/media.go" || !known[0].Warn {
		t.Fatalf("known = %+v, want the graph/media.go finding only, as a warning", known)
	}
	if d := known[0].Detail; !strings.Contains(d, "already in graph/prelude.go at ") || !strings.Contains(d, "shares nothing new") {
		t.Fatalf("detail %q does not name the file that holds the passage", d)
	}
	if len(block) != 3 {
		t.Fatalf("block = %+v, want the longer run, the unknown passage and the id finding", block)
	}
	if b, k := splitKnownPassages(context.Background(), fs, nil); len(b) != len(fs) || len(k) != 0 {
		t.Fatalf("with no known commits every finding must refuse: block %d known %d", len(b), len(k))
	}
	none := WithKnownText(context.Background(), dir, func() []string { return []string{"refs/heads/no-such-branch"} })
	if b, k := splitKnownPassages(none, fs, nil); len(b) != len(fs) || len(k) != 0 {
		t.Fatalf("with an unreadable commit every finding must refuse: block %d known %d", len(b), len(k))
	}
	same := text("graph/prelude.go", msg)
	same.Line = 3
	if b, k := splitKnownPassages(ctx, []leakcheck.Finding{same}, nil); len(b) != 1 || len(k) != 0 {
		t.Fatalf("a new line repeating the passage in the file that holds it must refuse (D-720, D-728): block %d known %d", len(b), len(k))
	}
	oldLine := "// " + msg + "."
	for _, c := range []struct {
		name string
		was  []string
		pass bool
	}{
		{"a changed line that held the passage before", []string{oldLine}, true},
		{"a line a hunk only adds", []string{""}, false},
		{"a line that gains the passage", []string{"// a different comment"}, false},
		{"held against one base only", []string{oldLine, "// a different comment"}, false},
	} {
		wctx := WithReplacedLines(ctx, map[string]map[int][]string{"graph/prelude.go": {3: c.was}})
		b, k := splitKnownPassages(wctx, []leakcheck.Finding{same}, nil)
		if got := len(k) == 1 && len(b) == 0; got != c.pass {
			t.Fatalf("%s: passed %v, want %v (block %+v known %+v)", c.name, got, c.pass, b, k)
		}
		if c.pass && !strings.Contains(k[0].Detail, "already in graph/prelude.go at ") {
			t.Fatalf("%s: detail %q does not name the file", c.name, k[0].Detail)
		}
	}
	other := same
	other.Line = 4
	if b, _ := splitKnownPassages(WithReplacedLines(ctx, map[string]map[int][]string{"graph/prelude.go": {3: {oldLine}}}), []leakcheck.Finding{other}, nil); len(b) != 1 {
		t.Fatalf("the old text of another line must not let a line through: block %d", len(b))
	}
	allowed := []leakcheck.TextAllow{{ID: "sal_x", RowID: "mem_y", Hash: leakcheck.PassageHashText(msg), Path: "graph/prelude.go"}}
	if b, k := splitKnownPassages(ctx, fs[:1], allowed); len(b) != 1 || len(k) != 0 {
		t.Fatalf("a passage an allow let into graph/prelude.go is no place the repo holds it on its own: block %d known %d", len(b), len(k))
	}
	elsewhere := []leakcheck.TextAllow{{ID: "sal_x", RowID: "mem_y", Hash: leakcheck.PassageHashText(msg), Path: "graph/other.go"}}
	if b, k := splitKnownPassages(ctx, fs[:1], elsewhere); len(b) != 0 || len(k) != 1 {
		t.Fatalf("an allow for another file must not hide the place: block %d known %d", len(b), len(k))
	}
}

// TestKnownRosterAddressIsNotNew (devco:D-1121, hunt H-383): a roster
// address (or an id) a file of a commit the remote has already holds is
// let through, in any file including its own (a release cherry-pick of a
// commit that edits a config line beside the address), named as already
// on the remote; an address no such commit holds, one the remote holds
// only in a file an allow let it into (D-906), one in lore's own
// _meta.json (its fix is migrate run, D-705), and every address of a check
// with no known commits still refuse. Break-verified: with the literal
// case removed from splitKnownPassages the first check fails.
func TestKnownRosterAddressIsNotNew(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const addr = "ada@acme.example"
	gitT(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "deploy.yaml"), []byte("owner: Ada@Acme.example  # v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "add", ".")
	gitT(t, dir, "-c", "user.name=Ann", "-c", "user.email=ann@example.test", "commit", "-q", "-m", "config")

	const act = "act_00000000000000000000000000000001"
	email := func(path, lit string) leakcheck.Finding {
		return leakcheck.Finding{Rule: leakcheck.RuleID, Path: path, Line: 1, RowID: act, Hash: leakcheck.EmailHash(lit), Literal: lit,
			Detail: leakcheck.DetailRosterEmail + "store acme/org"}
	}
	ctx := WithKnownText(context.Background(), dir, func() []string { return []string{"HEAD"} })
	fs := []leakcheck.Finding{email("deploy.yaml", addr), email("notify.yaml", addr), email("notify.yaml", "bob@acme.example"), email(".lore/data/_meta.json", addr)}
	block, known := splitKnownPassages(ctx, fs, nil)
	if len(known) != 2 || known[0].Path != "deploy.yaml" || known[1].Path != "notify.yaml" || !known[0].Warn {
		t.Fatalf("known = %+v, want the address in deploy.yaml and notify.yaml, as warnings", known)
	}
	if d := known[0].Detail; !strings.HasPrefix(d, leakcheck.DetailRosterEmail) || !strings.Contains(d, "already in deploy.yaml at ") || !strings.Contains(d, "shares nothing new") || strings.Contains(d, addr) {
		t.Fatalf("detail %q does not name the file that holds the address (or names the address)", d)
	}
	if len(block) != 2 || block[0].Literal != "bob@acme.example" || block[1].Path != ".lore/data/_meta.json" {
		t.Fatalf("block = %+v, want the new address and lore's own _meta.json", block)
	}
	if b, k := splitKnownPassages(context.Background(), fs, nil); len(b) != len(fs) || len(k) != 0 {
		t.Fatalf("with no known commits every finding must refuse: block %d known %d", len(b), len(k))
	}
	allowed := []leakcheck.TextAllow{{ID: "sal_x", RowID: act, Hash: leakcheck.EmailHash(addr), Path: "deploy.yaml"}}
	if b, k := splitKnownPassages(ctx, fs[1:2], allowed); len(b) != 1 || len(k) != 0 {
		t.Fatalf("an address the remote holds only where an allow let it in passed in another file: block %d known %d", len(b), len(k))
	}
	id := leakcheck.Finding{Rule: leakcheck.RuleID, Path: "notes.md", Line: 1, RowID: act, Literal: act}
	if b, _ := splitKnownPassages(ctx, []leakcheck.Finding{id}, nil); len(b) != 1 {
		t.Fatalf("an id the remote does not hold passed: %+v", b)
	}
}
