//go:build journeys && !windows

package journeys

// batch_storefolder_test.go — devco:D-1182 (bug hunt H-443, issue #90):
// lore batch apply with two or more lines to a store folder, run in the
// store's own clone, failed on line 2 with E_INTERNAL "read the policies of
// me/demo: git: closed" and wrote nothing, on lore 0.1.111. Each line opened
// the store it names and closed the one the lines before it still held.
//
//	the issue's file (5 kinds) in the clone ─▶ 1 commit, before and after the folder's first row
//	the same rows as five single commands   ─▶ same tables, same counts
//	50 lines over 2 folders of one clone    ─▶ 1 commit per folder, no git process per line
//	edits by id, docs import, a code repo's file reaching new folders, a team store

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// jBatchID finds the batch id an apply printed.
var jBatchID = regexp.MustCompile(`\bbat_[0-9a-f]{20,}\b`)

// jBatchLine is one line of a batch file.
func jBatchLine(op, input string) string {
	return `{"op":"` + op + `","input":{` + input + "}}\n"
}

// jBatchKinds is the issue's file: five kinds of row into folder to.
func jBatchKinds(to string) string {
	at := `"to":"` + to + `",`
	return jBatchLine("rule add", at+`"severity":"must","body":"Always run the widget tests before a release."`) +
		jBatchLine("rule add", at+`"severity":"should","body":"Prefer small pull requests for acme changes."`) +
		jBatchLine("hotfix add", at+`"title":"Clear the cache","body":"The demo-app cache must be cleared after a schema change."`) +
		jBatchLine("decision add", at+`"title":"JSON lines imports","body":"Use JSON lines for imports because they stream."`) +
		jBatchLine("memory add", at+`"body":"The staging host for demo-app is example.com."`)
}

// jBatchFacts is n memory adds that take turns over the folders tos.
func jBatchFacts(n int, word string, tos ...string) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(jBatchLine("memory add", fmt.Sprintf(`"to":"%s","body":"%s fact %d: shelf %d holds the %s widgets"`, tos[i%len(tos)], word, i, i*7, word)))
	}
	return b.String()
}

// jFolderRows counts the row files of folder in a store clone, by table.
func jFolderRows(t *testing.T, clone, folder string) map[string]int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(clone, folder, "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, f := range files {
		out[filepath.Base(filepath.Dir(f))]++
	}
	return out
}

