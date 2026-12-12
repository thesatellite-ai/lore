package wire

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/repourl"
)

// TestDroppedTeamStoreSaidOnce (devco D-727): a member taken off a
// store's team loses the store at the refresh that copies lore-org.yaml;
// that was silent. The drop is recorded and the next sync says it once,
// naming the audience, why, the clone left on disk and the command that
// removes it; the sync after says nothing. A store taken out of the file
// altogether, and one the person keeps, are never named.
func TestDroppedTeamStoreSaidOnce(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	const team = "git@git.example.org:acme/vault.git"
	const ops = "git@git.example.org:acme/ops.git"
	const gone = "git@git.example.org:acme/old.git"
	main := orgconf.Store{URL: "git@git.example.org:acme/notes.git", OrgFolder: "org"}
	have := orgconf.Shared{Stores: []orgconf.Store{main, {URL: team, Audience: orgconf.TeamAudience("@vault")}, {URL: ops, Audience: orgconf.AudienceAdmins}, {URL: gone}}}
	full := orgconf.Shared{Stores: []orgconf.Store{main, {URL: team, Audience: orgconf.TeamAudience("@vault")}, {URL: ops, Audience: orgconf.AudienceAdmins}}}
	mine := orgconf.Shared{Stores: []orgconf.Store{main}}

	ds := droppedRestricted("acme", have, mine, full)
	if len(ds) != 2 {
		t.Fatalf("dropped = %+v, want the team and the admins store (not the removed one)", ds)
	}
	// the team store's clone is on disk; the admins store never was cloned
	ds = withDropWho(ds, "human:Mo@Acme.example", []string{"ada@acme.example"})
	cloneDir := dropCloneDir(t, home, ds[0])
	recordDroppedStores(home, ds)
	notes := droppedStoreNotes(home)
	if len(notes) != 2 {
		t.Fatalf("notes = %q", notes)
	}
	for _, want := range []string{"vault: no longer read: audience team:@vault, you are not on it",
		"to read it again, ask an admin of acme (ada@acme.example) to run lore team member add --handle @vault --members mo@acme.example --yes, then run lore sync",
		"the clone at " + cloneDir, "lore store forget --url " + team + " --yes removes it"} {
		if !strings.Contains(notes[0], want) {
			t.Errorf("note %q lacks %q", notes[0], want)
		}
	}
	for _, want := range []string{"ops: no longer read: audience admins, you are not an admin of acme",
		"ask an admin of acme (ada@acme.example) to run lore member edit --who mo@acme.example --role admin --yes, then run lore sync"} {
		if !strings.Contains(notes[1], want) {
			t.Errorf("admins note %q lacks %q", notes[1], want)
		}
	}
	if strings.Contains(notes[1], "the clone at") {
		t.Errorf("a store never cloned names a clone: %q", notes[1])
	}
	if again := droppedStoreNotes(home); len(again) != 0 {
		t.Errorf("said twice: %q", again)
	}
	// D-1087: doctor still names both, with the fix, until each is read
	// again or its clone forgotten
	fs := droppedStoreFindings(home)
	if len(fs) != 2 || !strings.Contains(fs[0].Message, "vault: no longer read") || !strings.Contains(fs[0].Line(), "to run lore team member add --handle @vault --members mo@acme.example --yes") {
		t.Fatalf("doctor findings = %+v", fs)
	}
	if err := os.RemoveAll(cloneDir); err != nil { // lore store forget
		t.Fatal(err)
	}
	if fs := droppedStoreFindings(home); len(fs) != 1 || !strings.Contains(fs[0].Message, "ops: no longer read") {
		t.Errorf("after the clone is forgotten doctor names = %+v; want only the admins store", fs)
	}
	if ds := droppedRestricted("acme", mine, mine, full); len(ds) != 0 {
		t.Errorf("a person who never had the store is told it was dropped: %+v", ds)
	}
}

// TestDroppedStoreReadAgainNotNamed (devco:D-1087): a store dropped and
// then read again (the person put back on the team, or made an admin) is
// back in their org entry: neither sync nor doctor names it any more.
func TestDroppedStoreReadAgainNotNamed(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	const team = "git@git.example.org:acme/vault.git"
	recordDroppedStores(home, withDropWho([]droppedStore{{Org: "acme", URL: team, Audience: "team:@vault"}}, "human:mo@acme.example", nil))
	if fs := droppedStoreFindings(home); len(fs) != 1 || !strings.Contains(fs[0].Message, "ask an admin of acme to run lore team member add") {
		t.Fatalf("doctor findings = %+v", fs)
	}
	cfg := "orgs:\n  - name: acme\n    stores:\n      - url: " + team + "\n        audience: team:@vault\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if fs := droppedStoreFindings(home); len(fs) != 0 {
		t.Errorf("a store read again is still named by doctor: %+v", fs)
	}
	if notes := droppedStoreNotes(home); len(notes) != 0 {
		t.Errorf("a store read again is still named by sync: %q", notes)
	}
}

// dropCloneDir makes the clone folder of d's store under home.
func dropCloneDir(t *testing.T, home string, d droppedStore) string {
	t.Helper()
	norm, err := repourl.NormalizeStore(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := git.CloneDirFor(home, git.Remote{Norm: norm}, d.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
