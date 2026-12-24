package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
)

// later and evenLater stamp writes after the roster's first ones.
const (
	later     = "2026-01-03T00:00:00.000Z"
	evenLater = "2026-01-04T00:00:00.000Z"
)

// untaggedID is a new id of a table whose ids have no tag of their own.
func untaggedID(t *testing.T, prefix ids.Prefix) ids.AnyID {
	t.Helper()
	_, rest, _ := strings.Cut(mustID[ids.Memory](t).String(), "_")
	return mustParse(t, string(prefix)+"_"+rest)
}

// inviteRow is an invite of email with status, for the projects and roles
// given as JSON lists.
func inviteRow(id ids.AnyID, at, email, status, projects, roles string) string {
	return rowJSONAt(schema.TableInvites, id, at, map[string]string{"email": `"` + email + `"`, "status": `"` + status + `"`, "projects": projects,
		"roles": roles, "teams": `[]`, "period_type": `"employee"`})
}

// TestCommitsAfterAStintEnds (devco:D-1186): every kind of change (a row
// added, edited, removed) of every kind of row gets the same verdict once
// its author's stints ended, however they joined; a member's is read.
func TestCommitsAfterAStintEnds(t *testing.T) {
	t.Parallel()
	tables := map[string]ids.Prefix{schema.TableMemories: ids.PrefixMemory, schema.TableTasks: ids.PrefixTask, schema.TableDecisions: ids.PrefixDecision,
		schema.TableRules: ids.PrefixRule, schema.TableHotfixes: ids.PrefixHotfix}
	for _, joined := range []string{"", schema.InviteStatusAccepted, schema.InviteStatusRevoked, schema.InviteStatusPending} {
		for _, left := range []bool{true, false} {
			name := "added by an admin"
			if joined != "" {
				name = "invite " + joined
			}
			if left {
				name += ", left"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				o := newOrgTeam(t)
				row := func(table string, id ids.AnyID, by person, at, body string) string {
					return rowJSONAt(table, id, at, map[string]string{"body": `"` + body + `"`, "updated_by": `"` + by.actor.String() + `"`, "created_by": `"` + by.actor.String() + `"`})
				}
				first, added, edited := map[string]string{}, map[string]string{}, map[string]string{}
				removed := map[string]string{}
				ofKind := map[string][3]ids.AnyID{} // added, edited, removed
				for table, prefix := range tables {
					k := [3]ids.AnyID{untaggedID(t, prefix), untaggedID(t, prefix), untaggedID(t, prefix)}
					ofKind[table] = k
					first[orgPath(table, k[1])] = row(table, k[1], o.boss, rowHLCTime, "as it was")
					first[orgPath(table, k[2])] = row(table, k[2], o.boss, rowHLCTime, "as it was")
					added[orgPath(table, k[0])] = row(table, k[0], o.max, later, "added")
					edited[orgPath(table, k[1])] = row(table, k[1], o.max, later, "edited")
					removed[orgPath(table, k[2])] = ""
				}
				if joined != "" {
					inv := mustID[ids.Invite](t)
					first[orgPath(schema.TableInvites, inv)] = inviteRow(inv, rowHLCTime, o.max.email, joined, `[]`, `[]`)
				}
				o.h.commit(o.boss.email, first)
				if left {
					o.h.commit(o.boss.email, map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-02T00:00:00.000Z", "member", "2026-01-02")})
				}
				o.h.commit(o.max.email, added)
				o.h.commit(o.max.email, edited)
				o.h.commit(o.max.email, removed)

				b := orgFolderClone(t, o.h.remote)
				for table, k := range ofKind {
					for i, change := range []string{"added", "edited", "removed"} {
						why := heldReason(t, b, k[i])
						if held := strings.Contains(why, "marked as left"); held != left || (why != "") != left {
							t.Errorf("%s %s: hold = %q, want held: %v", table, change, why, left)
						}
					}
					if !left {
						continue
					}
					if _, read := readField(t, b, k[0], "body"); read {
						t.Errorf("%s: the added row is read", table)
					}
					for _, id := range k[1:] {
						if body, _ := readField(t, b, id, "body"); body != "as it was" {
							t.Errorf("%s: a row they changed reads %q, want the version before", table, body)
						}
					}
				}
			})
		}
	}
}

