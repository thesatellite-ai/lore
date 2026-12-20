//go:build stories && !windows

package stories

// O_storeclone_identity_test.go — devco:D-1166 (H-427) on the owner-shaped
// machine (story O): the global git email is the personal one and an
// includeIf gives every repo under ~/code/<org>/ the org email. Ada keeps
// a personal store in git and has set no identity in lore. `lore fix` in
// an org repo rewrote the personal store clone's user.email to the org
// email, `lore fix` in a personal repo rewrote it back, and a repo with
// its own address flipped it a third way. Now the clone's git user comes
// only from the identity set in lore's config: none set writes nothing
// whatever repo lore runs in, and once set it is written once.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestStoryOStoreCloneIdentityFromConfig(t *testing.T) {
	s := New(t, "O")
	me := s.Remote("github.com/" + oAdminPersonal.Login + "/lore-me")
	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	orgRepo := ada.CloneTo(s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) }), ada.OrgDir("platform"))
	homeRepo := ada.CloneTo(s.Seed(s.Remote("github.com/"+oAdminPersonal.Login+"/blog"), func(dir string) { PlainRepo(t, dir) }), ada.Code("blog"))
	sideRepo := ada.CloneTo(s.Seed(s.Remote("github.com/"+oAdminPersonal.Login+"/side"), func(dir string) { PlainRepo(t, dir) }), ada.Code("side"))
	sideRepo.Git("config", "user.email", "ada@side.example")
	clone := ada.LorePath("stores", oAdminPersonal.Login, "lore-me")
	email := func() string {
		return strings.TrimSpace(s.TryGit(clone, "config", "--local", "user.email").Stdout)
	}

	s.Step("D-1166/personal-store-and-three-identities", func() {
		for _, c := range []*teamharness.Clone{homeRepo, orgRepo, sideRepo} {
			ada.LoreIn(c, "init", "--non-interactive", "--name="+filepath.Base(c.Dir)).OK(t)
		}
		ada.LoreIn(homeRepo, "store", "init", "me", me.SSHURL(), "--yes").OK(t)
		ada.LoreIn(orgRepo, "memory", "add", "--body", "the invoice template lives in the shared drive", "--to", "me").OK(t)
		if got := email(); got != "" {
			t.Fatalf("no identity set in lore: the clone got user.email %q (from the repo lore ran in)", got)
		}
	})
	s.Step("D-1166/lore-fix-in-each-repo-leaves-the-clone-alone", func() {
		for _, c := range []*teamharness.Clone{orgRepo, homeRepo, sideRepo, orgRepo} {
			ada.LoreIn(c, "fix").Never(t, "git user set to")
			if got := email(); got != "" {
				t.Fatalf("lore fix in %s: the clone got user.email %q", filepath.Base(c.Dir), got)
			}
		}
		// the clone commits as Ada's own global git email: doctor has
		// nothing to flag (it speaks only for no email or an older lore's)
		ada.LoreIn(homeRepo, "doctor").Never(t, "no identity is set in lore's config")
	})
	s.Step("D-1166/an-identity-set-in-lore-is-written-once", func() {
		// devco:D-1170: an older lore had left an address made up from the
		// OS user and the host name in the clone; identity set itself
		// rewrites it
		host, herr := os.Hostname()
		if herr != nil || host == "" {
			host = "laptop.local"
		}
		madeUp := "ada@" + host
		s.Git(clone, "config", "user.email", madeUp)
		ada.LoreIn(homeRepo, "identity", "set", "--identity", oAdminPersonal.Name+" <"+oAdminPersonal.Email+">", "--yes").OK(t).
			Says(t, "git user set to "+oAdminPersonal.Name+" <"+oAdminPersonal.Email+">").Says(t, "was "+madeUp)
		for _, c := range []*teamharness.Clone{orgRepo, homeRepo, sideRepo, orgRepo} {
			ada.LoreIn(c, "fix").Never(t, "git user set to")
		}
		if got := email(); got != oAdminPersonal.Email {
			t.Fatalf("the clone's user.email = %q, want %s", got, oAdminPersonal.Email)
		}
	})
}
