//go:build stories && !windows

package stories

// O_hand_reset_quiet_test.go — devco D-1058 (bug hunt H-321) on the
// owner-shaped machine (story O). A teammate put their clone of the team
// store right by hand (`git reset --hard` to the remote, then `git
// cherry-pick` of their own row commits) and the next `lore sync` printed
// a long list of "hand edit … waits" / "no field … changed" lines, one per
// row file. Commits that replay cleanly leave nothing to say; row files
// that differ from the last commit in no field are put back with ONE line
// that counts them.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoryOHandResetQuiet(t *testing.T) {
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
	id := []string{"-c", "user.name=" + oMemOrg.Name, "-c", "user.email=" + oMemOrg.Email}
	noise := []string{"hand edit", "no field", " waits", "edited by hand"}

	s.Step("D-1058/a-hand-reset-and-cherry-pick-that-replays-cleanly-says-nothing", func() {
		base := s.Git(moStore, "rev-parse", "HEAD")
		for _, n := range []string{"one", "two", "three"} {
			mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: local "+n).OK(t)
		}
		picks := strings.Fields(s.Git(moStore, "rev-list", "--reverse", base+"..HEAD"))
		if len(picks) < 3 {
			t.Fatalf("[O D-1058] fixture: %d local commits, want at least three", len(picks))
		}
		ada.Lore(pc.Dir, "memory", "add", "--body", "sprocket note: from the admin", "--to", oOrg+"/org").OK(t)
		ada.LoreIn(pc, "sync").OK(t)
		// by hand: level with the remote, then the own commits again
		s.Git(moStore, "fetch", "-q", team.Dir, "main")
		s.Git(moStore, "reset", "-q", "--hard", "FETCH_HEAD")
		s.Git(moStore, append(append(id, "cherry-pick"), picks...)...)
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).Never(t, noise...)
		ada.LoreIn(pc, "sync").OK(t)
		ada.Lore(pc.Dir, "memory", "list", "--store", oOrg+"/web").OK(t).Says(t, "local one", "local two", "local three")
	})

	s.Step("D-1058/row-files-with-no-field-changed-are-one-line", func() {
		files, err := filepath.Glob(filepath.Join(moStore, "web", "memories", "*.json"))
		if err != nil || len(files) < 3 {
			t.Fatalf("[O D-1058] fixture: row files %v, %v, want at least three", files, err)
		}
		for _, f := range files {
			b, rerr := os.ReadFile(f)
			if rerr != nil {
				t.Fatal(rerr)
			}
			// the same row saved another way (an editor, a checkout of an
			// older copy): the bytes differ, no field does
			if werr := os.WriteFile(f, append([]byte("\n"), b...), 0o644); werr != nil {
				t.Fatal(werr)
			}
		}
		r := mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).Says(t, "no field changed in ", " row files", "for example memories mem_")
		if n := strings.Count(r.Stdout+r.Stderr, "no field"); n != 1 {
			t.Fatalf("[O D-1058] %d \"no field\" lines for %d files, want one:\n%s%s", n, len(files), r.Stdout, r.Stderr)
		}
		if st := s.Git(moStore, "status", "--porcelain"); st != "" {
			t.Fatalf("[O D-1058] the files were not put back:\n%s", st)
		}
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).Never(t, noise...)
	})
}
