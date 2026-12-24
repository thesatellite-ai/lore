package git

import (
	"encoding/json"
	"testing"

	"github.com/thesatellite-ai/lore/schema"
)

// mergedDocs decodes raw row files by key.
func mergedDocs(t *testing.T, files map[string]string) map[string]rosterDoc {
	t.Helper()
	out := map[string]rosterDoc{}
	for p, raw := range files {
		var d rosterDoc
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out[p] = d
	}
	return out
}

// mergedState is a roster after an admin merged duplicates: act_a (left)
// into the live admin act_z, act_n (left) into the live member act_m; act_g
// is an agent act_a ran, act_b a member nobody merged.
func mergedState(t *testing.T) *rosterState {
	t.Helper()
	s := newRosterState()
	for p, d := range mergedDocs(t, map[string]string{
		"org/actors/act_a.json":        `{"id":"act_a","stable_key":"human:alice@home.example","status":"left","merged_into":"act_z"}`,
		"org/actors/act_b.json":        `{"id":"act_b","stable_key":"human:bob@acme.example"}`,
		"org/actors/act_g.json":        `{"id":"act_g","stable_key":"agent:auto/codex/0","owner_actor_id":"act_a"}`,
		"org/actors/act_m.json":        `{"id":"act_m","stable_key":"human:mia@acme.example"}`,
		"org/actors/act_n.json":        `{"id":"act_n","stable_key":"human:mia@home.example","status":"left","merged_into":"act_m"}`,
		"org/actors/act_z.json":        `{"id":"act_z","stable_key":"human:alice@acme.example"}`,
		"org/actor_periods/apd_b.json": `{"id":"apd_b","actor_id":"act_b","org_role":"member"}`,
		"org/actor_periods/apd_m.json": `{"id":"apd_m","actor_id":"act_m","org_role":"member"}`,
		"org/actor_periods/apd_z.json": `{"id":"apd_z","actor_id":"act_z","org_role":"admin"}`,
	}) {
		s.setDoc(p, d)
	}
	return s
}

// TestMergedActorIsItsTarget (devco:D-1183, bug hunt H-444): a commit
// signed with a merged-away actor's email is the actor it was merged
// into: an admin's stays an admin's, a member's is no more than a member's.
func TestMergedActorIsItsTarget(t *testing.T) {
	t.Parallel()
	s := mergedState(t)
	docs := mergedDocs(t, map[string]string{
		"rule":  `{"id":"rul_1","severity":"must","updated_by":"act_a","created_by":"act_a","_hlc":"1"}`,
		"note":  `{"id":"mem_1","updated_by":"act_n","created_by":"act_n","_hlc":"2"}`,
		"stint": `{"id":"apd_x","actor_id":"act_m","org_role":"admin","updated_by":"act_n"}`,
	})
	docOf := func(b string) (rosterDoc, bool) { d, ok := docs[b]; return d, ok }
	commit := func(author, path, blob string) (replayCommit, fileChange) {
		f := fileChange{path: path, oldBlob: "0000000", newBlob: blob}
		return replayCommit{id: "c", author: author, changes: []fileChange{f}}, f
	}
	judge := func(author, path, blob string) (string, bool) {
		c, f := commit(author, path, blob)
		if why := s.refusal(c, docOf); why != "" {
			return why, false
		}
		actor := s.authorActor(c, docOf)
		why, credit := s.fileRefusal(c, actor, f, docOf)
		if why == "" {
			why = s.roleRefusal(c, actor, f, "", "org", docOf)
		}
		return why, credit
	}
	if got := s.actorOf("alice@home.example"); got != "act_z" {
		t.Errorf("the merged duplicate's email is %q, want the live admin act_z", got)
	}
	if why, credit := judge("alice@home.example", "org/rules/rul_1.json", "rule"); why != "" || credit {
		t.Errorf("the admin's rule under the merged email: held %q, credited %v; want neither", why, credit)
	}
	if why, credit := judge("mia@home.example", "org/memories/mem_1.json", "note"); why != "" || credit {
		t.Errorf("a member's note under their merged email: held %q, credited %v; want neither", why, credit)
	}
	if why, _ := judge("mia@home.example", "org/actor_periods/apd_x.json", "stint"); why == "" {
		t.Error("a merged member made themselves admin, want it held")
	}
	if !s.owns("act_z", "act_g") {
		t.Error("the merged duplicate's agent is not the admin's")
	}
	if !s.adminSnapshot().emails["alice@home.example"] {
		t.Error("the org file check does not know the merged email as the admin's")
	}
}

