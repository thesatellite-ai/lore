//go:build stories && !windows

package stories

// O_squash_merged_rows_test.go — devco D-1056 (bug hunt H-319) on the
// owner-shaped machine (story O). A teammate's clone of the team store has
// local commits (branch notes promoted to the shared notes, then more
// notes) and is behind the remote, where the admin added notes and a new
// person. The old `lore sync` merged the remote and then folded the
// teammate's commits, the merge included, into one commit on the local
// commit a branch layer names: that commit held every row the merge
// brought in as the teammate's own, and the push never landed. Now the
// commits the sync sends hold only the teammate's rows, and a clone an
// older lore left with such a commit is put right by `lore sync --repair`.

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// oMrGit runs git on the team remote and returns its trimmed output.
func oMrGit(t *testing.T, gitDir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", gitDir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// oMrOnlyOwn fails when a single-parent commit of from..to on the remote
// changes a file that theirs names (what the other side pushed).
func oMrOnlyOwn(t *testing.T, gitDir, from, to string, theirs []string) {
	t.Helper()
	if out, err := exec.Command("git", "--git-dir", gitDir, "merge-base", "--is-ancestor", from, to).CombinedOutput(); err != nil {
		t.Fatalf("[O D-1056] the push did not land on the remote tip it merged: %v %s", err, out)
	}
	for _, c := range strings.Fields(oMrGit(t, gitDir, "rev-list", "--no-merges", to, "^"+from)) {
		for _, f := range strings.Fields(oMrGit(t, gitDir, "diff-tree", "--no-commit-id", "--name-only", "-r", c)) {
			if slices.Contains(theirs, f) {
				t.Fatalf("[O D-1056] commit %s (%s) holds %s, a row the merge brought in", c[:8], oMrGit(t, gitDir, "log", "-1", "--format=%s", c), f)
			}
		}
	}
}

func TestStoryOSquashMergedRows(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	web := s.Seed(s.Remote("github.com/"+oOwner+"/web"), func(dir string) { PlainRepo(t, dir) })
	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	ada.LoreIn(pc, "member", "add", "--email", oMemOrg.Email, "--name", oMemOrg.Name, "--role", "admin", "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)
	mo := s.OwnerShaped(OwnerShape{Personal: oMemPersonal, Org: oMemOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	mwc := mo.CloneTo(web, mo.OrgDir("web"))
	oJoinSteps(t, mo, mwc.Dir, oOrg, oMemOrg)
	oJoin(t, mo, mwc.Dir, oOrg, "git@"+oAlias+":"+oOwner+"/lore-team.git").OK(t)
	mo.Lore(mwc.Dir, "org", "link", "--org", oOrg, "--project", "web", "--yes").OK(t)
	mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: the first one").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	moStore := filepath.Join(mo.Home, ".lore", "stores", oOwner, "lore-team") // mo's clone of the team store
	tip := func() string { return oMrGit(t, team.Dir, "rev-parse", "main") }
	// adaPushes: the admin adds notes and a new person, and syncs; it
	// returns the files that push changed on the remote
	adaPushes := func(tag, email string) []string {
		t.Helper()
		before := tip()
		for _, n := range []string{"one", "two", "three"} {
			ada.Lore(pc.Dir, "memory", "add", "--body", "sprocket note "+tag+" "+n, "--to", oOrg+"/org").OK(t)
		}
		ada.LoreIn(pc, "member", "add", "--email", email, "--name", "Cy "+tag, "--role", "member", "--yes").OK(t)
		ada.LoreIn(pc, "sync").OK(t)
		theirs := strings.Fields(oMrGit(t, team.Dir, "diff", "--name-only", before, tip()))
		if len(theirs) < 4 {
			t.Fatalf("[O D-1056] fixture: the admin's push changed %v, want three notes and a person", theirs)
		}
		return theirs
	}

	s.Step("D-1056/a-sync-behind-the-remote-sends-only-own-rows", func() {
		// notes kept with a code branch, promoted to the shared notes, then
		// more notes on main: local commits, the layer's base among them
		mwc.Git("switch", "-q", "-c", "feat/forms")
		a := idIn(t, blMemID, mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget forms note: validate on blur").OK(t))
		b := idIn(t, blMemID, mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget forms note: labels above fields").OK(t))
		mo.Lore(mwc.Dir, "branch", "promote", "--ids", a+","+b, "--yes").OK(t)
		mwc.Git("switch", "-q", "main")
		mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: the build caches modules").OK(t)
		mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: deploys freeze on fridays").OK(t)
		theirs := adaPushes("first", "cy.first@acme.example")
		from := tip()
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).Never(t, "kept on this machine", "held back", "E_CONTENDED")
		if tip() == from {
			t.Fatal("[O D-1056] the sync pushed nothing")
		}
		oMrOnlyOwn(t, team.Dir, from, tip(), theirs)
		if s.Git(moStore, "rev-parse", "HEAD") != tip() {
			t.Fatal("[O D-1056] mo's clone is not level with the remote after the sync")
		}
		ada.LoreIn(pc, "sync").OK(t)
		ada.Lore(pc.Dir, "memory", "list", "--store", oOrg+"/web").OK(t).Says(t, "validate on blur", "labels above fields", "caches modules", "freeze on fridays")
	})

	s.Step("D-1056/sync-repair-rebuilds-a-swallowed-commit", func() {
		mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: kept before the bad commit").OK(t)
		keep := s.Git(moStore, "rev-parse", "HEAD")
		mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: inside the bad commit").OK(t)
		theirs := adaPushes("second", "cy.second@acme.example")
		from := tip()
		// what an older lore left: the merge's tree as ONE commit of mo's on
		// a local commit, then a later note
		id := []string{"-c", "user.name=" + oMemOrg.Name, "-c", "user.email=" + oMemOrg.Email}
		s.Git(moStore, "fetch", "-q", team.Dir, "main")
		s.Git(moStore, append(id, "merge", "-q", "--no-verify", "--no-ff", "-m", "merge", from)...)
		bad := s.Git(moStore, append(id, "commit-tree", "HEAD^{tree}", "-p", keep, "-m", "lore: batch 9 rows")...)
		s.Git(moStore, "reset", "-q", "--hard", bad)
		mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: after the bad commit").OK(t)
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg, "--repair").OK(t).
			Says(t, "repaired: ", "only your own rows", "refs/lore/backup/repair-").Never(t, "kept on this machine")
		oMrOnlyOwn(t, team.Dir, from, tip(), theirs)
		ada.LoreIn(pc, "sync").OK(t)
		ada.Lore(pc.Dir, "memory", "list", "--store", oOrg+"/web").OK(t).Says(t, "kept before the bad commit", "inside the bad commit", "after the bad commit")
		// a clean clone: the repair says so and changes nothing
		at := s.Git(moStore, "rev-parse", "HEAD")
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg, "--repair").OK(t).Says(t, "nothing to repair")
		if s.Git(moStore, "rev-parse", "HEAD") != at {
			t.Fatal("[O D-1056] a repair with nothing to do moved the clone")
		}
	})
}
