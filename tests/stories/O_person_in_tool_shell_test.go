//go:build stories && !windows

package stories

// O_person_in_tool_shell_test.go — devco:D-1042 (bug hunt H-307, issue
// #226 item 3) on the owner-shaped machine (story O): a person typed a
// person-only command (`lore rule approve`) into the coding tool's own
// shell and lore, rightly, took it for the tool and refused it; the
// refusal only said "ask a person to run it in their own terminal", to the
// person who just had. Now it says the command must be run by a person in
// a terminal outside the tool, names the signal lore saw and prints the
// exact command, and that printed command runs for the person.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/agentdetect"
)

func TestStoryOPersonInToolShell(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})

	toolEnv := []string{"LORE_HUMAN=", "LORE_NO_DETECT=0", "LORE_ACTOR="}
	for _, n := range agentdetect.AllowedNames(nil) {
		toolEnv = append(toolEnv, n+"=") // only the codex marker below
	}
	shell := pc.With(append(toolEnv, "CODEX_THREAD_ID=o-d1042")...)
	org := oOrg + "/org"
	var id string

	s.Step("D-1042/agent-writes-a-rule", func() {
		r := shell.Lore("rule", "add", "--body", "Tag every release from the main branch", "--to", org, "--yes", "--json").OK(t)
		id = regexp.MustCompile(`rul_[0-9a-f]+`).FindString(r.Stdout)
		oCheck(t, "D-1042/rule-id", id != "", "agent rule add printed no rule id: %s", r)
	})

	var printed string
	s.Step("D-1042/person-in-the-tool-shell-is-told-to-run-it-outside", func() {
		r := shell.Lore("rule", "approve", "--id", id).Refused(t, "E_POLICY_DENIED",
			"this command must be run by a person in a terminal outside Codex",
			"lore saw CODEX_THREAD_ID set in the environment",
			"open a separate terminal in the same folder and run: `lore rule approve --id "+id+"`")
		oCheck(t, "D-1042/exit", r.Code == 23, "want exit 23 (E_POLICY_DENIED): %s", r)
		oCheck(t, "D-1042/no-old-hint", !strings.Contains(r.Out(), "ask a person to run"), "the old hint is still printed: %s", r)
		_, rest, _ := strings.Cut(r.Out(), "run: `")
		printed, _, _ = strings.Cut(rest, "`")
	})

	s.Step("D-1042/the-printed-command-runs-in-another-terminal", func() {
		words := strings.Fields(printed)
		oCheck(t, "D-1042/printed", len(words) > 1 && words[0] == "lore", "printed command %q is no lore command", printed)
		ada.LoreIn(pc, words[1:]...).OK(t).Says(t, "approved")
	})
}
