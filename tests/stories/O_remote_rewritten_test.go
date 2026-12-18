//go:build stories && !windows

package stories

// O_remote_rewritten_test.go — devco:D-1125 (bug hunt H-387) on the
// owner-shaped machine (story O): someone force-pushes other history over
// the code remote's live ref (refs/lore/live). Only live writes may stop:
// lore sync reports the live rows not sent and exits 0, a write to the
// personal store (--to me) and one to the org folder (--to <org>/org) go
// on, a live write stops E_READ_ONLY naming `lore live restore` and that
// other writes go on, nothing is pushed over the rewritten ref; after
// `lore live restore` the live write goes through and reaches the remote.

import (
	"strings"
	"testing"
)

func TestStoryORemoteRewrittenStopsOnlyLiveWrites(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	billing := s.Seed(s.Remote("github.com/"+oOwner+"/billing-app"), func(dir string) { PlainRepo(t, dir) })

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	bc := ada.CloneTo(billing, ada.OrgDir("billing-app"))
	const oldTitle, newTitle = "rotate the billing token", "publish the changelog"
	var other string

	s.Step("D-1125/live-ref-force-pushed-over", func() {
		ada.Lore(bc.Dir, "init", "--non-interactive", "--name=billing-app").OK(t)
		bc.CommitAll("lore init")
		ada.Lore(bc.Dir, "org", "config", "set", "--org", oOrg, "--key", "own", "--add", "github.com/"+oOwner+"/*", "--yes").OK(t)
		ada.Lore(bc.Dir, "task", "add", "--title", oldTitle, "--commitment", "accepted", "--to", "repo").OK(t)
		ada.Lore(bc.Dir, "sync").OK(t)
		oCheck(t, "D-1125/setup-live-ref-pushed", billing.Has("refs/lore/live"), "the live row never reached the remote")
		// a teammate force-pushes one unrelated commit (git's empty tree) over the live ref
		other = strings.TrimSpace(bc.Git("commit-tree", "-m", "other history", "4b825dc642cb6eb9a060e54bf8d69288fbee4904"))
		bc.Git("push", "-q", "-f", "--no-verify", "origin", other+":refs/lore/live") // as from a teammate's machine without lore
	})

	s.Step("D-1125/only-live-writes-stop", func() {
		sync := ada.Lore(bc.Dir, "sync").OK(t)
		oCheck(t, "D-1125/sync-reports", strings.Contains(sync.Out(), "live rows not sent") && strings.Contains(sync.Out(), "`lore live restore`"),
			"lore sync over a rewritten live ref does not report the live rows not sent:\n%s", sync.Out())
		ada.Lore(bc.Dir, "memory", "add", "--body", "the live ref was force-pushed", "--to", "me").OK(t)
		ada.Lore(bc.Dir, "memory", "add", "--body", "check refs before a mirror push", "--to", oOrg+"/org", "--yes").OK(t)
		w := ada.Lore(bc.Dir, "task", "add", "--title", newTitle, "--commitment", "accepted", "--to", "repo").Refused(t, "E_READ_ONLY")
		oCheck(t, "D-1125/live-write-hint", strings.Contains(w.Out(), "`lore live restore`") && strings.Contains(w.Out(), "rows that are not live go on"),
			"the live write's refusal does not name the restore and that other writes go on:\n%s", w.Out())
		oCheck(t, "D-1125/nothing-pushed", billing.Rev("refs/lore/live") == other, "the rewritten remote live ref was overwritten: %v", billing.Refs("refs/lore/"))
	})

	s.Step("D-1125/restore-then-live-writes", func() {
		ada.Lore(bc.Dir, "live", "restore", "--yes").OK(t)
		ada.Lore(bc.Dir, "task", "add", "--title", newTitle, "--commitment", "accepted", "--to", "repo").OK(t)
		ada.Lore(bc.Dir, "sync").OK(t)
		bc.Git("fetch", "-q", "origin", "refs/lore/live")
		hist := bc.Git("log", "-p", "FETCH_HEAD")
		oCheck(t, "D-1125/restored-live-ref", strings.Contains(hist, newTitle) && strings.Contains(hist, oldTitle),
			"the remote live ref after restore (want the old and the new task):\n%s", hist)
	})
}
