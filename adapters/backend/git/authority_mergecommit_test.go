package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/merge"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
)

// mergeTree starts a merge of revs into the hand store's branch as author
// and leaves it uncommitted (git's own flags in args, -s ours…).
func (h *handStore) mergeTree(author string, args ...string) {
	h.t.Helper()
	gitT(h.t, h.dir, append([]string{"-c", "user.name=x", "-c", "user.email=" + author, "merge", "--quiet", "--no-ff", "--no-commit"}, args...)...)
}

// sideLine makes n branches off the store branch, each with one own note
// of the admin, and one more note on the store branch itself.
func (o orgTeam) sideLine(t *testing.T, names ...string) {
	t.Helper()
	note := func(wall string) map[string]string {
		id := mustID[ids.Memory](t)
		return map[string]string{orgPath("memories", id): stampedRow(id, o.boss.actor, wall, "note")}
	}
	for _, n := range names {
		gitT(t, o.h.dir, "switch", "--quiet", "-c", n)
		o.h.commitLocal(o.boss.email, note("2026-01-03T00:00:00.000Z"))
		gitT(t, o.h.dir, "switch", "--quiet", testBranch)
	}
	o.h.commitLocal(o.boss.email, note("2026-01-03T00:00:00.500Z"))
}

// TestMergeCommitIsJudgedLikeAPlainOne (devco:D-1184): a change a merge
// commit makes itself gets the verdict the same change gets in a plain
// commit, for a merge of two lines and of three.
func TestMergeCommitIsJudgedLikeAPlainOne(t *testing.T) {
	t.Parallel()
	type change struct {
		author string
		files  map[string]string
		id     ids.AnyID
	}
	cases := map[string]func(t *testing.T, o orgTeam) change{
		"a stint raised": func(_ *testing.T, o orgTeam) change {
			return change{o.max.email, map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-04T00:00:00.000Z", "admin", "")}, o.max.period}
		},
		"a stint raised, stamp kept": func(_ *testing.T, o orgTeam) change {
			return change{o.max.email, map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRow("admin", "")}, o.max.period}
		},
		"a stint removed": func(_ *testing.T, o orgTeam) change {
			return change{o.max.email, map[string]string{orgPath("actor_periods", o.boss.period): ""}, o.boss.period}
		},
		"a person added": func(t *testing.T, o orgTeam) change {
			p := newPerson(t, "new@example.test")
			return change{o.max.email, map[string]string{orgPath("actors", p.actor): p.actorRow(), orgPath("actor_periods", p.period): p.periodRow("member", "")}, p.actor}
		},
		"a membership added": func(t *testing.T, o orgTeam) change {
			id := mustID[ids.ProjectMember](t)
			return change{o.max.email, map[string]string{orgPath("project_members", id): rowJSON("project_members", id, map[string]string{"actor_id": `"` + o.max.actor.String() + `"`, "project_id": `"` + o.project.String() + `"`})}, id}
		},
		"a team contact added": func(t *testing.T, o orgTeam) change {
			id := mustID[ids.TeamContact](t)
			return change{o.max.email, map[string]string{orgPath(string(schema.TableTeamContacts), id): rowJSON(string(schema.TableTeamContacts), id, map[string]string{"value": `"#elsewhere"`})}, id}
		},
		"a note by someone who left": func(t *testing.T, o orgTeam) change {
			o.h.commit(o.boss.email, map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-02T00:00:00.000Z", "member", "2026-01-02")})
			id := mustID[ids.Memory](t)
			return change{o.max.email, map[string]string{orgPath("memories", id): stampedRow(id, o.max.actor, "2026-01-04T00:00:00.000Z", "late")}, id}
		},
	}
	for name, mk := range cases {
		for _, kind := range []string{"plain", "merge", "octopus"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				o := newOrgTeam(t)
				c := mk(t, o)
				o.sideLine(t, "side", "side2")
				switch kind {
				case "merge":
					o.h.mergeTree(c.author, "side")
				case "octopus":
					o.h.mergeTree(c.author, "side", "side2")
				}
				o.h.commit(c.author, c.files)
				b := orgFolderClone(t, o.h.remote)
				if heldReason(t, b, c.id) == "" {
					t.Errorf("the change is read from a %s commit, want it held", kind)
				}
			})
		}
	}
}

