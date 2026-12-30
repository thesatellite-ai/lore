package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/store"
)

// The days of these tests: the stint ends at noon of leftDay.
const (
	beforeLeft = "2026-02-01T10:00:00Z"
	sameDay    = "2026-02-02T09:00:00Z"
	leftDay    = "2026-02-02T12:00:00Z"
	afterLeft  = "2026-02-03T10:00:00Z"
	backAgain  = "2026-02-04T10:00:00Z"
)

// commitDated writes files ("" removes one) and commits them as author with
// the author and committer dates given, then pushes.
func (h *handStore) commitDated(author, authored, committed string, files map[string]string) {
	h.t.Helper()
	for p, body := range files {
		full := filepath.Join(h.dir, filepath.FromSlash(p))
		if body == "" {
			gitT(h.t, h.dir, "rm", "--quiet", p)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			h.t.Fatal(err)
		}
		gitT(h.t, h.dir, "add", p)
	}
	cmd := exec.Command("git", "-c", "user.name=x", "-c", "user.email="+author, "commit", "--quiet", "--no-verify", "-m", "edit")
	cmd.Dir = h.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+authored, "GIT_COMMITTER_DATE="+committed)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("git commit: %v\n%s", err, out)
	}
	gitT(h.t, h.dir, "push", "--quiet", "origin", testBranch)
}

// clientTeam is an org team and a client store its people write to.
type clientTeam struct {
	orgTeam
	client *handStore
	org    *Backend
}

// clientPath is the path of a row file in the client store's folder.
func clientPath(table string, id ids.AnyID) string {
	return "shop/" + table + "/" + id.String() + ".json"
}

// newClientTeam ends the stint of max and of cy at leftDay when left; the
// client store starts with rows of boss dated beforeLeft.
func newClientTeam(t *testing.T, left bool, first map[string]string) clientTeam {
	t.Helper()
	c := clientTeam{orgTeam: newOrgTeam(t), client: newHandStore(t)}
	if left {
		cy := strings.Replace(c.cy.contractorPeriod(), `"started_on"`, `"ended_on":"2026-02-02","started_on"`, 1)
		c.h.commitDated(c.boss.email, leftDay, leftDay, map[string]string{
			orgPath("actor_periods", c.max.period): c.max.periodRowAt("2026-02-02T12:00:00.000Z", "member", "2026-02-02"),
			orgPath("actor_periods", c.cy.period):  cy})
	}
	// the made-up remote's first commit is dated now: date it before the rest
	amend := exec.Command("git", "-c", "user.name=x", "-c", "user.email="+c.boss.email, "commit", "--quiet", "--amend", "--no-edit", "--no-verify", "--allow-empty", "--date", beforeLeft)
	amend.Dir = c.client.dir
	amend.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+beforeLeft)
	if out, err := amend.CombinedOutput(); err != nil {
		t.Fatalf("git commit --amend: %v\n%s", err, out)
	}
	gitT(t, c.client.dir, "push", "--quiet", "--force", "origin", testBranch)
	c.client.commitDated(c.boss.email, beforeLeft, beforeLeft, first)
	return c
}

