package git

import (
	"encoding/json"
	"testing"
)

// dupEmailState is a roster where two actors name alice@acme.example: a
// duplicate marked left (act_a, path first, the email as an earlier key)
// and the live admin (act_z), plus a live member (act_m) and a left actor
// whose email a live member holds only as a contact (act_r / act_s).
func dupEmailState(t *testing.T) *rosterState {
	t.Helper()
	files := map[string]string{
		"org/actors/act_a.json":         `{"id":"act_a","stable_key":"human:alice@home.example","key_aliases":"human:alice@acme.example","status":"left"}`,
		"org/actors/act_m.json":         `{"id":"act_m","stable_key":"human:bob@acme.example"}`,
		"org/actors/act_r.json":         `{"id":"act_r","stable_key":"human:ruth@acme.example","status":"left"}`,
		"org/actors/act_s.json":         `{"id":"act_s","stable_key":"human:ruth.s@acme.example"}`,
		"org/actors/act_z.json":         `{"id":"act_z","stable_key":"human:alice@acme.example"}`,
		"org/actor_contacts/acn_s.json": `{"id":"acn_s","actor_id":"act_s","value_norm":"ruth@acme.example"}`,
		"org/actor_periods/apd_m.json":  `{"id":"apd_m","actor_id":"act_m","org_role":"member"}`,
		"org/actor_periods/apd_s.json":  `{"id":"apd_s","actor_id":"act_s","org_role":"member"}`,
		"org/actor_periods/apd_z.json":  `{"id":"apd_z","actor_id":"act_z","org_role":"admin"}`,
	}
	s := newRosterState()
	for p, raw := range files {
		var d rosterDoc
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		s.docs[p] = d
	}
	return s
}

// TestActorOfPrefersLiveAdmin (devco:D-1165, bug hunt H-426): an email
// several actors name resolves to the live admin among them, else to one
// not marked left; before, the first row in path order won, so an admin
// whose left duplicate sorted first was judged as that duplicate.
func TestActorOfPrefersLiveAdmin(t *testing.T) {
	t.Parallel()
	s := dupEmailState(t)
	for email, want := range map[string]string{
		"alice@acme.example": "act_z", // the live admin, not the left duplicate that sorts first
		"alice@home.example": "act_a", // only the duplicate names it
		"bob@acme.example":   "act_m",
		"ruth@acme.example":  "act_s", // live by contact before left by key
		"carol@acme.example": "",
	} {
		if got := s.actorOf(email); got != want {
			t.Errorf("actorOf(%s) = %q, want %q", email, got, want)
		}
	}
}

// TestAdminMergesOwnDuplicate (devco:D-1165): the admin's commit that
// merges their left duplicate into themselves (the duplicate's row
// changed, a contact moved, a stint written) is accepted; the same commit
// by a member is still refused.
func TestAdminMergesOwnDuplicate(t *testing.T) {
	t.Parallel()
	s := dupEmailState(t)
	blobs := map[string]string{
		"b_dup":  `{"id":"act_a","stable_key":"human:alice@home.example","key_aliases":"human:alice@acme.example","status":"left","merged_into":"act_z"}`,
		"b_cont": `{"id":"acn_new","actor_id":"act_z","value_norm":"alice@home.example"}`,
	}
	docOf := func(blob string) (rosterDoc, bool) {
		raw, ok := blobs[blob]
		if !ok {
			return rosterDoc{}, false
		}
		var d rosterDoc
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			return rosterDoc{}, false
		}
		return d, true
	}
	changes := []fileChange{
		{path: "org/actors/act_a.json", oldBlob: "b_old", newBlob: "b_dup"},
		{path: "org/actor_contacts/acn_new.json", oldBlob: "0000000", newBlob: "b_cont"},
	}
	merge := replayCommit{id: "c1", author: "alice@acme.example", changes: changes}
	if why := s.refusal(merge, docOf); why != "" {
		t.Errorf("the admin's merge of their own duplicate is refused: %s", why)
	}
	if got := s.authorActor(merge, docOf); got != "act_z" {
		t.Errorf("the merge's author is %q, want the live admin act_z", got)
	}
	byMember := replayCommit{id: "c2", author: "bob@acme.example", changes: changes}
	if why := s.refusal(byMember, docOf); why == "" {
		t.Error("a member's merge of someone else's actors is accepted, want it refused")
	}
}