func TestJourneyBatchApplyToStoreFolderD1182(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	lap := w.Persona("Alice Doe", "alice@acme.example").Laptop()
	me := w.Remote("github.com/alice-gh/me")
	clone := filepath.Join(lap.Home, ".lore", "stores", "alice-gh", "me")
	gitDir := filepath.Join(clone, ".git")
	file := filepath.Join(lap.Home, "rows.jsonl")
	// batches counts the clone's commits of batches (a folder's first write
	// may also commit this machine's profile row, as a single add's does)
	batches := func() int {
		out, err := exec.Command("git", "--git-dir", gitDir, "log", "--format=%s").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(out), "lore: batch apply:")
	}
	// apply runs body as one batch in dir and returns the commits it made
	apply := func(dir, body string, says ...string) int {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		before := batches()
		lap.Lore(dir, "batch", "apply", "--file", file, "--yes").OK(t).Says(t, says...)
		return batches() - before
	}

	w.Step("day1/a-personal-store-with-folders", func() {
		lap.Lore(lap.Home, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
		for _, f := range []string{"warm", "single", "demo", "one", "two", "three"} {
			lap.Lore(lap.Home, "store", "folder", "add", "--store", "me", "--folder", f).OK(t)
		}
		lap.Lore(clone, "memory", "add", "--to", "me/warm", "--body", "a first note").OK(t)
	})

	w.Step("day1/the-issue-before-and-after-the-first-row", func() {
		for i, when := range []string{"before", "after"} {
			if n := apply(clone, jBatchKinds("me/demo"), "applied 5 line(s) in 1 store write(s) (stores: me/demo)"); n != 1 {
				t.Errorf("%s the folder's first row: 5 lines made %d commits, want 1", when, n)
			}
			if got := jFolderRows(t, clone, "demo"); got["rules"] != 2*(i+1) || got["memories"] != i+1 {
				t.Errorf("%s the folder's first row: rows %v, want %d rules and %d memories", when, got, 2*(i+1), i+1)
			}
		}
	})

	w.Step("day1/the-same-rows-as-single-commands", func() {
		for _, args := range [][]string{
			{"rule", "add", "--severity", "must", "--body", "Always run the widget tests before a release."},
			{"rule", "add", "--severity", "should", "--body", "Prefer small pull requests for acme changes."},
			{"hotfix", "add", "--title", "Clear the cache", "--body", "The demo-app cache must be cleared after a schema change."},
			{"decision", "add", "--title", "JSON lines imports", "--body", "Use JSON lines for imports because they stream."},
			{"memory", "add", "--body", "The staging host for demo-app is example.com."},
		} {
			lap.Lore(clone, append(args, "--to", "me/single")...).OK(t)
		}
		apply(clone, jBatchKinds("me/three"), "applied 5 line(s) in 1 store write(s)")
		single, batch := jFolderRows(t, clone, "single"), jFolderRows(t, clone, "three")
		delete(single, "machines") // written with a write from some places only, batch or not
		delete(batch, "machines")
		if fmt.Sprint(single) != fmt.Sprint(batch) {
			t.Errorf("the batch wrote %v, the single commands %v", batch, single)
		}
	})

	w.Step("day2/fifty-lines-over-two-new-folders", func() {
		if n := apply(clone, jBatchFacts(50, "blue", "me/one", "me/two"), "applied 50 line(s) in 2 store write(s) (stores: me/one, me/two)"); n != 2 {
			t.Errorf("50 lines over 2 folders made %d commits, want one per folder", n)
		}
		for _, f := range []string{"one", "two"} {
			got := jFolderRows(t, clone, f)
			// every folder holds the writer's row and its project, as a single add leaves it
			if want := jFolderRows(t, clone, "single"); got["memories"] != 25 || got["actors"] != want["actors"] || got["projects"] != want["projects"] {
				t.Errorf("folder %s holds %v, want 25 memories and the actors and project of %v", f, got, want)
			}
		}
	})

	w.Step("day2/edits-by-id-in-two-folders", func() {
		var b strings.Builder
		for _, f := range []string{"one", "two"} {
			files, _ := filepath.Glob(filepath.Join(clone, f, "memories", "*.json"))
			for _, p := range files[:2] {
				b.WriteString(jBatchLine("memory edit", `"id":"`+strings.TrimSuffix(filepath.Base(p), ".json")+`","body":"moved to the red shelf"`))
			}
		}
		if n := apply(clone, b.String(), "applied 4 line(s) in 2 store write(s)"); n != 2 {
			t.Errorf("4 edits in 2 folders made %d commits, want 2", n)
		}
	})

	w.Step("day2/undo-of-a-file-over-two-new-folders", func() {
		for _, f := range []string{"four", "five"} {
			lap.Lore(lap.Home, "store", "folder", "add", "--store", "me", "--folder", f).OK(t)
		}
		if err := os.WriteFile(file, []byte(jBatchFacts(4, "grey", "me/four", "me/five")), 0o600); err != nil {
			t.Fatal(err)
		}
		out := lap.Lore(clone, "batch", "apply", "--file", file, "--yes").OK(t).Out()
		lap.Lore(clone, "batch", "undo", "--id", jBatchID.FindString(out), "--yes").OK(t).Says(t, "moved 4 rows").Never(t, "already deleted")
		for _, f := range []string{"me/four", "me/five"} {
			lap.Lore(clone, "memory", "list", "--store", f).OK(t).Never(t, "grey fact")
		}
	})

	w.Step("day2/docs-import-of-two-notes", func() {
		doc := filepath.Join(lap.Home, "TECHNICAL.md")
		if err := os.WriteFile(doc, []byte("# Notes\n\n## Cache\n\nThe widget cache lives in memory and expires every hour.\n\n## Queue\n\nThe gadget queue retries five times before it gives up.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		lap.Lore(clone, "docs", "import", "--from", doc, "--to", "me/warm", "--yes").OK(t).Says(t, "drafted 2")
	})

	w.Step("day3/a-code-repo-file-reaches-folders-not-attached", func() {
		code := lap.Clone(w.Remote("github.com/alice-gh/demo-app"), "demo-app")
		code.Lore("init").OK(t)
		body := jBatchFacts(1, "repo", "repo") + jBatchFacts(4, "green", "me/one", "me/warm") + jBatchFacts(1, "last", "repo")
		if n := apply(code.Dir, body, "applied 6 line(s) in 3 store write(s) (stores: repo, me/one, me/warm)"); n != 2 {
			t.Errorf("a file over the repo and 2 folders made %d store commits, want 2", n)
		}
		code.Lore("memory", "list").OK(t).Says(t, "repo fact 0", "last fact 0")
	})

	w.Step("day3/everything-reaches-the-remote", func() {
		lap.Lore(clone, "sync").OK(t)
		if n := len(me.FilesMatching("main", "two/memories/")); n != 25 {
			t.Errorf("the remote holds %d memories of me/two, want 25", n)
		}
	})
}

// TestJourneyBatchApplyToTeamStoreD1182: the same in the clone of an
// org's store: one file over two of the org's folders writes both.
func TestJourneyBatchApplyToTeamStoreD1182(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	lap := w.Persona("Alice Doe", "alice@acme.example").Laptop()
	team := w.Remote("github.com/acme-co/lore-team")
	clone := filepath.Join(lap.Home, ".lore", "stores", "acme-co", "lore-team")

	w.Step("day1/an-org-with-two-folders", func() {
		app := lap.Clone(w.Remote("github.com/acme-co/demo-app"), "demo-app")
		app.Lore("init").OK(t)
		app.Lore("store", "init", "--name", "acme", "--url", team.SSHURL(), "--yes").OK(t)
		app.Lore("org", "create", "--org", "acme", "--store", team.SSHURL(), "--own", "github.com/acme-co/*",
			"--key", "human:alice@acme.example", "--name", "Alice Doe", "--yes").OK(t)
		for _, f := range []string{"web", "shop"} {
			lap.Lore(clone, "store", "folder", "add", "--store", "acme", "--folder", f).OK(t)
		}
	})

	w.Step("day1/a-file-over-both-folders", func() {
		file := filepath.Join(lap.Home, "rows.jsonl")
		body := jBatchKinds("acme/web") + jBatchFacts(6, "amber", "acme/shop", "acme/web")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		lap.Lore(clone, "batch", "apply", "--file", file, "--yes").OK(t).Says(t, "applied 11 line(s)", "acme/web", "acme/shop")
		if web, shop := jFolderRows(t, clone, "web"), jFolderRows(t, clone, "shop"); web["memories"] != 4 || web["rules"] != 2 || shop["memories"] != 3 || web["projects"] != 1 || shop["projects"] != 1 {
			t.Errorf("web holds %v and shop %v, want 4 memories and 2 rules, 3 memories, and one project each", web, shop)
		}
		// each line made one more nameless project row in the store's root
		if root := jFolderRows(t, clone, "_store"); root["projects"] > 1 {
			t.Errorf("the store root holds %d project rows after one file, want at most 1", root["projects"])
		}
	})
}
