package wire_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/logic/onboard"
	opssetup "github.com/thesatellite-ai/lore/ops/setup"
)

// TestSetupProberPointerFileUntrackedD1174: devco:D-1174. The setup check
// agrees with render: a setup tool's file that git does not track and
// that lacks lore's pointer is left as it is by render, so the row is a
// skip naming the commands that wire it, not a failure whose fix
// (lore render) would change nothing; once the file is committed it is the
// repo's tool and the missing pointer warns as before.
func TestSetupProberPointerFileUntrackedD1174(t *testing.T) {
	ctx := context.Background()
	h := toolsHarness(t, "0.1.18", "")
	seedLoreMeta(t, h.Repo)
	if err := os.WriteFile(filepath.Join(h.Repo, "CLAUDE.md"), []byte("# my notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pr, err := h.App.SetupProber(ctx)
	if err != nil {
		t.Fatal(err)
	}
	me := onboard.SetupEntry{Name: "personal", Kind: onboard.KindSolo, Tools: []string{"claude_code"}}
	probe := func() opssetup.ProbeResult {
		return probeOne(t, pr, opssetup.ProbeRequest{Check: check(onboard.CheckToolsPointerFile, onboard.LevelWarn), Setup: me, Target: "claude_code " + h.Repo})
	}
	if r := probe(); r.Status != onboard.StatusSkip || !strings.Contains(r.Detail, "CLAUDE.md is not committed") || !strings.Contains(r.Detail, "lore render --add-target claude_code") {
		t.Fatalf("untracked CLAUDE.md = %+v, want a skip naming it and the add command", r)
	}
	add := exec.Command("git", "add", "CLAUDE.md")
	add.Dir, add.Env = h.Repo, gitenv.Clean(os.Environ())
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	if r := probe(); r.Status == onboard.StatusSkip || r.Status == onboard.StatusOK || !strings.Contains(r.Detail, "does not import") {
		t.Fatalf("committed CLAUDE.md without the pointer = %+v, want the warning row", r)
	}
}
