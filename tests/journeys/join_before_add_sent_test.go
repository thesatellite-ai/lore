//go:build journeys && !windows

package journeys

// join_before_add_sent_test.go — devco D-1082. Lee adds Ann with
// `lore member add` but has not run `lore sync` yet; Ann runs
// `lore org import` (her own registration, no stint) and the member join
// step. The join was refused "on the roster … but marked as left" with an
// admin's `lore actor rejoin` line, though Ann never left. It now says
// she is not a member yet and names the sequence: Lee's member add, then
// Lee's lore sync, then the join line again. After Lee's sync the same
// join line passes.

import "testing"

func TestJourneyJoinBeforeAddIsSent(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	lee := tt.person(tlLee)

	tt.w.Step("day1/lee-adds-ann-without-sync", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		tt.lore(tlLee, "member", "add", "--email", tlAnn.Email, "--name", tlAnn.Name, "--yes").OK(t).
			Says(t, "added "+tlAnn.Email, "once the roster is sent (`lore sync`)")
	})

	ann := tt.person(tlAnn)
	dir := tt.repo[tlAnn.Email].Dir
	join := map[string]any{"invite": tt.store.SSHURL()}

	tt.w.Step("day1/ann-joins-before-the-add-is-sent", func() {
		tt.lore(tlAnn, "org", "import", "--url", tt.store.SSHURL(), "--key", "human:"+tlAnn.Email, "--name", tlAnn.Name, "--yes").OK(t)
		tlFirstSteps(t, ann, dir, tlTeamSetup, "member", tlAnn)
		r := ann.Lore(dir, "setup", "apply", tlTeamSetup, "--step", "join", "--answers", `{"invite":"`+tt.store.SSHURL()+`"}`)
		r.Refused(t).Says(t, tlAnn.Email+" is not a member of "+tlOrg, "no stint",
			"lore member add --email "+tlAnn.Email+", then lore sync", "run the join line again").
			Never(t, "marked as left", "rejoin")
	})

	tt.w.Step("day1/lee-syncs-and-ann-joins", func() {
		tt.lore(tlLee, "sync").OK(t)
		tlApply(t, ann, dir, tlTeamSetup, "join", join)
		tt.lore(tlLee, "member", "show", tlAnn.Email).OK(t).Says(t, tlAnn.Name, "active")
	})
}
