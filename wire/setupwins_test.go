package wire

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/op"
	opssetup "github.com/thesatellite-ai/lore/ops/setup"
)

// setupWinsHome is a machine with an admin setup of acme (its folders
// ~/code/acme/**, its org store), a member setup of beta (~/code/beta/**)
// and a solo default setup with no org store.
const setupWinsHome = `orgs:
  - name: acme
    identity: {key: "human:ada@acme.example"}
    own: ["github.com/acme-co/*"]
    stores:
      - url: git@github.com:acme-co/lore-team.git
        org_folder: org
  - name: beta
    identity: {key: "human:ada@beta.example"}
    stores:
      - url: git@github.com:beta-co/lore-team.git
        org_folder: org
setups:
  - name: personal
    kind: solo
    default: true
    personal_store: none
  - name: acme-admin
    kind: admin
    org: acme
    folders: [~/code/acme/**]
    personal_store: none
  - name: beta-member
    kind: member
    org: beta
    folders: [~/code/beta/**]
    personal_store: none
`

// gitRepoAt makes dir (and its parents) a fresh git repository.
func gitRepoAt(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	cmd.Env = gitenv.Clean(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	return dir
}

// TestSetupWinsOverRepoD1071: an explicit --setup wins over a git repo it
// does not cover (devco:D-1071, finding H-334: inside a personal repo
// `task list --setup acme` read the repo's project and attachments and
// printed "(no tasks)"), and nothing changes in a repo the setup covers,
// without --setup, outside a repo, or for a setup with no org store.
func TestSetupWinsOverRepoD1071(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home) // the setups' ~ folders
	t.Setenv(opssetup.EnvSetup, "")
	lore := writeSetupsConfig(t, setupWinsHome)
	personal := gitRepoAt(t, filepath.Join(home, "personal", "notes"))
	covered := gitRepoAt(t, filepath.Join(home, "code", "acme", "web"))
	beta := gitRepoAt(t, filepath.Join(home, "code", "beta", "api"))
	plain := filepath.Join(home, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, dir, setup string
		want             bool
	}{
		{"personal repo no setup covers, --setup acme-admin", personal, "acme-admin", true},
		{"another setup's repo, --setup acme-admin", beta, "acme-admin", true},
		{"repo acme-admin covers, --setup acme-admin", covered, "acme-admin", false},
		{"personal repo, no --setup", personal, "", false},
		{"plain folder, --setup acme-admin", plain, "acme-admin", false},
		{"personal repo, --setup personal (solo, no org store)", personal, "personal", false},
		{"repo acme-admin covers, --setup personal (solo: the repo's org store is not the setup's)", covered, "personal", false},
	} {
		// the binary's options: the org resolution reads config.yaml and
		// the setup hint, as `lore` does
		opts := StandaloneOptions(c.dir, lore, c.dir, "test")
		opts.FlagActor = testEmail
		a, err := New(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close() })
		ctx := background()
		if c.setup != "" {
			ctx = op.WithSetup(ctx, c.setup)
		}
		if got := a.setupWinsOverRepo(ctx); got != c.want {
			t.Errorf("%s: setupWinsOverRepo = %v, want %v", c.name, got, c.want)
		}
	}
}