// TestMergeByMemberIsHeld (devco:D-1183): a member who writes an admin's
// id into merged_into of their own row stays a member, in a plain commit
// and in a merge commit; the admin's own merge passes.
func TestMergeByMemberIsHeld(t *testing.T) {
	t.Parallel()
	s := mergedState(t)
	docs := mergedDocs(t, map[string]string{
		"forged": `{"id":"act_b","stable_key":"human:bob@acme.example","merged_into":"act_z","updated_by":"act_b"}`,
	})
	docOf := func(b string) (rosterDoc, bool) { d, ok := docs[b]; return d, ok }
	f := fileChange{path: "org/" + schema.TableActors + "/act_b.json", oldBlob: "b0", newBlob: "forged"}
	for _, merge := range []bool{false, true} {
		c := replayCommit{id: "c", author: "bob@acme.example", merge: merge, changes: []fileChange{f}}
		if why, _ := s.fileRefusal(c, "act_b", f, docOf); why == "" {
			t.Errorf("a member's forged merge into the admin is read (merge commit: %v)", merge)
		}
	}
	c := replayCommit{id: "c", author: "alice@acme.example", changes: []fileChange{f}}
	if why, _ := s.fileRefusal(c, "act_z", f, docOf); why != "" {
		t.Errorf("the admin's merge is held: %s", why)
	}
}

// TestMergeChainAndReturn (devco:D-1183): a chain ends at its last actor,
// a loop stops, a row back on the roster is itself again, and a merge that
// left the admin stint on the merged row takes no right away.
func TestMergeChainAndReturn(t *testing.T) {
	t.Parallel()
	s := mergedState(t)
	set := func(p, raw string) { s.setDoc(p, mergedDocs(t, map[string]string{p: raw})[p]) }
	set("org/actors/act_c.json", `{"id":"act_c","stable_key":"human:old@home.example","status":"left","merged_into":"act_a"}`)
	if got := s.actorOf("old@home.example"); got != "act_z" {
		t.Errorf("a chain of two merges ends at %q, want act_z", got)
	}
	set("org/actors/act_a.json", `{"id":"act_a","stable_key":"human:alice@home.example","status":"active","merged_into":"act_z"}`)
	if got := s.actorOf("alice@home.example"); got != "act_a" {
		t.Errorf("an actor back on the roster is %q, want itself", got)
	}
	set("org/actors/act_a.json", `{"id":"act_a","stable_key":"human:alice@home.example","status":"left","merged_into":"act_c"}`)
	_ = s.actorOf("alice@home.example") // act_a and act_c name each other: must end
	set("org/actors/act_a.json", `{"id":"act_a","stable_key":"human:alice@home.example","status":"left","merged_into":"act_b"}`)
	set("org/actor_periods/apd_a.json", `{"id":"apd_a","actor_id":"act_a","org_role":"admin"}`)
	if got := s.actorOf("alice@home.example"); got != "act_a" {
		t.Errorf("the merged row still holds the open admin stint, the email is %q, want act_a", got)
	}
}

// TestTrashedRosterRowGivesNothing (devco:D-1183): a stint or a contact in
// the trash (deleted_at, as `lore actor merge` leaves a folded stint) gives
// no right and names no one; restored, it counts again; and a member does
// not trash or restore a stint.
func TestTrashedRosterRowGivesNothing(t *testing.T) {
	t.Parallel()
	s := mergedState(t)
	set := func(p, raw string) { s.setDoc(p, mergedDocs(t, map[string]string{p: raw})[p]) }
	const stint, contact = "org/actor_periods/apd_b.json", "org/actor_contacts/acn_b.json"
	const trash = `,"deleted_at":"2026-01-05T10:00:00Z"}`
	set(stint, `{"id":"apd_b","actor_id":"act_b","org_role":"admin"`+trash)
	set(contact, `{"id":"acn_b","actor_id":"act_b","value_norm":"bob@old.example"`+trash)
	if s.isAdmin("act_b") {
		t.Error("an admin stint in the trash still makes an admin")
	}
	if got := s.actorOf("bob@old.example"); got != "" {
		t.Errorf("a contact in the trash still names %q", got)
	}
	set(stint, `{"id":"apd_b","actor_id":"act_b","org_role":"admin"}`)
	if !s.isAdmin("act_b") {
		t.Error("a restored admin stint makes no admin")
	}
	live := mergedDocs(t, map[string]string{"a": `{"id":"apd_m","actor_id":"act_m","org_role":"member"}`, "b": `{"id":"apd_m","actor_id":"act_m","org_role":"member"` + trash})
	if why := s.stintRefusal("act_m", false, live["a"], true, live["b"], true); why == "" {
		t.Error("a member's own stint moved to the trash by hand is read")
	}
}
