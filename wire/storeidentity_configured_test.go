package wire

// storeidentity_configured_test.go — devco:D-1166 (H-427): a store
// clone's git user comes from the identity set in lore's config, never
// from the git identity of the repo lore runs in (`lore fix` in two repos
// flipped the personal store's user.email between them) and never from
// the OS user at the host name (a repo with no email wrote alice@<host>).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
)

// identityRepo is a git repo whose own user.email is email ("" = none).
func identityRepo(t *testing.T, email string) string {
	t.Helper()
	dir := gitRepo(t)
	if email != "" {
		gitT(t, dir, "config", "user.email", email)
	}
	return dir
}

// noGlobalGitEmail makes git read no global or system identity and the OS
// user alice, the owner's machine shape: git (and the old chain) would
// make up alice@<host>.
func noGlobalGitEmail(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("USER", "alice")
	t.Setenv("LORE_ACTOR", "")
	t.Setenv("LORE_NO_DETECT", "1")
}

const d1166Remote = "file:///srv/git/alice-notes.git"

func TestStoreCloneIdentityNeverFromTheRepoD1166(t *testing.T) {
	noGlobalGitEmail(t)
	ctx := context.Background()
	home := t.TempDir()
	repos := map[string]string{
		"alice@example.com": identityRepo(t, "alice@example.com"),
		"bob@example.com":   identityRepo(t, "bob@example.com"),
		"no email":          identityRepo(t, ""),
	}
	host, _ := os.Hostname()
	for what, dir := range repos {
		s := storeSigner{opts: Options{Home: home, RepoDir: dir}}
		if id := s.cloneIdentity(ctx, d1166Remote); !id.IsZero() {
			t.Fatalf("repo with %s, no identity in lore's config: clone identity = %+v, want none (never the repo's git or user@host)", what, id)
		}
		sig := s.fallback(ctx)
		if sig.Email != "" {
			t.Fatalf("repo with %s: store commit fallback = %+v, want none (git.DefaultAuthor)", what, sig)
		}
		if host != "" && strings.Contains(sig.Email, "@"+host) {
			t.Fatalf("a host-made address signs: %+v", sig)
		}
	}
	// an identity set in lore's config: the same in every repo
	writeConfig(t, home, "identity: {key: \"human:alice@example.com\", name: Alice Example}\n")
	for what, dir := range repos {
		s := storeSigner{opts: Options{Home: home, RepoDir: dir}}
		id := s.cloneIdentity(ctx, d1166Remote)
		if id.Name != "Alice Example" || id.Email != "alice@example.com" {
			t.Fatalf("repo with %s: clone identity = %+v, want the configured Alice Example <alice@example.com>", what, id)
		}
	}
}

// TestStoreCloneIdentityStaysAcrossReposD1166 walks the reporter's steps
// on a real clone: the clone rule run from each repo in turn never
// rewrites the email, and a configured identity is written once.
func TestStoreCloneIdentityStaysAcrossReposD1166(t *testing.T) {
	noGlobalGitEmail(t)
	ctx := context.Background()
	home := t.TempDir()
	clone := t.TempDir()
	gitT(t, clone, "init", "-q")
	// the state an older lore left: the email of the repo it ran in, recorded as lore's
	if err := gitbackend.SetLocalIdentity(ctx, clone, gitbackend.Signature{Name: "Alice Example", Email: "alice@example.com"}); err != nil {
		t.Fatal(err)
	}
	emailOf := func() string {
		v, err := gitbackend.LocalConfig(ctx, clone, gitbackend.ConfigUserEmail)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, email := range []string{"bob@example.com", "", "alice@example.com", "bob@example.com"} {
		s := storeSigner{opts: Options{Home: home, RepoDir: identityRepo(t, email)}}
		if id, set, err := gitbackend.EnsureCloneIdentity(ctx, clone, s.cloneIdentity(ctx, d1166Remote)); err != nil || set {
			t.Fatalf("run from a repo with %q: wrote %+v (err %v), want nothing", email, id, err)
		}
		if got := emailOf(); got != "alice@example.com" {
			t.Fatalf("run from a repo with %q: clone user.email = %q, flipped", email, got)
		}
	}
	writeConfig(t, home, "identity: {key: \"human:alice@work.example\", name: Alice Example}\n")
	for i, email := range []string{"bob@example.com", "", "alice@example.com"} {
		s := storeSigner{opts: Options{Home: home, RepoDir: identityRepo(t, email)}}
		_, set, err := gitbackend.EnsureCloneIdentity(ctx, clone, s.cloneIdentity(ctx, d1166Remote))
		if err != nil || set != (i == 0) {
			t.Fatalf("run %d: set = %v (err %v), want the configured change written once", i, set, err)
		}
		if got := emailOf(); got != "alice@work.example" {
			t.Fatalf("run %d: clone user.email = %q, want alice@work.example", i, got)
		}
	}
}

// TestDoctorNamesNoConfiguredIdentityD1166: doctor says why a clone has no
// git user of its own and how to give it one, and stays quiet when git's
// own identity is the person's.
func TestDoctorNamesNoConfiguredIdentityD1166(t *testing.T) {
	noGlobalGitEmail(t)
	ctx := context.Background()
	clone := t.TempDir()
	gitT(t, clone, "init", "-q")
	f, ok := noConfiguredIdentity(ctx, "me", clone, "")
	if !ok || !strings.Contains(f.Message, "no identity is set in lore's config") || !strings.Contains(f.Fix, "lore identity set --identity") {
		t.Fatalf("no email at all: %+v %v", f, ok)
	}
	if err := gitbackend.SetLocalIdentity(ctx, clone, gitbackend.Signature{Name: "Alice Example", Email: "bob@example.com"}); err != nil {
		t.Fatal(err)
	}
	if f, ok := noConfiguredIdentity(ctx, "me", clone, "bob@example.com"); !ok || !strings.Contains(f.Message, "older lore") {
		t.Fatalf("an older lore's email: %+v %v", f, ok)
	}
	gitT(t, clone, "config", "user.email", "alice@example.com") // the person's own, by hand
	if f, ok := noConfiguredIdentity(ctx, "me", clone, "alice@example.com"); ok {
		t.Fatalf("the person's own email is flagged: %+v", f)
	}
}
