package team

import (
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/ops/setup"
	"github.com/thesatellite-ai/lore/schema"
)

// TestInviteAfterLeaving (devco:D-1187): the invite a person had when they
// left does not bring them back and is not printed again; `team invite`
// ends it and writes a new one, which does.
func TestInviteAfterLeaving(t *testing.T) {
	x := newFixture(t)
	const email = "tomas@agency.example"
	old := x.invite(setup.TeamInviteIn{Email: email})
	id := x.person("tomas", "Tomas", schema.ActorStatusLeft)
	var a row.Row
	for _, r := range x.e.All(schema.TableActors) {
		if r.ID == id.Any() {
			a = r
		}
	}
	x.e.Now = x.e.Now.AddDate(0, 0, 2)
	a.Fields[schema.FieldActorLeftAt] = value.DateTimeFrom(x.e.Now.Truncate(24 * time.Hour))
	x.e.Put(a)

	admin := x.e.CallerID
	x.e.CallerID = id
	_, err := x.join(old.Line, email)
	wantCode(t, "the old invite", err, errs.InviteRevoked)
	x.e.CallerID = admin
	_, err = x.ops().resend(x.ctx, setup.TeamInviteResendIn{Ref: email})
	wantCode(t, "resend of the old invite", err, errs.InviteRevoked)

	fresh := x.invite(setup.TeamInviteIn{Email: email})
	for _, r := range x.e.All(schema.TableInvites) {
		want := schema.InviteStatusPending
		if r.ID.String() == old.ID {
			want = schema.InviteStatusRevoked
		}
		if got := fieldText(r, schema.FieldInviteStatus); got != want {
			t.Errorf("invite %s is %s, want %s", r.ID, got, want)
		}
	}
	x.e.CallerID = id
	res, err := x.join(fresh.Line, email)
	if err != nil || !res.Rejoined || res.Actor != id.String() {
		t.Fatalf("the new invite: %+v %v", res, err)
	}
	if n := len(x.rowsOf(schema.TableActorPeriods, id)); n == 0 {
		t.Error("the join opened no stint")
	}
}
