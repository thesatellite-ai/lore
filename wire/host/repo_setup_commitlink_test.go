package host

// devco:D-1089: `lore link add` and `lore link remove` link a row to a
// commit inside the repo's project; they never name the repo in a store
// folder, so they are not set-up commands. Counted as set-up ones (S-2
// read "link" as the store link), they opened the repo the way lore init
// does, which ignores the store link by the repo's remote once .lore/
// exists: in a repo linked by its remote whose .lore/ held only
// stores.yaml, `lore link add` failed E_NOT_FOUND "this repository has no
// lore project" while every other add there resolved the linked folder's
// project. They must also not install the client repo's leak guard: org
// link does.

import (
	"testing"

	opslink "github.com/thesatellite-ai/lore/ops/link"
	opsorg "github.com/thesatellite-ai/lore/ops/orgcmd"
)

// TestCommitLinkOpsSetNoRepoUp: no commit-link operation is a set-up
// operation or a client-guard installer; org link and unlink still are
// set-up operations.
func TestCommitLinkOpsSetNoRepoUp(t *testing.T) {
	for _, name := range []string{opslink.OpAdd, opslink.OpRemove, opslink.OpList, opslink.OpShow, opslink.OpRemap} {
		if setsUpRepo(name) {
			t.Errorf("%s counts as a set-up command: in a repo linked by its remote whose .lore/ exists its open ignores the link, so it finds no lore project", name)
		}
		if clientGuardOps[name] {
			t.Errorf("%s installs the client repo's leak guard: only org link (and doctor --fix, fix) does", name)
		}
	}
	for _, name := range []string{opsorg.OpLink, opsorg.OpUnlink} {
		if !setsUpRepo(name) {
			t.Errorf("%s no longer sets the repo up", name)
		}
	}
}
