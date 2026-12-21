//go:build journeys && !windows

package journeys

// linkedroster_test.go — devco:D-1177 (bug hunt H-438). Kai's repo keeps
// notes of its own in .lore/data and is linked to the folder acme/app of
// Kai's org store. A rule Kai's codex session saved in the repo was
// committed where lore's git hooks are not installed, so the session's
// actor row stayed out of the commit. On a fresh clone, `lore fix` (its
// doctor step) and `lore doctor --fix` used to write that actor row into
// the repo's .lore/data: a new untracked file only this machine got. Now
// the row goes to the linked folder's roster (the org folder of the store
// clone, D-486), the repo's tree is unchanged and doctor is quiet after.

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var jActorIDRe = regexp.MustCompile(`\((act_[0-9a-f]+)\), an actor its roster does not hold`)

func TestJourneyLinkedRepoRosterFixWritesNoRepoRowD1177(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"fix", "doctor-fix"} {
		t.Run(cmd, func(t *testing.T) {
			t.Parallel()
			w := NewWorld(t)
			kai := w.Persona("Kai Berg", "kai@example.test").Laptop()
			repo := w.Remote("github.com/acme-co/app")
			notes := w.Remote("github.com/acme-co/lore-notes")
			kc := kai.Clone(repo, "app")
			w.Step("day1/kai-sets-up-and-links-the-repo", func() {
				kc.WriteFile("README.md", "# app\n")
				fpCommitPush(t, kc, "app")
				kai.LoreIn(kc, "init", "--name", "app", "--target", "generic").OK(t)
				kai.LoreIn(kc, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
				fpCommitPush(t, kc, "lore set up")
				tools := jPlainRepo(t, kai, w.Remote("github.com/acme-co/tools"), filepath.Join(kai.Home, "work", "tools"))
				kai.LoreIn(tools, "store", "init", "--name", "notes", "--url", notes.SSHURL()).OK(t)
				kai.LoreIn(tools, "org", "create", "--org", "acme", "--store", notes.SSHURL(), "--own", "github.com/acme-co/*",
					"--key", "human:kai@example.test", "--name", "Kai", "--yes").OK(t)
				kai.LoreIn(kc, "org", "link", "--org", "acme", "--project", "app", "--yes").OK(t)
			})
			w.Step("day1/codex-saves-a-rule-committed-without-lore-hooks", func() {
				jAgentsRun(kai, kc, &jCodex, "thread-1", "rule", "add", "--body", "keep handlers small", "--severity", "must", "--to", "repo", "--yes").OK(t)
				kc.Git("add", "--", ".lore/data/rules")
				kc.Git("-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "a rule")
				kc.Git("push", "-q", "origin", "HEAD")
			})
			w.Step("day2/"+cmd+"-on-a-fresh-clone-writes-no-repo-row", func() {
				fc := kai.Clone(repo, "app-fresh")
				jAgentsRun(kai, fc, &jCodex, "thread-1", "rule", "list").OK(t)
				m := jActorIDRe.FindStringSubmatch(jAgentsRun(kai, fc, &jCodex, "thread-1", "doctor").Out())
				if m == nil {
					t.Fatalf("setup: doctor names no actor the repo's roster lacks")
				}
				args := []string{"fix"}
				if cmd == "doctor-fix" {
					args = []string{"doctor", "--fix"}
				}
				out := jAgentsRun(kai, fc, &jCodex, "thread-1", args...).Out()
				if st := fc.Git("status", "--porcelain", "--untracked-files=all"); st != "" {
					t.Errorf("lore %s in a linked repo changed or added files:\n%s\n%s", strings.Join(args, " "), st, out)
				}
				if got, _ := filepath.Glob(kai.LorePath("stores", "*", "*", "*", "actors", m[1]+".json")); len(got) == 0 {
					t.Errorf("lore %s wrote the actor row into no folder of the store clone:\n%s", strings.Join(args, " "), out)
				}
				jAgentsRun(kai, fc, &jCodex, "thread-1", "doctor").Never(t, "actor_roster")
			})
		})
	}
}
