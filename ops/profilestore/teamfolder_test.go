package profilestore_test

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestTeamFolderPinnedRows (devco D-1039, the owner's decision of
// 2026-12-01): the command checks of a must rule or critical/high hotfix
// (rule/hotfix edit --severity, archive, delete: RequireTeamOrAdminAt; lore
// edit, row move, pin, the --where forms and batch undo:
// RequireAdminForRows) let a member on @web change those of the folder
// web, and refuse them in org/ (no team's folder, also with a team named
// org on the roster), another folder, the bare org name and to a member
// on no team.
// RequireAdminAt, the policy check, stays an admin's in web too.
func TestTeamFolderPinnedRows(t *testing.T) {
	ctx := context.Background()
	newActor := func() ids.ID[ids.Actor] {
		id, err := ids.New[ids.Actor]()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	bob, carol, admin := newActor(), newActor(), newActor()
	team := func(env groundEnv, of ids.ID[ids.Actor], handle string) {
		id, err := ids.ParseAny("tem_" + strings.TrimPrefix(newActor().String(), "act_"))
		if err != nil {
			t.Fatal(err)
		}
		env.Put(row.Row{Table: schema.TableTeams, ID: id, Fields: map[string]value.Value{
			"handle": txt(t, handle), schema.FieldTeamMembers: txt(t, of.String()),
		}})
	}
	onWeb := newGroundEnv(t, bob, admin)
	team(onWeb, bob, "web")
	team(onWeb, bob, "org")
	noTeam := newGroundEnv(t, carol, admin)
	rid, err := ids.ParseAny("rul_" + strings.TrimPrefix(admin.String(), "act_"))
	if err != nil {
		t.Fatal(err)
	}
	must := row.Row{Table: schema.TableRules, ID: rid, Fields: map[string]value.Value{"severity": txt(t, schema.RuleSeverityMust)}}

	for _, c := range []struct {
		who  string
		env  groundEnv
		src  store.Source
		want bool // the change passes
	}{
		{"bob", onWeb, "agency/web", true},
		{"bob", onWeb, "agency/org", false},
		{"bob", onWeb, "agency/app", false},
		{"bob", onWeb, "agency", false},
		{"carol", noTeam, "agency/web", false},
	} {
		one := profilestore.RequireTeamOrAdminAt(ctx, c.env, c.src, "lower the severity of a company must rule", "lore rule edit --id x --severity should")
		rows := profilestore.RequireAdminForRows(ctx, c.env, []profilestore.Placed{{Source: c.src, Row: must}}, "archive", "lore rule archive --id x", "")
		for name, err := range map[string]error{"RequireTeamOrAdminAt": one, "RequireAdminForRows": rows} {
			switch {
			case c.want && err != nil:
				t.Errorf("devco:D-1039 %s, %s in %s: %v, want ok", name, c.who, c.src, err)
			case !c.want && !errs.Has(err, errs.Refused):
				t.Errorf("devco:D-1039 %s, %s in %s: %v, want E_REFUSED", name, c.who, c.src, err)
			case !c.want && !strings.Contains(err.Error(), "only in the folder of a team they are on"):
				t.Errorf("devco:D-1039 %s, %s in %s: %q does not say who else may", name, c.who, c.src, err)
			}
		}
	}
	// a policy of web is no team's
	if err := profilestore.RequireAdminAt(ctx, onWeb, "agency/web", "change a policy of the company folder agency/web", "lore policy set --key k --value v --to agency/web --yes"); !errs.Has(err, errs.Refused) {
		t.Errorf("devco:D-1039 a policy of web by bob: %v, want E_REFUSED", err)
	}
	// one refusal names only the rows not in bob's own folder
	other := must
	other.ID, err = ids.ParseAny("rul_" + strings.TrimPrefix(bob.String(), "act_"))
	if err != nil {
		t.Fatal(err)
	}
	err = profilestore.RequireAdminForRows(ctx, onWeb, []profilestore.Placed{{Source: "agency/web", Row: must}, {Source: "agency/org", Row: other}}, "archive", "lore rule archive --where x --yes", "")
	if !errs.Has(err, errs.Refused) || !strings.Contains(err.Error(), other.ID.String()) || strings.Contains(err.Error(), must.ID.String()) {
		t.Errorf("devco:D-1039 a mixed archive names %v; want only org/'s %s, never web's %s", err, other.ID, must.ID)
	}
}
