package git

import (
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
)

// hotfixAt is a hotfix row file of id at severity, stating writer as its
// author, stamped wall.
func hotfixAt(id, writer ids.AnyID, wall, severity, title string) string {
	return `{"_table":"hotfixes","_v":2,"_hlc":"` + wall + `/0000/` + writer.String() + `","id":"` + id.String() +
		`","title":"` + title + `","severity":"` + severity + `","created_by":"` + writer.String() + `","updated_by":"` + writer.String() + `"}` + "\n"
}

// webPath is the path of a row file in the company folder web.
func webPath(table string, id ids.AnyID) string { return "web/" + table + "/" + id.String() + ".json" }

// TestPlainGitTeamFolderMustRules (devco D-1039, the owner's decision of
// 2026-12-01): a member on @web owns the company folder web's must rules
// and critical/high hotfixes. The replay reads their edit, lower severity
// and removal of them, with team membership as of each commit, the same
// rule lore's own write guard runs, so a change their lore let through is
// never held back on a teammate's clone. A member not on @web, the
// member's change in org/ or of a policy in web, a change after they left
// @web, and one made before they joined @web stay held back.
func TestPlainGitTeamFolderMustRules(t *testing.T) {
	t.Parallel()
	o := newOrgTeam(t)
	carol := newPerson(t, "carol@example.test")
	rid := func() ids.AnyID { return prefixedID(t, ids.PrefixRule) }
	edited, lowered, removed, byCarol, orgMust, late, early := rid(), rid(), rid(), rid(), rid(), rid(), rid()
	hot := prefixedID(t, ids.PrefixHotfix)
	pol := mustID[ids.Policy](t)
	web, api := prefixedID(t, ids.PrefixTeam), prefixedID(t, ids.PrefixTeam)
	maxOnly := `["` + o.max.actor.String() + `"]`
	o.h.commit(o.boss.email, map[string]string{
		orgPath("actors", carol.actor): carol.actorRow(), orgPath("actor_periods", carol.period): carol.periodRow("member", ""),
		orgPath("teams", web):                   rowJSON("teams", web, map[string]string{"handle": `"@web"`, "member_actor_ids": maxOnly}),
		orgPath("teams", api):                   rowJSON("teams", api, map[string]string{"handle": `"@api"`, "member_actor_ids": `[]`}),
		webPath("rules", edited):                ruleAt(edited, o.boss.actor, "2026-01-06T00:00:00.000Z", "must", "web: lint first"),
		webPath("rules", lowered):               ruleAt(lowered, o.boss.actor, "2026-01-06T00:00:00.100Z", "must", "web: no inline styles"),
		webPath("rules", removed):               ruleAt(removed, o.boss.actor, "2026-01-06T00:00:00.200Z", "must", "web: old browsers"),
		webPath("rules", byCarol):               ruleAt(byCarol, o.boss.actor, "2026-01-06T00:00:00.300Z", "must", "web: forms validate"),
		webPath("rules", late):                  ruleAt(late, o.boss.actor, "2026-01-06T00:00:00.400Z", "must", "web: one css file"),
		webPath("hotfixes", hot):                hotfixAt(hot, o.boss.actor, "2026-01-06T00:00:00.500Z", "critical", "web: cache poisoned"),
		orgPath("rules", orgMust):               ruleAt(orgMust, o.boss.actor, "2026-01-06T00:00:00.600Z", "must", "the company works in UTC"),
		"api/rules/" + early.String() + ".json": ruleAt(early, o.boss.actor, "2026-01-06T00:00:00.700Z", "must", "api: answers in json"),
	})
	// max is on @web: his edits of web's must rules and hotfix are his
	o.h.commit(o.max.email, map[string]string{webPath("rules", edited): ruleAt(edited, o.max.actor, "2026-01-06T00:00:01.000Z", "must", "web: lint and format first")})
	o.h.commit(o.max.email, map[string]string{webPath("rules", lowered): ruleAt(lowered, o.max.actor, "2026-01-06T00:00:02.000Z", "should", "web: no inline styles")})
	o.h.commit(o.max.email, map[string]string{webPath("rules", removed): ""})
	o.h.commit(o.max.email, map[string]string{webPath("hotfixes", hot): hotfixAt(hot, o.max.actor, "2026-01-06T00:00:03.000Z", "low", "web: cache poisoned")})
	// carol is not on @web; max in org/, of a policy in web, and in api
	// before he is on @api
	o.h.commit(carol.email, map[string]string{webPath("rules", byCarol): ruleAt(byCarol, carol.actor, "2026-01-06T00:00:04.000Z", "may", "web: forms validate")})
	o.h.commit(o.max.email, map[string]string{orgPath("rules", orgMust): ruleAt(orgMust, o.max.actor, "2026-01-06T00:00:05.000Z", "may", "the company works in UTC")})
	o.h.commit(o.max.email, map[string]string{webPath("policies", pol): rowJSON("policies", pol, map[string]string{"key": `"rules.budget"`, "value": `"1"`})})
	o.h.commit(o.max.email, map[string]string{"api/rules/" + early.String() + ".json": ruleAt(early, o.max.actor, "2026-01-06T00:00:06.000Z", "may", "api: answers in json")})
	// the admin puts max on @api (not retroactive) and takes him off @web
	o.h.commit(o.boss.email, map[string]string{
		orgPath("teams", api): rowJSON("teams", api, map[string]string{"handle": `"@api"`, "member_actor_ids": maxOnly}),
		orgPath("teams", web): rowJSON("teams", web, map[string]string{"handle": `"@web"`, "member_actor_ids": `[]`}),
	})
	o.h.commit(o.max.email, map[string]string{webPath("rules", late): ruleAt(late, o.max.actor, "2026-01-06T00:00:07.000Z", "may", "web: one css file")})

	b := orgFolderClone(t, o.h.remote)
	for _, id := range []ids.AnyID{edited, lowered, removed, hot} {
		if why := heldReason(t, b, id); why != "" {
			t.Errorf("devco:D-1039: %s, changed by a member of @web in web, is held back: %s", id, why)
		}
	}
	for _, c := range []struct {
		id   ids.AnyID
		want string
	}{
		{byCarol, "nor on the team @web"},
		{orgMust, "changes a must rule of the company"},
		{pol, "changes a company policy"},
		{early, "nor on the team @api"},
		{late, "nor on the team @web"},
	} {
		why := heldReason(t, b, c.id)
		if !strings.Contains(why, c.want) {
			t.Errorf("devco:D-1039: hold of %s = %q; want %q", c.id, why, c.want)
		}
	}
	if sev, _ := readField(t, b, orgMust, "severity"); sev != "must" {
		t.Errorf("org/'s must rule a member of @web lowered by hand reads severity %q, want must (the accepted version)", sev)
	}
}