// TestMergeCommitThatDropsAChange (devco:D-1184): a merge that keeps one
// line's older version over a change the other line made is the merger's
// own change: a member's is held and the change stays read, an admin's is
// the roster from then on.
func TestMergeCommitThatDropsAChange(t *testing.T) {
	t.Parallel()
	left := func(o orgTeam) map[string]string {
		return map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-04T00:00:00.000Z", "member", "2026-01-04")}
	}
	rule := prefixedID(t, ids.PrefixRule)
	must := func(o orgTeam) map[string]string {
		return map[string]string{orgPath("rules", rule): ruleAt(rule, o.boss.actor, "2026-01-04T00:00:00.000Z", "must", "kept")}
	}
	for name, tc := range map[string]struct {
		change func(orgTeam) map[string]string
		id     func(orgTeam) ids.AnyID
		field  string
		want   string
	}{
		"a stint's end": {left, func(o orgTeam) ids.AnyID { return o.max.period }, "ended_on", "2026-01-04"},
		"a must rule":   {must, func(orgTeam) ids.AnyID { return rule }, "body", "kept"},
	} {
		for _, byAdmin := range []bool{false, true} {
			// either line may be the merge's first parent
			for _, first := range []bool{false, true} {
				who := map[bool]string{false: "member", true: "admin"}[byAdmin] + map[bool]string{false: " onto the change", true: " onto the older line"}[first]
				t.Run(name+"/"+who, func(t *testing.T) {
					t.Parallel()
					o := newOrgTeam(t)
					o.sideLine(t, "side")
					o.h.commitLocal(o.boss.email, tc.change(o))
					author := o.max.email
					if byAdmin {
						author = o.boss.email
					}
					if first {
						gitT(t, o.h.dir, "branch", "--quiet", "-m", testBranch, "theirs")
						gitT(t, o.h.dir, "switch", "--quiet", "-C", testBranch, "side")
						o.h.mergeTree(author, "-s", "ours", "theirs")
					} else {
						o.h.mergeTree(author, "-s", "ours", "side")
						gitT(t, o.h.dir, "read-tree", "-u", "--reset", "side")
					}
					gitT(t, o.h.dir, "-c", "user.name=x", "-c", "user.email="+author, "commit", "--quiet", "--no-verify", "--author", "x <"+author+">", "-m", "merged")
					gitT(t, o.h.dir, "push", "--quiet", "origin", "HEAD:"+testBranch)
					b := orgFolderClone(t, o.h.remote)
					got, _ := readField(t, b, tc.id(o), tc.field)
					why := heldReason(t, b, tc.id(o))
					if !byAdmin && (why == "" || got != tc.want) {
						t.Errorf("a member's merge dropped the change: %s reads %q (held %q), want %q and a hold", tc.field, got, why, tc.want)
					}
					if byAdmin && (why != "" || got != "") {
						t.Errorf("an admin's merge kept the older version: %s reads %q (held %q), want it read as merged", tc.field, got, why)
					}
					if byAdmin && name == "a stint's end" && authorityNow(t, b).state.left(o.max.actor.String()) {
						t.Error("the replay still has the member as left after the admin's merge")
					}
				})
			}
		}
	}
}