// open is the client store as a reader with the org's roster opens it.
func (c *clientTeam) open(t *testing.T) *Backend {
	t.Helper()
	if c.org == nil {
		c.org = orgFolderClone(t, c.h.remote)
		c.org.marker.OrgFolder = rowfs.FolderOrg
	}
	b, err := OpenClone(context.Background(), c.client.remote, filepath.Join(t.TempDir(), "clones", "host", "client"), "shop", store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	b.SetRosterSource(c.org)
	return b
}

// TestClientStoreCommitsAfterAStintEnds (devco:D-1188): in a store with no
// org folder a row added, edited or removed after its author's stint ended
// is held, one from before it (the same day too) is read, and nothing of a
// person still in the org is held.
func TestClientStoreCommitsAfterAStintEnds(t *testing.T) {
	t.Parallel()
	for _, left := range []bool{true, false} {
		name := map[bool]string{true: "left", false: "still here"}[left]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			early, morning, added, edited, removed := mustID[ids.Memory](t), mustID[ids.Memory](t), mustID[ids.Memory](t), mustID[ids.Memory](t), mustID[ids.Memory](t)
			var boss person
			c := newClientTeam(t, left, map[string]string{"shop/readme.txt": "x"})
			boss = c.boss
			const stamp = "2026-01-02T00:00:00.000Z"
			c.client.commitDated(boss.email, beforeLeft, beforeLeft, map[string]string{
				clientPath("memories", edited):  stampedRow(edited, boss.actor, stamp, "as it was"),
				clientPath("memories", removed): stampedRow(removed, boss.actor, stamp, "as it was")})
			c.client.commitDated(c.max.email, beforeLeft, beforeLeft, map[string]string{clientPath("memories", early): stampedRow(early, c.max.actor, stamp, "early")})
			c.client.commitDated(c.max.email, sameDay, sameDay, map[string]string{clientPath("memories", morning): stampedRow(morning, c.max.actor, stamp, "morning")})
			c.client.commitDated(c.max.email, afterLeft, afterLeft, map[string]string{
				clientPath("memories", added):   stampedRow(added, c.max.actor, stamp, "added"),
				clientPath("memories", edited):  stampedRow(edited, c.max.actor, stamp, "edited"),
				clientPath("memories", removed): ""})
			b := c.open(t)
			for id, change := range map[ids.AnyID]string{added: "added", edited: "edited", removed: "removed"} {
				if why := heldReason(t, b, id); strings.Contains(why, "marked as left") != left || (why != "") != left {
					t.Errorf("%s: hold = %q, want held: %v", change, why, left)
				}
			}
			for id, body := range map[ids.AnyID]string{early: "early", morning: "morning"} {
				if got, _ := readField(t, b, id, "body"); got != body {
					t.Errorf("a row from before the stint ended reads %q, want %q (hold %q)", got, body, heldReason(t, b, id))
				}
			}
			if !left {
				return
			}
			for _, id := range []ids.AnyID{edited, removed} {
				if got, _ := readField(t, b, id, "body"); got != "as it was" {
					t.Errorf("a row changed after the stint ended reads %q, want the version before", got)
				}
			}
			// brought back: what they wrote is read again, on the same clone
			c.h.commitDated(c.boss.email, backAgain, backAgain, map[string]string{orgPath("actor_periods", c.max.period): c.max.periodRowAt("2026-02-04T10:00:00.000Z", "member", "")})
			gitT(t, c.org.work, "pull", "--quiet", "origin", testBranch)
			if why := heldReason(t, b, added); why != "" {
				t.Errorf("after the admin brought them back: hold = %q", why)
			}
		})
	}
}

// TestClientStoreCommitDates (devco:D-1188): a commit is as late as its
// author date, its committer date, the commits it is built on and the
// stamps of its rows say, whichever is the latest; a commit built on one
// from a clock ahead of now is judged by its own dates.
func TestClientStoreCommitDates(t *testing.T) {
	t.Parallel()
	const old, late = "2026-01-02T00:00:00.000Z", "2026-02-03T00:00:00.000Z"
	for _, tc := range []struct {
		name, authored, committed, onTopOf, stamp string
		held                                      bool
	}{
		{"both dates before", beforeLeft, beforeLeft, "", old, false},
		{"only the author date before", beforeLeft, afterLeft, "", old, true},
		{"only the committer date before", afterLeft, beforeLeft, "", old, true},
		{"built on a later commit", beforeLeft, beforeLeft, afterLeft, old, true},
		{"a later stamp", beforeLeft, beforeLeft, "", late, true},
		{"built on a commit from a clock years ahead", beforeLeft, beforeLeft, "2090-01-01T00:00:00Z", old, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newClientTeam(t, true, map[string]string{"shop/readme.txt": "x"})
			if tc.onTopOf != "" {
				c.client.commitDated(c.boss.email, tc.onTopOf, tc.onTopOf, map[string]string{"shop/readme.txt": "y"})
			}
			id := mustID[ids.Memory](t)
			c.client.commitDated(c.max.email, tc.authored, tc.committed, map[string]string{clientPath("memories", id): stampedRow(id, c.max.actor, tc.stamp, "a note")})
			if why := heldReason(t, c.open(t), id); (why != "") != tc.held {
				t.Errorf("hold = %q, want held: %v", why, tc.held)
			}
		})
	}
}

