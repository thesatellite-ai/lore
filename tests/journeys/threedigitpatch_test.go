//go:build journeys && !windows

package journeys

// threedigitpatch_test.go — the release after 0.1.99 is 0.1.100
// (devco:D-1143). Lee's org runs lore 0.1.100 and declares it as the
// org's min_lore_version; a later "0.1.99" from Lee is a lower floor and
// is kept out (a text compare would call "0.1.99" the higher one). Ann's
// lore 0.1.99 still reads the org's notes, but every write is refused with
// the version it needs; on 0.1.101 she writes again. Every lore here is a
// build of this tree stamped as that release, so the story holds whatever
// release the tree itself is.

import (
	"testing"
)

const (
	tdOld  = "0.1.99"
	tdNew  = "0.1.100"
	tdNext = "0.1.101"

	tdBody    = "the deploy freeze starts friday noon"
	tdOldBody = "lore 0.1.99 must not write this"
	tdNewBody = "lore 0.1.101 writes this"
)

func TestJourneyThreeDigitPatchFloor(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	line := ""
	old, cur, next := stampedLoreAt(t, tdOld), stampedLoreAt(t, tdNew), stampedLoreAt(t, tdNext)

	w.Step("day1/lee-starts-the-org-and-ann-joins", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		tt.lore(tlLee, "init", "--non-interactive", "--name=app").OK(t)
		c := tt.repo[tlLee.Email]
		c.CommitAll("lore init")
		c.Git("push", "-q", "origin", "HEAD")
		tt.lore(tlLee, "org", "link", "--org", tlOrg, "--project", tlProject, "--yes").OK(t)
		tt.lore(tlLee, "memory", "add", "--body", tdBody, "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		_, line = tlInvite(t, lee, c.Dir, tlAnn.Email)
	})

	ann := tt.person(tlAnn)
	w.Step("day1/ann-joins", func() {
		tlJoin(t, ann, tt.repo[tlAnn.Email].Dir, tlTeamSetup, line, tlAnn, []string{tlFolders})
		tt.repo[tlAnn.Email].Git("pull", "-q", "--no-rebase", "origin", "main")
		tt.lore(tlAnn, "sync").OK(t)
		tt.lore(tlLee, "team", "add", "--handle", "@"+tlProject, "--members", "@ann", "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		tt.lore(tlAnn, "sync").OK(t)
	})

	// Lee runs lore 0.1.100 and declares it; 0.1.99 is lower, not higher
	w.Step("day2/lee-on-0.1.100-declares-0.1.100", func() {
		w.AdvanceDays(1)
		c := tt.repo[tlLee.Email]
		withBin(t, cur, c, "org", "config", "set", "--org", tlOrg, "--key", "min_lore_version", "--value", tdNew, "--push", "--yes").OK(t).
			Says(t, "now need lore "+tdNew, "(pushed)")
		withBin(t, cur, c, "org", "config", "get", "--org", tlOrg, "--key", "min_lore_version").OK(t).Says(t, "min_lore_version: "+tdNew)
		withBin(t, cur, c, "org", "config", "set", "--org", tlOrg, "--key", "min_lore_version", "--value", tdOld, "--push", "--yes").OK(t).
			Says(t, "already needs "+tdNew+"; kept").Never(t, "now need lore "+tdOld)
		withBin(t, cur, c, "org", "config", "get", "--org", tlOrg, "--key", "min_lore_version").OK(t).Says(t, "min_lore_version: "+tdNew)
		withBin(t, cur, c, "memory", "add", "--body", "lee writes on "+tdNew, "--yes").OK(t)
		withBin(t, cur, c, "sync").OK(t)
	})

	w.Step("day3/ann-on-0.1.99-reads-but-cannot-write", func() {
		w.AdvanceDays(1)
		c := tt.repo[tlAnn.Email]
		withBin(t, old, c, "sync")
		withBin(t, old, c, "search", "deploy freeze").OK(t).Says(t, tdBody)
		withBin(t, old, c, "memory", "add", "--body", tdOldBody, "--yes").
			Refused(t, "needs lore "+tdNew+" or later to write (this is "+tdOld+")", "Reading works", "lore upgrade")
	})

	w.Step("day3/ann-on-0.1.101-writes", func() {
		c := tt.repo[tlAnn.Email]
		withBin(t, next, c, "sync").OK(t)
		withBin(t, next, c, "memory", "add", "--body", tdNewBody, "--yes").OK(t)
		withBin(t, next, c, "sync").OK(t)
		withBin(t, cur, tt.repo[tlLee.Email], "sync").OK(t)
		withBin(t, cur, tt.repo[tlLee.Email], "search", "lore 0.1.101 writes").OK(t).Says(t, tdNewBody).Never(t, tdOldBody)
	})
}
