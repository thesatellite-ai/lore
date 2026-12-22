package wire

// leak_d1180_test.go — devco:D-1180 (bug hunt H-441), the pieces; the whole
// history is tests/stories TestStoryOPersonalLocalRepoLeak.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/errs"
)

// TestMovedOutRowIsNoMoveIn: the deleted row file a move out leaves has the
// id of the internal row, but nothing moves into the repo.
func TestMovedOutRowIsNoMoveIn(t *testing.T) {
	t.Parallel()
	const id = "rul_0190aaaa0000700080000000000000a1"
	p := ".lore/data/rules/" + id + ".json"
	rows := []leakcheck.IndexRow{{ID: id, Table: "rules", Label: "store me"}}
	fs := []leakcheck.Finding{{Rule: leakcheck.RuleID, Path: p, RowID: id}, {Rule: leakcheck.RuleText, Path: "a.md", RowID: id}}
	out, moved := withoutSelfMatches(leakWhereLiveWrite, fs, rows, func(q string) bool { return q == p })
	if moved || len(out) != 1 || out[0].Path != "a.md" {
		t.Fatalf("moved %v, left %+v; want no move and only a.md's finding", moved, out)
	}
	if _, moved = withoutSelfMatches(leakWhereLiveWrite, fs, rows, noRowGone); !moved {
		t.Fatal("a live row file with the internal row's id is a move into the repo")
	}
}

// TestLeakRefusalDetails: --json carries one object per finding with the
// hash and the whole allow command, --explain the hash and the words, and
// neither the words without --explain, nor in CI.
func TestLeakRefusalDetails(t *testing.T) {
	for _, k := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "BUILDKITE", "CIRCLECI", "JENKINS_URL", "TF_BUILD", "BITBUCKET_BUILD_NUMBER"} {
		t.Setenv(k, "")
	}
	const note, words = "mem_0190aaaa0000700080000000000000b2", "the spare key of the shed is with the neighbour"
	fs := []leakcheck.Finding{
		{Rule: leakcheck.RuleText, Where: "commit a.md", Path: "a.md", Line: 3, RowID: note, Label: "store me", Words: 10, Hash: 4242, Passage: words},
		{Rule: leakcheck.RuleRef, Where: "commit b.json", Path: "b.json", RowID: note, Label: "store me", Detail: "refers to a row of store me"},
	}
	refusal := func(where string, explain bool) (*errs.Error, string) {
		var e *errs.Error
		if err := leakBlockedIn(leakRepoPersonal, where, fs, explain); !errors.As(err, &e) {
			t.Fatalf("no typed error: %v", err)
		}
		b, err := json.Marshal(errs.EnvelopeOf(e))
		if err != nil {
			t.Fatal(err)
		}
		return e, string(b)
	}
	e, js := refusal(LeakWhereCommit, false)
	if e.Details == nil || len(e.Details.Leaks) != 2 {
		t.Fatalf("details: %+v", e.Details)
	}
	first, second := e.Details.Leaks[0], e.Details.Leaks[1]
	if first.File != "a.md" || first.Line != 3 || first.RowID != note || first.Store != "me" || first.Words != 10 || first.MatchHash == nil || *first.MatchHash != 4242 ||
		!strings.HasPrefix(first.Allow, "lore leaks allow --note "+note+" --file a.md --match-hash 4242") {
		t.Errorf("text finding: %+v", first)
	}
	if second.MatchHash != nil || second.Allow != "" {
		t.Errorf("a finding no allow clears offers one: %+v", second)
	}
	if strings.Contains(js, words) || strings.Contains(e.Message, "match hash") {
		t.Errorf("the plain refusal holds the words or the hash line:\n%s", js)
	}
	e, js = refusal(LeakWhereCommit, true)
	if !strings.Contains(e.Message, "match hash 4242") || !strings.Contains(e.Message, words) || !strings.Contains(js, `"phrase":"`+words+`"`) {
		t.Errorf("--explain misses the hash or the words:\n%s", js)
	}
	if e, _ = refusal(leakWhereMove, false); e.Details.Leaks[0].Allow != "" {
		t.Errorf("a refused move offers an allow: %+v", e.Details.Leaks[0])
	}
	t.Setenv("CI", "true")
	if _, js = refusal(LeakWhereCommit, true); strings.Contains(js, words) {
		t.Errorf("a CI log holds the matched words:\n%s", js)
	}
}

