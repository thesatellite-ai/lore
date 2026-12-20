package wire

// storeidentity_refresh_test.go — devco:D-1170 (H-431, follow-up of
// D-1166): after `lore identity set`, a store clone an older lore had
// given a made-up address (the OS user at the host name) kept it; identity
// set and lore fix now rewrite every store clone on the machine whose git
// user is lore's to replace, and keep one the person chose for that store.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
)

// d1170Clone makes a store clone at <home>/stores/<rel> whose origin is
// origin and whose own user.email is email ("" = none); recorded marks it
// as written by lore (.git/lore/identity).
func d1170Clone(t *testing.T, home, rel, origin, email string, recorded bool) string {
	t.Helper()
	dir := filepath.Join(home, gitbackend.StoresDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "init", "-q")
	gitT(t, dir, "remote", "add", "origin", origin)
	if email == "" {
		return dir
	}
	if recorded {
		if err := gitbackend.SetLocalIdentity(context.Background(), dir, gitbackend.Signature{Name: "alice", Email: email}); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	gitT(t, dir, "config", "user.email", email)
	gitT(t, dir, "config", "user.name", "alice")
	return dir
}

// d1170HostEmail is the address git (or an older lore) made up on this
// machine: the OS user at the host name.
func d1170HostEmail(t *testing.T) string {
	t.Helper()
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "alice@laptop.local"
	}
	return "alice@" + host
}

func localEmail(t *testing.T, dir string) string {
	t.Helper()
	v, err := gitbackend.LocalConfig(context.Background(), dir, gitbackend.ConfigUserEmail)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRefreshCloneIdentitiesD1170(t *testing.T) {
	noGlobalGitEmail(t)
	ctx := context.Background()
	home := t.TempDir()
	host := d1170HostEmail(t)
	guessed := d1170Clone(t, home, "alice/notes", "file:///srv/git/alice-notes.git", host, false)
	recorded := d1170Clone(t, home, "alice/old", "file:///srv/git/alice-old.git", host, true)
	mdns := d1170Clone(t, home, "alice/laptop", "file:///srv/git/alice-laptop.git", "alice@laptop.local", false)
	own := d1170Clone(t, home, "alice/side", "file:///srv/git/alice-side.git", "alice@side.example", false)
	blank := d1170Clone(t, home, "alice/blank", "file:///srv/git/alice-blank.git", "", false)
	a := &App{opts: Options{Home: home, RepoDir: gitRepo(t)}}

	// no identity in lore's config: nothing to write, every clone stays
	if lines, err := a.refreshCloneIdentities(ctx, false); err != nil || len(lines) != 0 {
		t.Fatalf("no identity set: wrote %q (err %v), want nothing", lines, err)
	}
	if got := localEmail(t, guessed); got != host {
		t.Fatalf("no identity set: clone email %q changed", got)
	}

	writeConfig(t, home, "identity: {key: \"human:alice@example.com\", name: Alice Example}\n")
	dry, err := a.refreshCloneIdentities(ctx, true)
	if err != nil || len(dry) != 4 {
		t.Fatalf("dry run: %q (err %v), want 4 clones named", dry, err)
	}
	if got := localEmail(t, guessed); got != host {
		t.Fatalf("dry run wrote the clone: %q", got)
	}
	lines, err := a.refreshCloneIdentities(ctx, false)
	if err != nil || len(lines) != 4 {
		t.Fatalf("refresh: %q (err %v), want the made-up, recorded, .local and empty clones written", lines, err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "was "+host) {
		t.Fatalf("lines do not name the address replaced: %q", lines)
	}
	for _, dir := range []string{guessed, recorded, mdns, blank} {
		if got := localEmail(t, dir); got != "alice@example.com" {
			t.Fatalf("%s: user.email = %q, want alice@example.com", filepath.Base(dir), got)
		}
	}
	if got := localEmail(t, own); got != "alice@side.example" {
		t.Fatalf("the person's own email for that store was replaced: %q", got)
	}
	// written once: the next run has nothing to do
	if lines, err := a.refreshCloneIdentities(ctx, false); err != nil || len(lines) != 0 {
		t.Fatalf("second run wrote %q (err %v)", lines, err)
	}
	// lore fix's step says nothing when the clones are current
	if st := a.fixCloneIdentities(ctx, false); st.Result != opsdoctor.ResultCurrent || st.Changed {
		t.Fatalf("fix step on current clones = %+v", st)
	}
}

// TestRefreshCloneIdentitiesFollowsStoreConfigD1170: the config key that
// decides each clone's identity wins: orgs.<org>.identity for an org's
// store, the owning setup's identity for the personal store, whichever
// setup the folder lore runs in uses.
func TestRefreshCloneIdentitiesFollowsStoreConfigD1170(t *testing.T) {
	s := ownerSigner(t)
	ctx := context.Background()
	home := s.opts.Home
	host := d1170HostEmail(t)
	personal := d1170Clone(t, home, "pat/lore-me", ownerPersonalURL, host, false)
	org := d1170Clone(t, home, "acme/hub", ownerOrgURL, host, false)
	a := &App{opts: s.opts}
	if _, err := a.refreshCloneIdentities(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := localEmail(t, personal); got != "pat@home.test" {
		t.Fatalf("personal store clone = %q, want the owning setup's pat@home.test", got)
	}
	if got := localEmail(t, org); got != "pat@acme.test" {
		t.Fatalf("org store clone = %q, want orgs.acme.identity pat@acme.test", got)
	}
}

// TestDoctorFlagsMadeUpCloneEmailD1170: doctor never accepts a made-up
// address as one of the person's emails (an alias identity set kept), and
// with no identity set names it as made up.
func TestDoctorFlagsMadeUpCloneEmailD1170(t *testing.T) {
	noGlobalGitEmail(t)
	host := d1170HostEmail(t)
	want := gitbackend.CloneIdentity{Signature: gitbackend.Signature{Name: "Alice Example", Email: "alice@example.com"}}
	if cloneIdentityMatches("alice", host, want, []string{"alice@example.com", host}, false) {
		t.Fatalf("a made-up %s listed among the person's emails was accepted", host)
	}
	if !cloneIdentityMatches("alice", "alice@side.example", want, []string{"alice@example.com", "alice@side.example"}, false) {
		t.Fatal("the person's own other email was flagged")
	}
	clone := t.TempDir()
	gitT(t, clone, "init", "-q")
	gitT(t, clone, "config", "user.email", host)
	f, ok := noConfiguredIdentity(context.Background(), "me", clone, host)
	if !ok || !strings.Contains(f.Message, "made up from your user and host name") || !strings.Contains(f.Fix, "lore identity set --identity") {
		t.Fatalf("no identity set, made-up clone email: %+v %v", f, ok)
	}
}
