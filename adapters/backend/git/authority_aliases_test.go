package git

import (
	"encoding/json"
	"testing"
)

// TestAdminSetKnowsEarlierEmails (devco:D-1087): an admin whose email
// changed keeps their earlier key in key_aliases (comma separated text,
// as lore writes it). The trusted replay's admin set holds the earlier
// email too, and the actor lookup finds them by it, so a person whose org
// entry still names the earlier email is the same admin: before, only the
// stable key and contacts counted, and an org admin known on a machine by
// an earlier email lost every store kept to a team they are not on.
func TestAdminSetKnowsEarlierEmails(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"org/actors/act_a.json":        `{"id":"act_a","stable_key":"human:alice@acme.example","key_aliases":"human:alice@old.example, human:a.l@older.example"}`,
		"org/actors/act_b.json":        `{"id":"act_b","stable_key":"human:bob@acme.example","key_aliases":["human:bob@old.example"]}`,
		"org/actor_periods/apd_a.json": `{"id":"apd_a","actor_id":"act_a","org_role":"admin"}`,
		"org/actor_periods/apd_b.json": `{"id":"apd_b","actor_id":"act_b","org_role":"member"}`,
	}
	s := &rosterState{docs: map[string]rosterDoc{}}
	for p, raw := range files {
		var d rosterDoc
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		s.docs[p] = d
	}
	set := s.adminSnapshot()
	for email, want := range map[string]bool{"alice@acme.example": true, "alice@old.example": true, "a.l@older.example": true, "bob@acme.example": false, "bob@old.example": false} {
		if set.emails[email] != want {
			t.Errorf("admin set has %s = %v, want %v (set %v)", email, set.emails[email], want, set.emails)
		}
	}
	for email, want := range map[string]string{"alice@old.example": "act_a", "bob@old.example": "act_b", "carol@acme.example": ""} {
		if got := s.actorOf(email); got != want {
			t.Errorf("actorOf(%s) = %q, want %q", email, got, want)
		}
	}
}
