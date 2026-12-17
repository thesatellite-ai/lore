package wire

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/logic/branchlayer"
)

// TestCloneLinksMayNameFindsALinkWhereverTheCloneHoldsIt (devco:D-1115,
// hunt H-379): the post-rewrite hook skips link.remap, and the open of
// every store it costs, only when no commit link names a rewritten
// commit. The gate must find a link wherever the open would read one: a
// committed row, a hand-written file not committed yet, a short sha, and
// a row on this repo's branch layer; and only those.
func TestCloneLinksMayNameFindsALinkWhereverTheCloneHoldsIt(t *testing.T) {
	const (
		committed = "aaaaaaa111111111111111111111111111111111"
		untracked = "bbbbbbb222222222222222222222222222222222"
		layered   = "ccccccc333333333333333333333333333333333"
		otherRepo = "ddddddd444444444444444444444444444444444"
		shortOne  = "eeeeeee555555555555555555555555555555555"
		nowhere   = "fffffff666666666666666666666666666666666"
	)
	link := func(sha string) string { return `{"_v":2,"sha":"` + sha + `","entity_table":"tasks"}` }
	dir := t.TempDir()
	env := []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	gitIn(t, dir, env, "init", "-q", "-b", "main")
	writeFile := func(rel, s string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("shop/commit_links/cml_1.json", link(committed))
	writeFile("shop/commit_links/cml_2.json", link(shortOne[:7]))
	writeFile("shop/memories/mem_1.json", `{"body":"`+nowhere+`"}`) // not a link: never counts
	gitIn(t, dir, env, "add", "-A")
	gitIn(t, dir, env, "commit", "-q", "-m", "rows")
	writeFile("shop/commit_links/cml_3.json", link(untracked)) // a hand edit, not committed
	key := branchlayer.RepoKey("github.com/globex/shop")
	writeLiveRef(t, dir, branchlayer.RefPrefix+"main/shop/"+key+"/feat%2Fa", map[string]string{"shop/commit_links/cml_4.json": link(layered)})
	writeLiveRef(t, dir, branchlayer.RefPrefix+"main/shop/0123456789ab/feat%2Fb", map[string]string{"shop/commit_links/cml_5.json": link(otherRepo)})

	keys := []string{key}
	for _, tc := range []struct {
		name string
		sha  string
		want bool
	}{
		{"a committed link", committed, true},
		{"a link file not committed yet", untracked, true},
		{"a link on this repo's branch layer", layered, true},
		{"a link that keeps a short sha", shortOne, true},
		{"a link on another repo's layer", otherRepo, false},
		{"a sha only a note's text holds", nowhere, false},
	} {
		probes, ok := linkGateProbes([]string{tc.sha})
		if !ok {
			t.Fatalf("%s: %s is not a sha to the gate", tc.name, tc.sha)
		}
		if got := cloneLinksMayName(background(), dir, probes, keys); got != tc.want {
			t.Errorf("%s: may name = %v, want %v", tc.name, got, tc.want)
		}
	}
	// a repo whose origin cannot be resolved reads every layer
	if probes, _ := linkGateProbes([]string{otherRepo}); !cloneLinksMayName(background(), dir, probes, []string{""}) {
		t.Errorf("with the repo key unknown, a link on any layer must count")
	}
	// a clone git cannot read is not sure
	if probes, _ := linkGateProbes([]string{nowhere}); !cloneLinksMayName(background(), filepath.Join(dir, "missing"), probes, keys) {
		t.Errorf("a clone git cannot read answered no")
	}
}

// TestRepoLinksNameReadsTheRepoRows: the repo's own commit links (its
// .lore/data, any folder) are read from disk; a probe found elsewhere in
// .lore/data is no link.
func TestRepoLinksNameReadsTheRepoRows(t *testing.T) {
	top := t.TempDir()
	write := func(rel, s string) {
		t.Helper()
		p := filepath.Join(top, ".lore", "data", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("commit_links/cml_1.json", `{"sha":"ABCDEF0123456789abcdef0123456789abcdef01"}`)
	write("tasks/tsk_1.json", `{"title":"7777777 in a title"}`)
	if !repoLinksName(top, []string{"abcdef0"}) {
		t.Errorf("a repo link (upper-case sha) was not found")
	}
	if repoLinksName(top, []string{"7777777"}) {
		t.Errorf("a task's text counted as a commit link")
	}
	if repoLinksName(t.TempDir(), []string{"abcdef0"}) {
		t.Errorf("a repo with no .lore/data holds a link")
	}
}

// TestLinkGateProbes: a sha shorter than a link's shortest, or one that
// is not hex, leaves the gate unsure (link.remap decides).
func TestLinkGateProbes(t *testing.T) {
	if p, ok := linkGateProbes([]string{"ABCDEF0123", " 0123456789 "}); !ok || len(p) != 2 || p[0] != "abcdef0" || p[1] != "0123456" {
		t.Errorf("probes = %v, %v", p, ok)
	}
	for _, bad := range []string{"abc", "HEAD~1xyz", "g123456789"} {
		if _, ok := linkGateProbes([]string{bad}); ok {
			t.Errorf("%q made a probe", bad)
		}
	}
}
