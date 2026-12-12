//go:build stories && !windows

package stories

// LT_linked_teammate_clone_test.go — a teammate's clone of a linked
// repo that keeps /.lore/ out of git reads the linked folder
// (devco:D-1086, hunt H-349, the #271 shape seen from the second clone).
//
// Alice runs `lore init`, then `lore org link --own --default`: the link
// names the repo by the project id init wrote to .lore/data/_meta.json.
// .gitignore excludes /.lore/, so bob's clone of the code repo has no such
// file. lore 0.1.91 then found no link for bob ("no project id here yet"),
// searched only his personal store and refused `lore context` and every
// write with E_NOT_A_STORE. The link is now found by the remote every
// clone shares, and bob reads (and inits) as alice does. Named
// TestStoryL… so it runs in the gate's stories-an part, which has room.

import (
	"path/filepath"
	"regexp"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// r349Decision matches a decision id in an output.
var r349Decision = regexp.MustCompile(`dec_[0-9a-f]+`)

// r349Project matches the project line of `lore whoami`.
var r349Project = regexp.MustCompile(`(?m)^project\s+(prj_[0-9a-f]+)`)

func TestStoryLinkedTeammateCloneIgnoredLore(t *testing.T) {
	s := New(t, "R349")
	alice := s.Person("Alice Doe", "alice@acme.example")
	bob := s.Person("Bob Roe", "bob@acme.example")
	store := s.Remote("github.com/acme-co/notes")
	appRemote := s.Seed(s.Remote("github.com/acme-co/demo-app"), func(dir string) { PlainRepo(t, dir) })
	scratchRemote := s.Seed(s.Remote("github.com/acme-co/scratch"), func(dir string) { PlainRepo(t, dir) })

	var dec, alicePID string
	s.Step("R349/alice-links-and-ignores", func() {
		// the store is made from another repo, so the code repo attaches only its link
		scratch := alice.Clone(scratchRemote, "scratch")
		alice.LoreIn(scratch, "store", "init", "--name", r271Org, "--url", store.SSHURL(), "--yes").OK(t)
		alice.LoreIn(scratch, "org", "create", "--org", r271Org, "--store", store.SSHURL(), "--own", r271Own,
			"--key", "human:alice@acme.example", "--name", "Alice", "--yes").OK(t)
		app := alice.Clone(appRemote, "demo-app")
		app.WriteFile(".gitignore", "/.lore/\n")
		app.CommitAll("keep lore files out of the repo")
		app.Git("push", "-q", "origin", "main")
		alice.LoreIn(app, "init").OK(t)
		alice.LoreIn(app, "org", "link", "--org", r271Org, "--project", "demo-app", "--own", "--default", "--yes").OK(t)
		add := alice.LoreIn(app, "decision", "add", "--title", "Payments use the ledger service", "--body", "All payment writes go through the ledger service.").OK(t)
		add.Says(t, r271Folder)
		dec = r349Decision.FindString(add.Out())
		alice.LoreIn(scratch, "member", "add", "--email", "bob@acme.example", "--name", "Bob", "--yes").OK(t)
		alice.LoreIn(app, "sync", "run").OK(t)
		m := r349Project.FindStringSubmatch(alice.LoreIn(app, "whoami").OK(t).Out())
		if dec == "" || m == nil {
			t.Fatalf("alice's setup printed no decision id (%q) or project id", dec)
		}
		alicePID = m[1]
		if len(store.FilesMatching("main", dec)) == 0 {
			t.Fatalf("alice's decision %s is not on the store remote", dec)
		}
	})

	var bc *teamharness.Clone
	s.Step("R349/bob-joins-and-clones", func() {
		bc = bob.Clone(appRemote, "demo-app")
		if _, ok := bc.ReadFile(".lore/data/_meta.json"); ok {
			t.Fatal("the world is wrong: bob's clone has a _meta.json, so /.lore/ is not ignored")
		}
		for _, st := range [][2]string{
			{"kind", `{"kind":"member","name":"acme"}`},
			{"identity", `{"email":"bob@acme.example","name":"Bob"}`},
			{"github", `{}`},
			{"personal_store", `{"personal_store":"local"}`},
			{"join", `{"invite":"` + store.SSHURL() + `"}`},
			{"folders", `{"default":true,"folders":["` + filepath.Dir(bc.Dir) + `/**"]}`},
		} {
			bob.Lore(filepath.Dir(bc.Dir), "setup", "apply", "--setup", r271Org, "--step", st[0], "--answers", st[1]).OK(t)
		}
	})

	s.Step("R349/bob-reads-the-linked-folder", func() {
		who := bob.LoreIn(bc, "whoami").OK(t)
		who.Never(t, "no project id here yet")
		if m := r349Project.FindStringSubmatch(who.Out()); m == nil || m[1] != alicePID {
			t.Fatalf("H-349: bob's clone takes no project id from the link (want alice's %s):\n%s", alicePID, who.Out())
		}
		bob.LoreIn(bc, "search", "--query", "ledger").OK(t).Says(t, dec)
		bob.LoreIn(bc, "ask", "--query", "how do payments work").OK(t).Says(t, dec)
		bob.LoreIn(bc, "decision", "list").OK(t).Says(t, dec)
		bob.LoreIn(bc, "show", "--id", dec).OK(t).Says(t, r271Folder)
		bob.LoreIn(bc, "context", "--for-prompt", "change how payments are written").OK(t).Never(t, "E_NOT_A_STORE")
		bc.WriteFile("app.txt", "x\n")
		bc.CommitAll("add app") // the commit hook in bob's clone
		bob.LoreIn(bc, "sync", "run").OK(t)
	})

	s.Step("R349/bob-init-keeps-the-link", func() {
		// bob sets up his clone later: init takes the id the link names,
		// so the link keeps naming his clone too
		bob.LoreIn(bc, "init").OK(t)
		who := bob.LoreIn(bc, "whoami").OK(t)
		if m := r349Project.FindStringSubmatch(who.Out()); m == nil || m[1] != alicePID {
			t.Fatalf("H-349: lore init in bob's clone took another project id (want alice's %s):\n%s", alicePID, who.Out())
		}
		bob.LoreIn(bc, "search", "--query", "ledger").OK(t).Says(t, dec)
	})
}