// TestClientStorePushAgrees (devco:D-1188): the push check of a clone holds
// the local commit every reader would hold, and the replay carried on over
// it, read back from disk or made anew gives one verdict.
func TestClientStorePushAgrees(t *testing.T) {
	t.Parallel()
	c := newClientTeam(t, true, map[string]string{"shop/readme.txt": "x"})
	b := c.open(t)
	ctx := context.Background()
	if held, err := b.Held(ctx); err != nil || len(held) != 0 {
		t.Fatalf("held %v, %v before the commit", held, err)
	}
	id := mustID[ids.Memory](t)
	c.client.commitDated(c.max.email, afterLeft, afterLeft, map[string]string{clientPath("memories", id): stampedRow(id, c.max.actor, "2026-01-02T00:00:00.000Z", "late")})
	gitT(t, b.work, "pull", "--quiet", c.client.dir, testBranch) // local: the tracking ref stays behind
	h, err := b.head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	why, err := b.authorityHold(ctx, h)
	if err != nil || !strings.Contains(why, "marked as left") {
		t.Errorf("push hold = %q, %v; want the commit held", why, err)
	}
	carried := authorityNow(t, b)
	whole, err := b.fullReplay(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	sameAuthority(t, whole, carried)
	newProcess(b)
	if why := heldReason(t, b, id); !strings.Contains(why, "marked as left") {
		t.Errorf("a later process: hold = %q", why)
	}
}

// TestClientStoreWallOutlastsTheStint (devco:D-1188): what a contractor
// wrote outside their projects stays held once their stint ended.
func TestClientStoreWallOutlastsTheStint(t *testing.T) {
	t.Parallel()
	c := newClientTeam(t, true, map[string]string{"shop/readme.txt": "x"})
	id := mustID[ids.Memory](t)
	c.client.commitDated(c.cy.email, beforeLeft, beforeLeft, map[string]string{clientPath("memories", id): stampedRow(id, c.cy.actor, "2026-01-02T00:00:00.000Z", "elsewhere")})
	if why := heldReason(t, c.open(t), id); !strings.Contains(why, "contractor") {
		t.Errorf("hold = %q, want the contractor wall", why)
	}
}

// TestLeftSinceOfASnapshot (devco:D-1188): a compacted org store's snapshot
// says who left, not when: the stamp of the stint row does, and a plain
// commit's own time does otherwise. Coming back clears it.
func TestLeftSinceOfASnapshot(t *testing.T) {
	t.Parallel()
	p := newPerson(t, "max@example.test")
	path := orgPath("actor_periods", p.period)
	const commitAt = 1_800_000_000
	ended := rosterDoc{ID: p.period.String(), ActorID: p.actor.String(), EndedOn: "2026-02-02", HLC: "2026-02-02T12:00:00.000Z/0000/" + p.actor.String()}
	about := map[string]bool{p.actor.String(): true}
	for _, snapshot := range []bool{true, false} {
		s := newRosterState()
		s.setDoc(path, ended)
		s.noteLeft(replayCommit{at: commitAt, snapshot: snapshot}, about)
		want := int64(commitAt)
		if snapshot {
			want = stampTime(ended)
		}
		if got := s.leftSince[p.actor.String()]; got != want || got == 0 {
			t.Errorf("snapshot %v: left since %d, want %d", snapshot, got, want)
		}
		s.noteLeft(replayCommit{at: commitAt + 5}, about) // a later change of their rows
		if got := s.leftSince[p.actor.String()]; got != want {
			t.Errorf("snapshot %v: a later roster change moved it to %d, want %d", snapshot, got, want)
		}
		back := ended
		back.EndedOn = ""
		s.setDoc(path, back)
		s.noteLeft(replayCommit{at: commitAt + 9}, about)
		if at, ok := s.leftSince[p.actor.String()]; ok {
			t.Errorf("snapshot %v: back in the org and still left since %d", snapshot, at)
		}
	}
}

// TestRosterLookup (devco:D-1188): a client store opened on its own finds
// its org's roster when a check first needs it, once; with no roster on this
// machine it is read as a store without an org.
func TestRosterLookup(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{true, false} {
		c := newClientTeam(t, true, map[string]string{"shop/readme.txt": "x"})
		id := mustID[ids.Memory](t)
		c.client.commitDated(c.max.email, afterLeft, afterLeft, map[string]string{clientPath("memories", id): stampedRow(id, c.max.actor, "2026-01-02T00:00:00.000Z", "late")})
		b := c.open(t)
		asked := 0
		b.SetRosterLookup(func(context.Context) *Backend {
			asked++
			if !known {
				return nil
			}
			return c.org
		})
		if asked != 0 {
			t.Error("the roster was looked up before a check needed it")
		}
		if why := heldReason(t, b, id); strings.Contains(why, "marked as left") != known {
			t.Errorf("roster known %v: hold = %q", known, why)
		}
		if _, read := readField(t, b, id, "body"); read == known {
			t.Errorf("roster known %v: the note is read: %v", known, read)
		}
		if asked != 1 {
			t.Errorf("the roster was looked up %d times, want once", asked)
		}
	}
}
