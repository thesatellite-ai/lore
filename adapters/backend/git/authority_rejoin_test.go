package git

import (
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
)

// invitedAt is inviteRow made at the time created.
func invitedAt(id ids.AnyID, created, email, status string) string {
	return strings.Replace(inviteRow(id, rowHLCTime, email, status, `[]`, `[]`), `,"email"`, `,"created_at":"`+created+`","email"`, 1)
}

// TestRejoinByInvite (devco:D-1187): on every reader a pending invite
// brings a person who left back only when it was made since they left,
// also with an older one still pending, and its person cannot change when
// it was made.
func TestRejoinByInvite(t *testing.T) {
	t.Parallel()
	const before, since = "2026-01-01T09:00:00.000Z", "2026-01-02T09:00:00.000Z"
	for name, c := range map[string]struct {
		made    []string
		restamp bool
		read    bool
	}{
		"made since":            {made: []string{since}, read: true},
		"made before":           {made: []string{before}},
		"one before, one since": {made: []string{before, since}, read: true},
		"dated again":           {made: []string{before}, restamp: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := newOrgTeam(t)
			files := map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-02T00:00:00.000Z", "member", "2026-01-02")}
			var last ids.AnyID
			for _, made := range c.made {
				last = mustID[ids.Invite](t)
				files[orgPath(schema.TableInvites, last)] = invitedAt(last, made, o.max.email, schema.InviteStatusPending)
			}
			o.h.commit(o.boss.email, files)
			if c.restamp {
				o.h.commit(o.max.email, map[string]string{orgPath(schema.TableInvites, last): invitedAt(last, since, o.max.email, schema.InviteStatusPending)})
			}
			again := o.max
			again.period = mustID[ids.ActorPeriod](t)
			o.h.commit(o.max.email, map[string]string{orgPath("actor_periods", again.period): again.periodRowAt(later, "member", "")})
			if why := heldReason(t, orgFolderClone(t, o.h.remote), again.period); (why == "") != c.read {
				t.Errorf("the new stint: hold = %q, want read: %v", why, c.read)
			}
		})
	}
}

// TestRejoinDoesNotCarryWhatCameBefore (devco:D-1187): a push folds one
// author's waiting commits, so the commit that brings a person back may
// hold rows they wrote while they were left: those stay held, the ones
// written since are read.
func TestRejoinDoesNotCarryWhatCameBefore(t *testing.T) {
	t.Parallel()
	o := newOrgTeam(t)
	inv, early, late := mustID[ids.Invite](t), mustID[ids.Memory](t), mustID[ids.Memory](t)
	o.h.commit(o.boss.email, map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-02T00:00:00.000Z", "member", "2026-01-02"),
		orgPath(schema.TableInvites, inv): invitedAt(inv, "2026-01-02T09:00:00.000Z", o.max.email, schema.InviteStatusPending)})
	again := o.max
	again.period = mustID[ids.ActorPeriod](t)
	o.h.commit(o.max.email, map[string]string{
		orgPath("memories", early):             stampedRow(early, o.max.actor, "2026-01-02T12:00:00.000Z", "while left"),
		orgPath("actor_periods", again.period): again.periodRowAt(later, "member", ""),
		orgPath("memories", late):              stampedRow(late, o.max.actor, evenLater, "since"),
	})
	b := orgFolderClone(t, o.h.remote)
	if why := heldReason(t, b, early); !strings.Contains(why, "marked as left") {
		t.Errorf("a row from before the new stint: hold = %q", why)
	}
	for name, id := range map[string]ids.AnyID{"stint": again.period, "a row written since": late} {
		if why := heldReason(t, b, id); why != "" {
			t.Errorf("%s: hold = %q, want none", name, why)
		}
	}
}