// TestSyncMergeOfTheRosterIsRead (devco:D-1184): the row merge a member's
// sync makes when two accepted lines changed one roster row is read,
// whoever made the merge; the same merge with one more field changed by
// hand is the merger's own change.
func TestSyncMergeOfTheRosterIsRead(t *testing.T) {
	t.Parallel()
	reg, err := schema.NewRegistry(schema.Builtin()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, forged := range []bool{false, true} {
		o := newOrgTeam(t)
		p := orgPath("actor_periods", o.cy.period)
		row := func(at, started, ended string) string {
			f := map[string]string{"actor_id": `"` + o.cy.actor.String() + `"`, "type": `"contractor"`, "started_on": `"` + started + `"`}
			if ended != "" {
				f["ended_on"] = `"` + ended + `"`
			}
			return rowJSONAt("actor_periods", o.cy.period, at, f)
		}
		o.sideLine(t, "side")
		gitT(t, o.h.dir, "switch", "--quiet", "side")
		theirs := row("2026-01-05T00:00:00.000Z", "2025-12-01", "")
		o.h.commitLocal(o.boss.email, map[string]string{p: theirs})
		gitT(t, o.h.dir, "switch", "--quiet", testBranch)
		ours := row("2026-01-04T00:00:00.000Z", "2026-01-01", "2026-06-30")
		o.h.commitLocal(o.boss.email, map[string]string{p: ours})
		merged, conflict, err := merge.Driver{Registry: reg}.Merge([]byte(o.cy.contractorPeriod()), []byte(ours), []byte(theirs))
		if err != nil || conflict {
			t.Fatalf("merge: conflict %v, err %v", conflict, err)
		}
		if forged {
			merged = []byte(row("2026-01-05T00:00:00.000Z", "2025-12-01", "2027-06-30"))
		}
		if _, err := tryGit(t, o.h.dir, "-c", "user.name=x", "-c", "user.email="+o.max.email, "merge", "--quiet", "--no-ff", "--no-commit", "side"); err == nil {
			t.Fatal("the two lines did not clash")
		}
		if err := os.WriteFile(filepath.Join(o.h.dir, filepath.FromSlash(p)), merged, 0o600); err != nil {
			t.Fatal(err)
		}
		gitT(t, o.h.dir, "add", p)
		o.h.commit(o.max.email, nil)
		b := orgFolderClone(t, o.h.remote)
		if why := heldReason(t, b, o.cy.period); (why != "") != forged {
			t.Errorf("changed by hand %v: hold = %q", forged, why)
		}
		if forged {
			continue
		}
		if s, _ := readField(t, b, o.cy.period, "started_on"); s != "2025-12-01" {
			t.Errorf("the merged row starts on %q, want the side's 2025-12-01", s)
		}
		if held, err := b.Held(context.Background()); err != nil || len(held) != 0 {
			t.Errorf("held %v (err %v), want none", held, err)
		}
	}
}

// TestMergeCommitKeepsTheWriter (devco:D-1184): an ordinary row a merge
// rewrites with its old stamp is shown as the merger's, as in a plain
// commit; a contractor's merge cannot change another project's folder; and
// a version held on one line stays held when a merge blends it in.
func TestMergeCommitKeepsTheWriter(t *testing.T) {
	t.Parallel()
	o := newOrgTeam(t)
	note := mustID[ids.Memory](t)
	const wall = "2026-01-02T00:00:00.000Z"
	o.h.commit(o.boss.email, map[string]string{orgPath("memories", note): stampedRow(note, o.boss.actor, wall, "said")})
	o.sideLine(t, "side", "side2")
	o.h.mergeTree(o.max.email, "side")
	o.h.commit(o.max.email, map[string]string{orgPath("memories", note): stampedRow(note, o.boss.actor, wall, "never said")})
	walled := mustID[ids.Memory](t)
	o.h.mergeTree(o.cy.email, "side2")
	o.h.commit(o.cy.email, map[string]string{orgPath("memories", walled): stampedRow(walled, o.cy.actor, "2026-01-05T00:00:00.000Z", "wide")})
	b := orgFolderClone(t, o.h.remote)
	if w, _ := readField(t, b, note, "updated_by"); w != o.max.actor.String() {
		t.Errorf("a note rewritten in a merge names %q as its writer, want the merger %s", w, o.max.actor)
	}
	if heldReason(t, b, walled) == "" {
		t.Error("a contractor's note outside their projects is read from a merge commit")
	}
}

// TestMergeOfAHeldVersionStaysHeld (devco:D-1184): a merge that blends a
// held version of a roster row with an accepted one is no way to have it
// read, even when the blend is lore's own row merge.
func TestMergeOfAHeldVersionStaysHeld(t *testing.T) {
	t.Parallel()
	o := newOrgTeam(t)
	p := orgPath("actor_periods", o.max.period)
	o.sideLine(t, "side")
	gitT(t, o.h.dir, "switch", "--quiet", "side")
	forged := o.max.periodRowAt("2026-01-05T00:00:00.000Z", "admin", "")
	o.h.commitLocal(o.max.email, map[string]string{p: forged})
	gitT(t, o.h.dir, "switch", "--quiet", testBranch)
	ended := o.max.periodRowAt("2026-01-04T00:00:00.000Z", "member", "2026-06-30")
	o.h.commitLocal(o.boss.email, map[string]string{p: ended})
	merged, _, err := rowMerger().Merge([]byte(o.max.periodRow("member", "")), []byte(ended), []byte(forged))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tryGit(t, o.h.dir, "-c", "user.name=x", "-c", "user.email="+o.max.email, "merge", "--quiet", "--no-ff", "--no-commit", "side"); err == nil {
		t.Fatal("the two lines did not clash")
	}
	o.h.commit(o.max.email, map[string]string{p: string(merged)})
	b := orgFolderClone(t, o.h.remote)
	if heldReason(t, b, o.max.period) == "" {
		t.Error("the blended stint is read")
	}
	if r, _ := readField(t, b, o.max.period, "org_role"); r != "member" {
		t.Errorf("the stint reads org_role %q, want member", r)
	}
}

// TestHeldMergeUndoRuns (devco:D-1184): the commands a kept push prints
// for a held merge commit run as printed, end the hold and keep the rows
// the merge brought in.
func TestHeldMergeUndoRuns(t *testing.T) {
	t.Parallel()
	o := newOrgTeam(t)
	b := orgFolderClone(t, o.h.remote)
	o.sideLine(t, "side")
	gitT(t, o.h.dir, "push", "--quiet", "origin", "side")
	h := &handStore{t: t, remote: o.h.remote, dir: b.work}
	gitT(t, b.work, "fetch", "--quiet", o.h.dir, "side")
	mine, planted := mustID[ids.Memory](t), mustID[ids.ProjectMember](t)
	h.commitLocal(o.max.email, map[string]string{orgPath("memories", mine): stampedRow(mine, o.max.actor, "2026-01-05T00:00:00.000Z", "mine")})
	h.mergeTree(o.max.email, "FETCH_HEAD")
	h.commitLocal(o.max.email, map[string]string{
		orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-06T00:00:00.000Z", "admin", ""),
		orgPath("project_members", planted):    rowJSON("project_members", planted, map[string]string{"actor_id": `"` + o.max.actor.String() + `"`, "project_id": `"` + o.project.String() + `"`}),
	})
	hold := func() string {
		t.Helper()
		head, err := b.head(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		why, err := b.authorityHold(context.Background(), head)
		if err != nil {
			t.Fatal(err)
		}
		return why
	}
	files := gitT(t, b.work, "ls-files", "org/memories")
	_, cmds, ok := strings.Cut(hold(), "to drop yours run: ")
	cmds, _, _ = strings.Cut(cmds, ", then lore sync")
	if !ok || cmds == "" {
		t.Fatalf("the push hold prints no way out: %q", hold())
	}
	for _, c := range strings.Split(cmds, " && ") {
		f := strings.Fields(c)
		if len(f) < 4 || f[0] != "git" || f[2] != b.work {
			t.Fatalf("not a git command in the clone: %q", c)
		}
		if f[3] == "commit" { // the person's own identity, which gitT overrides
			f = append(f, "--author", "x <"+o.max.email+">")
		}
		gitT(t, b.work, f[3:]...)
	}
	if why := hold(); why != "" {
		t.Errorf("after the printed commands the push is still kept: %s", why)
	}
	if got := gitT(t, b.work, "ls-files", "org/memories"); got != files {
		t.Errorf("the undo changed the notes:\n%s\nwant\n%s", got, files)
	}
}

// TestSyncMergeOfTwoDeletesIsRead (devco:D-1184): a member whose own
// delete of a stint is held syncs after the admin deleted it too: lore's
// row merge keeps the earlier delete, the member's, and the merge is read.
// The same merge is held when the member's version changed more.
func TestSyncMergeOfTwoDeletesIsRead(t *testing.T) {
	t.Parallel()
	for _, more := range []bool{false, true} {
		o := newOrgTeam(t)
		p := orgPath("actor_periods", o.cy.period)
		row := func(at, day, started, by string) string {
			return rowJSONAt("actor_periods", o.cy.period, at, map[string]string{
				"actor_id": `"` + o.cy.actor.String() + `"`, "type": `"contractor"`, "started_on": `"` + started + `"`,
				"deleted_at": `"` + day + `T00:00:00Z"`, "deleted_by": `"` + by + `"`,
			})
		}
		o.sideLine(t, "side")
		gitT(t, o.h.dir, "switch", "--quiet", "side")
		started := "2026-01-01"
		if more {
			started = "2025-06-01"
		}
		mine := row("2026-01-04T00:00:00.000Z", "2026-01-04", started, o.max.actor.String())
		o.h.commitLocal(o.max.email, map[string]string{p: mine})
		gitT(t, o.h.dir, "switch", "--quiet", testBranch)
		admins := row("2026-01-05T00:00:00.000Z", "2026-01-05", "2026-01-01", o.boss.actor.String())
		o.h.commitLocal(o.boss.email, map[string]string{p: admins})
		merged, conflict, err := rowMerger().Merge([]byte(o.cy.contractorPeriod()), []byte(mine), []byte(admins))
		if err != nil || conflict || !strings.Contains(string(merged), "2026-01-04T00:00:00") {
			t.Fatalf("merge: conflict %v, err %v, %s; want the earlier delete kept", conflict, err, merged)
		}
		if _, err := tryGit(t, o.h.dir, "-c", "user.name=x", "-c", "user.email="+o.max.email, "merge", "--quiet", "--no-ff", "--no-commit", "side"); err == nil {
			t.Fatal("the two lines did not clash")
		}
		o.h.commit(o.max.email, map[string]string{p: string(merged)})
		b := orgFolderClone(t, o.h.remote)
		if why := heldReason(t, b, o.cy.period); (why != "") != more {
			t.Errorf("the member changed more %v: hold = %q", more, why)
		}
	}
}
