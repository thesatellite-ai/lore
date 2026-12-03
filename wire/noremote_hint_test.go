package wire

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
)

// TestNoProjectHintNoRemote pins devco D-1069 (issue #256): in a git repo
// with no lore data and no hosted remote, the refusal's hint never sends
// the person to `lore org link`, which is refused there ("this repo has no
// hosted remote"); it names adding a remote or reading a store folder
// with --store. A repo with a hosted remote keeps the org link hint.
func TestNoProjectHintNoRemote(t *testing.T) {
	ctx := context.Background()
	local := t.TempDir()
	gitInitIn(t, local)
	hosted := hostedRepo(t)
	cases := []struct {
		name, top string
		says, not []string
	}{
		{"no remote", local, []string{"lore init sets this repo up", "has no hosted remote", "git remote add origin <url>", "--store <org>/<folder>", "lore store folder list --store <org>", "lore render --store <org>/<folder> --out <file>"}, []string{"lore org link"}},
		{"hosted remote", hosted, []string{"lore org link --org <org> --project <folder>"}, []string{"has no hosted remote"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var e *errs.Error
			if !errors.As(UntouchedError(ctx, c.top), &e) {
				t.Fatal("UntouchedError is not a lore error")
			}
			for _, s := range c.says {
				if !strings.Contains(e.Hint, s) {
					t.Errorf("hint %q lacks %q", e.Hint, s)
				}
			}
			for _, s := range c.not {
				if strings.Contains(e.Hint, s) {
					t.Errorf("hint %q says %q", e.Hint, s)
				}
			}
		})
	}
}

// hostedRepo is a new git repo whose origin is a hosted remote.
func hostedRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitInitIn(t, dir)
	cmd := exec.Command("git", "remote", "add", "origin", "https://example.com/acme/app.git")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v %s", err, out)
	}
	return dir
}