// TestOwnStintIsAnAdminsToOpen (devco:D-1186): an invite taken up before
// does not let its person change or open a stint; a pending one does, in
// one commit (rows written since folded in) or in several, and what they
// write after it is read.
func TestOwnStintIsAnAdminsToOpen(t *testing.T) {
	t.Parallel()
	for _, status := range []string{schema.InviteStatusAccepted, schema.InviteStatusPending} {
		for _, commits := range []string{"one", "several"} {
			t.Run(status+"/"+commits, func(t *testing.T) {
				t.Parallel()
				o := newOrgTeam(t)
				inv, note, after := mustID[ids.Invite](t), mustID[ids.Memory](t), mustID[ids.Memory](t)
				contact := mustID[ids.ActorContact](t)
				o.h.commit(o.boss.email, map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-02T00:00:00.000Z", "member", "2026-01-02"),
					orgPath(schema.TableInvites, inv): inviteRow(inv, rowHLCTime, o.max.email, status, `[]`, `[]`)})
				again := o.max
				again.period = mustID[ids.ActorPeriod](t)
				steps := []map[string]string{
					{orgPath(schema.TableActorContacts, contact): rowJSONAt(schema.TableActorContacts, contact, later, map[string]string{"actor_id": `"` + o.max.actor.String() + `"`, "value_norm": `"max@home.example"`})},
					{orgPath("actor_periods", again.period): again.periodRowAt(later, "member", "")},
					{orgPath(schema.TableInvites, inv): inviteRow(inv, later, o.max.email, schema.InviteStatusAccepted, `[]`, `[]`) + "\n"},
					{orgPath("memories", note): stampedRow(note, o.max.actor, later, "back again")},
				}
				if commits == "one" {
					all := map[string]string{}
					for _, s := range steps {
						for p, raw := range s {
							all[p] = raw
						}
					}
					steps = []map[string]string{all}
				}
				for _, s := range steps {
					o.h.commit(o.max.email, s)
				}
				o.h.commit(o.max.email, map[string]string{orgPath("memories", after): stampedRow(after, o.max.actor, evenLater, "and on")})

				b := orgFolderClone(t, o.h.remote)
				want := status == schema.InviteStatusPending
				for name, id := range map[string]ids.AnyID{"stint": again.period, "note": note, "later note": after} {
					if why := heldReason(t, b, id); (why == "") != want {
						t.Errorf("the %s: hold = %q, want read: %v", name, why, want)
					}
				}
			})
		}
	}

	// a member, the invite they came by taken up: their stint is an admin's
	o := newOrgTeam(t)
	inv := mustID[ids.Invite](t)
	o.h.commit(o.boss.email, map[string]string{orgPath(schema.TableInvites, inv): inviteRow(inv, rowHLCTime, o.max.email, schema.InviteStatusAccepted, `[]`, `[]`)})
	o.h.commit(o.max.email, map[string]string{orgPath("actor_periods", o.max.period): strings.Replace(o.max.periodRowAt(later, "member", ""), `"2026-01-01"`, `"2020-01-01"`, 1)})
	if why := heldReason(t, orgFolderClone(t, o.h.remote), o.max.period); why == "" {
		t.Error("a member's change of their own stint is read")
	}
}

// TestInviteIsAnAdminsToWrite (devco:D-1186): the person an invite names
// may only take it up: what it gives, and whether it is open, is an
// admin's.
func TestInviteIsAnAdminsToWrite(t *testing.T) {
	t.Parallel()
	project := `["` + mustID[ids.Project](t).String() + `"]`
	for _, c := range []struct {
		name, from, to, projects, roles string
		read                            bool
	}{
		{"taken up", schema.InviteStatusPending, schema.InviteStatusAccepted, `[]`, `[]`, true},
		{"opened again", schema.InviteStatusAccepted, schema.InviteStatusPending, `[]`, `[]`, false},
		{"another project", schema.InviteStatusPending, schema.InviteStatusPending, project, `[]`, false},
		{"another role", schema.InviteStatusPending, schema.InviteStatusAccepted, `[]`, `["lead"]`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			o := newOrgTeam(t)
			inv := mustID[ids.Invite](t)
			p := orgPath(schema.TableInvites, inv)
			o.h.commit(o.boss.email, map[string]string{p: inviteRow(inv, rowHLCTime, o.max.email, c.from, `[]`, `[]`)})
			o.h.commit(o.max.email, map[string]string{p: inviteRow(inv, later, o.max.email, c.to, c.projects, c.roles)})
			if why := heldReason(t, orgFolderClone(t, o.h.remote), inv); (why == "") != c.read {
				t.Errorf("hold = %q, want read: %v", why, c.read)
			}
		})
	}
}