// TestWithoutCarried: in a file lore generated, a finding a live row of the
// same project holds is dropped (the row's own file is checked); the same
// words in any other file, a passage no row holds and another project's row
// are not. A push asks the rows it sends.
func TestWithoutCarried(t *testing.T) {
	top := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
		cmd.Dir = top
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(top, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const passage = "pump the tyres of both bikes on the first sunday"
	rowFile := ".lore/data/rules/rul_0190aaaa0000700080000000000000a1.json"
	row := `{"_table":"rules","id":"rul_0190aaaa0000700080000000000000a1","body":"Pump the tyres of both bikes on the first Sunday."}`
	git("init", "-q")
	write("web/"+rowFile, row)
	write("web/src/LORE.md", "<!-- generated by lore render; scope dir:src -->\n")
	git("add", "-A")
	a := &App{opts: Options{RepoDir: top}}
	find := func(p, words string) leakcheck.Finding {
		return leakcheck.Finding{Rule: leakcheck.RuleText, Path: p, Passage: words}
	}
	fs := []leakcheck.Finding{
		find("web/.lore/LORE.md", passage),
		find("web/src/LORE.md", passage),
		find("web/.lore/LORE.full.md", passage+" of may"),
		find("web/notes.md", passage),
		find("web/"+rowFile, passage),
		find(".lore/LORE.md", passage),
	}
	left := func(ctx context.Context, where string) string {
		var ps []string
		for _, f := range a.withoutCarried(ctx, where, map[string][]byte{}, fs) {
			ps = append(ps, f.Path)
		}
		return strings.Join(ps, " ")
	}
	if got, want := left(context.Background(), LeakWhereCommit), "web/.lore/LORE.full.md web/notes.md web/"+rowFile+" .lore/LORE.md"; got != want {
		t.Errorf("commit: left %s\nwant %s", got, want)
	}
	// a push reads no index: with no row sent, nothing is carried
	if got := left(context.Background(), LeakWherePush); !strings.HasPrefix(got, "web/.lore/LORE.md ") {
		t.Errorf("push with no rows: left %s", got)
	}
	sent := WithPushRows(context.Background(), map[string][][]byte{"web/" + rowFile: {[]byte(`{"_deleted":true,"id":"rul_0190aaaa0000700080000000000000a1"}`), []byte(row)}})
	if got := left(sent, LeakWherePush); strings.HasPrefix(got, "web/.lore/LORE.md") {
		t.Errorf("push with the row's older version: left %s", got)
	}
}

// TestLeakDirsBelow: a project deeper than the folder walk looks is found
// by the row folder git tracks.
func TestLeakDirsBelow(t *testing.T) {
	top := t.TempDir()
	deep := filepath.Join(top, "a", "b", "c", "d", "e", "f")
	meta := filepath.Join(deep, filepath.FromSlash(rowfs.RepoMetaPath))
	if err := os.MkdirAll(filepath.Dir(meta), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meta, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = top
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	a := &App{opts: Options{RepoDir: top, Home: t.TempDir()}}
	if got := a.leakDirsBelow(context.Background()); len(got) != 1 || !strings.HasSuffix(filepath.ToSlash(got[0]), "a/b/c/d/e/f") {
		t.Errorf("projects below: %v, want the deep one", got)
	}
}

// TestNoGitRemote: only a repo whose config names no remote address counts
// as one nothing can leave; a config git cannot read does not.
func TestNoGitRemote(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		want         bool
	}{
		{"no remote", "", true},
		{"a push default names no remote", "[remote]\n\tpushDefault = origin\n", true},
		{"a hosted remote", "[remote \"origin\"]\n\turl = git@github.com:alice/notes.git\n", false},
		{"a path remote", "[remote \"usb\"]\n\turl = /mnt/usb/notes.git\n", false},
		{"a push address only", "[remote \"out\"]\n\tpushurl = git@github.com:alice/notes.git\n", false},
		{"a config git cannot read", "[remote \"origin\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			top := t.TempDir()
			cmd := exec.Command("git", "init", "-q")
			cmd.Dir = top
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git init: %v\n%s", err, out)
			}
			f, err := os.OpenFile(filepath.Join(top, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteString(tc.config); err != nil {
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
			if got := noGitRemote(context.Background(), top); got != tc.want {
				t.Errorf("noGitRemote = %v, want %v", got, tc.want)
			}
		})
	}
}
