package profilestore_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestWriteGuardNamesEachRefusedRow (devco:D-1038, owner urgent
// 2026-12-01): a member on @web writes several rows into agency/web at
// once (a batch). The guard's verdict is the same as before (any row only
// an admin may change refuses the write), but the refusal names exactly
// the rows the member may not change and why, one per row kind, and its
// cause (engine.GuardRefused) lists them for the batch. Before, the first
// row that was not free was named, an ADD the member may make, with "a
// member adds rules only in the folder of a team they are on" and the
// command to join @web, a team he is on.
func TestWriteGuardNamesEachRefusedRow(t *testing.T) {
	ctx := context.Background()
	member, err := ids.New[ids.Actor]()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := ids.New[ids.Actor]()
	if err != nil {
		t.Fatal(err)
	}
	mem := newGroundEnv(t, member, admin)
	newID := func(prefix string) ids.AnyID {
		a, nerr := ids.New[ids.Actor]()
		if nerr != nil {
			t.Fatal(nerr)
		}
		id, perr := ids.ParseAny(prefix + "_" + strings.TrimPrefix(a.String(), "act_"))
		if perr != nil {
			t.Fatal(perr)
		}
		return id
	}
	mem.Put(row.Row{Table: schema.TableTeams, ID: newID("tem"), Fields: map[string]value.Value{
		"handle": txt(t, "web"), schema.FieldTeamMembers: txt(t, member.String()),
	}})
	rule := func(sev, body string) row.Row {
		return row.Row{Table: schema.TableRules, ID: newID("rul"), Fields: map[string]value.Value{"severity": txt(t, sev), "body": txt(t, body)}}
	}
	edit := func(r row.Row, body string) engine.GuardedWrite {
		after := r
		after.Fields = map[string]value.Value{"severity": r.Fields["severity"], "body": txt(t, body)}
		return engine.GuardedWrite{Before: &r, After: after}
	}
	addMust, addShould := rule("must", "pages load fast"), rule("should", "forms validate on blur")
	webMust, webShould := rule("must", "ships behind a flag"), rule("should", "small components")
	hfx := row.Row{Table: schema.TableHotfixes, ID: newID("hfx"), Fields: map[string]value.Value{"severity": txt(t, "critical"), "body": txt(t, "pin the parser")}}
	pol := row.Row{Table: schema.TablePolicies, ID: newID("pol"), Fields: map[string]value.Value{"key": txt(t, "branches.shared")}}
	mine := []engine.GuardedWrite{{After: addMust}, {After: addShould}, edit(webShould, "small, typed components")}

	// one refused row among the member's own: that row, never his adds
	err = profilestore.WriteGuard{Env: mem}.GuardWrite(ctx, "agency/web", append(mine, edit(webMust, "always behind a flag")))
	msg := messageOf(err)
	if !errs.Has(err, errs.Refused) || !strings.Contains(msg, webMust.ID.String()) {
		t.Fatalf("an edit of a must rule of web among his adds: %v, want E_REFUSED naming %s", err, webMust.ID)
	}
	for _, bad := range []string{addMust.ID.String(), addShould.ID.String(), webShould.ID.String(), "lore team", "a member adds rules"} {
		if strings.Contains(msg, bad) || strings.Contains(hintOf(err), bad) {
			t.Errorf("devco:D-1038: the refusal says %q (a change the member may make, or join a team he is on):\n%s\nhint: %s", bad, msg, hintOf(err))
		}
	}
	refusedRows(t, err, webMust.ID.String())

	// several: each listed with why, per kind; raising his own should
	// rule to must in web is his (a folder of a team he is on)
	gone := hfx
	gone.Deleted = true
	err = profilestore.WriteGuard{Env: mem}.GuardWrite(ctx, "agency/web", append(mine, edit(webMust, "x"), engine.GuardedWrite{Before: &hfx, After: gone}, engine.GuardedWrite{After: pol}, engine.GuardedWrite{Before: &webShould, After: webMust}))
	msg = messageOf(err)
	for _, want := range []string{
		"make 3 of these changes to agency/web",
		webMust.ID.String() + " is a must rule of the company folder agency/web; only an admin of the org changes it",
		hfx.ID.String() + " is a critical hotfix of the company folder agency/web; only an admin of the org changes it",
		pol.ID.String() + " is a policy of the company folder agency/web; only an admin of the org changes it",
		"nothing was written",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("devco:D-1038: the refusal misses %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, addMust.ID.String()) || strings.Contains(msg, "lore team") {
		t.Errorf("devco:D-1038: the refusal names an allowed add or a team command:\n%s", msg)
	}
	if !strings.Contains(hintOf(err), "ask an admin of agency (Ada Admin) to run: ") {
		t.Errorf("hint %q does not send them to the admin", hintOf(err))
	}
	refusedRows(t, err, webMust.ID.String(), hfx.ID.String(), pol.ID.String())

	// an add outside his teams' folders is refused with why; the org
	// folder names no team
	for src, want := range map[store.Source]string{
		"agency/app": addMust.ID.String() + " would be added to the company folder agency/app, and you are on no team whose folder it is (@app)",
		"agency/org": addMust.ID.String() + " would be added to the company folder agency/org; only an admin of the org adds or raises rows there",
	} {
		err = profilestore.WriteGuard{Env: mem}.GuardWrite(ctx, src, []engine.GuardedWrite{{After: addMust}, edit(webMust, "y")})
		if msg = messageOf(err); !strings.Contains(msg, want) {
			t.Errorf("devco:D-1038: in %s the refusal misses %q:\n%s", src, want, msg)
		}
	}

	// the verdict is unchanged: his adds and free edits alone pass
	if err = (profilestore.WriteGuard{Env: mem}).GuardWrite(ctx, "agency/web", mine); err != nil {
		t.Errorf("his own adds and edits in web: %v, want ok", err)
	}
}

// messageOf is the message of a lore error, "" for none.
func messageOf(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return ""
}

// refusedRows checks the refused rows err's cause lists, in order.
func refusedRows(t *testing.T, err error, want ...string) {
	t.Helper()
	var gr *engine.GuardRefused
	if !errors.As(err, &gr) {
		t.Fatalf("devco:D-1038: %v carries no engine.GuardRefused", err)
	}
	var got []string
	for _, r := range gr.Rows {
		got = append(got, r.ID)
		if r.Why == "" {
			t.Errorf("refused row %s has no why", r.ID)
		}
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("refused rows %v, want %v", got, want)
	}
	if !strings.Contains(gr.Ask, "Ada Admin") {
		t.Errorf("ask %q names no admin", gr.Ask)
	}
}