// TestRemovalIsJudgedLikeAnEdit (devco:D-1186): who may not change a row
// may not take its file away, in a plain commit and in a merge: someone
// not on the roster, a contractor outside their projects. A member may,
// and the file of a deleted row is anyone's to clear away.
func TestRemovalIsJudgedLikeAnEdit(t *testing.T) {
	t.Parallel()
	const stranger = "someone@else.example"
	for _, kind := range []string{"plain", "merge", "merge that drops it"} {
		for who, held := range map[string]string{"stranger": "not on the roster", "contractor": "a contractor in this org", "member": "", "admin": ""} {
			t.Run(kind+"/"+who, func(t *testing.T) {
				t.Parallel()
				o := newOrgTeam(t)
				author := map[string]string{"stranger": stranger, "contractor": o.cy.email, "member": o.max.email, "admin": o.boss.email}[who]
				row, deleted := mustID[ids.Memory](t), mustID[ids.Memory](t)
				own := "web/memories/" + mustID[ids.Memory](t).String() + ".json"
				files := map[string]string{
					orgPath("memories", row):                       stampedRow(row, o.boss.actor, "2026-01-02T00:00:00.000Z", "as it was"),
					"web/projects/" + o.project.String() + ".json": rowJSON("projects", o.project, map[string]string{"name": `"web"`}),
					own:                          `{"_table":"memories","_v":2,"_hlc":"2026-01-02T00:00:00.000Z/0000/` + o.boss.actor.String() + `","id":"` + strings.TrimSuffix(filepath.Base(own), ".json") + `","body":"theirs","updated_by":"` + o.boss.actor.String() + `"}` + "\n",
					orgPath("memories", deleted): rowJSON("memories", deleted, map[string]string{"_deleted": "true", "updated_by": `"` + o.boss.actor.String() + `"`}),
				}
				paths := []string{orgPath("memories", row), orgPath("memories", deleted), own}
				switch kind {
				case "plain":
					o.h.commit(o.boss.email, files)
				case "merge":
					o.h.commit(o.boss.email, files)
					o.sideLine(t, "side")
					o.h.mergeTree(author, "side")
				default: // the rows come from the merged line, and the merge leaves them out
					gitT(t, o.h.dir, "switch", "--quiet", "-c", "side")
					o.h.commitLocal(o.boss.email, files)
					gitT(t, o.h.dir, "switch", "--quiet", testBranch)
					o.sideLine(t)
					o.h.mergeTree(author, "side")
				}
				for _, p := range paths {
					if _, err := os.Stat(filepath.Join(o.h.dir, filepath.FromSlash(p))); err != nil {
						t.Fatal(err)
					}
				}
				gitT(t, o.h.dir, append([]string{"rm", "--quiet", "--force", "--"}, paths...)...)
				o.h.commit(author, nil)

				b := orgFolderClone(t, o.h.remote)
				if why := heldReason(t, b, row); (held == "") != (why == "") || !strings.Contains(why, held) {
					t.Errorf("the removal: hold = %q, want %q", why, held)
				}
				if _, read := readField(t, b, row, "body"); read != (held != "") {
					t.Errorf("the row is read: %v, want %v", read, held != "")
				}
				if why := heldReason(t, b, deleted); why != "" {
					t.Errorf("the file of a deleted row: hold = %q, want none", why)
				}
				if who == "contractor" {
					if why := heldReason(t, b, mustParse(t, strings.TrimSuffix(filepath.Base(own), ".json"))); why != "" {
						t.Errorf("a row of the contractor's project: hold = %q, want none", why)
					}
				}
			})
		}
	}
}

// mustParse is the id s holds.
func mustParse(t *testing.T, s string) ids.AnyID {
	t.Helper()
	id, err := ids.ParseAny(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
