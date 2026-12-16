package wire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestAgentCommitsFindingFollowsTheRoleD1092 is devco:D-1092 (bug hunt
// H-356): old agent-signed commits in an org store's history are the
// admin's to rewrite. The org's admin gets the warning and the one command
// (`lore store compact --agent-commits --dry-run`, never a pasted
// filter-repo line); a member gets a note (not counted, so doctor is not
// DEGRADED for it) saying an admin can clean it up, with no repair. A
// personal store (no org) is its person's: the warning and the command.
// Break-verified: with the old check every one got the filter-repo warning.
func TestAgentCommitsFindingFollowsTheRoleD1092(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	w := newOrgWorld(t)
	ctx := context.Background()
	mira := w.home(t, "mira")
	h := orgHostAt(t, w.repo, mira)
	if _, err := h.Create(ctx, opsorgcmd.CreateIn{Org: "agency", Store: "agency", OrgFolder: "org", Own: []string{"github.com/agency/*"},
		Key: "human:mira@agency.example", Name: "Mira", Handle: "mira"}, true); err != nil {
		t.Fatalf("create: %v", err)
	}
	w.push(t, mira, orgTestStoreURL)
	bob := w.home(t, "bob")
	out := filepath.Join(w.root, "outside")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := orgHostAt(t, out, bob).Import(ctx, opsorgcmd.ImportIn{URL: orgTestImport, Key: "human:bob@agency.example", Name: "Bob Roe", Handle: "bob"}, true); err != nil {
		t.Fatalf("import: %v", err)
	}
	parts := []string{"refs/heads/main (2, e.g. Mira via codex <agent.auto/codex/abc@lore.invalid>)"}

	admin := w.app(t, w.repo, mira).agentCommitsStoreFinding(ctx, "agency", "agency", orgTestStoreURL, t.TempDir(), 2, parts)
	if admin.Level != DoctorWarning || !strings.Contains(admin.Fix, "lore store compact --store agency --agent-commits --dry-run") || strings.Contains(admin.Fix, "filter-repo") {
		t.Fatalf("the admin's finding = %+v, want a warning naming lore store compact --agent-commits", admin)
	}
	member := w.app(t, out, bob).agentCommitsStoreFinding(ctx, "agency", "agency", orgTestStoreURL, t.TempDir(), 2, parts)
	if member.Level != DoctorNote || member.Fix != "" || !strings.Contains(member.Message, adminOnlyLine("agency")) {
		t.Fatalf("the member's finding = %+v, want a note with %q and no fix", member, adminOnlyLine("agency"))
	}
	if doctorLevel(member.Level) == doctorLevel(DoctorWarning) {
		t.Fatal("the member's note counts as a warning")
	}
	personal := w.app(t, out, bob).agentCommitsStoreFinding(ctx, "me", "me", "file:///nowhere/personal.git", t.TempDir(), 2, parts)
	if personal.Level != DoctorWarning || !strings.Contains(personal.Fix, "lore store compact --store me --agent-commits --dry-run") {
		t.Fatalf("a personal store's finding = %+v, want the person's warning and command", personal)
	}
}
