//go:build stories && !windows

package stories

// lifecycle.go — the step library of the lifecycle story (LC, page
// LC-lifecycle.md; generator in LC_lifecycle_test.go). A real repo reaches
// its state through history: lore init before a link, rows written and then
// moved, /.lore/ ignored later, a 0.1.17 project upgraded, a teammate who
// joins before or after the admin's add is sent. Bugs like #271 only showed
// in repos that went through such a history, never in one set up cleanly, so
// the story walks a synthetic repo through generated ORDERS of these steps
// and checks after every step that the main commands still work and no row
// is lost.
//
// A step has two halves: Ready/Apply act on lcModel (pure flags, used to
// generate the orders that respect the steps' dependencies before anything
// runs) and Run does the step for real on an lcWorld, recording every row it
// writes and where it lives. Adding a step for a new bug report's history:
// add it to lcSteps with its Ready, Apply and Run, add it to a set in
// lcSets (or a named order in lcNamed), and give its effect on rows to
// lcWorld (where they live afterwards); the checks pick it up.
//
// Every name, email, url and row text is made up.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/journeys"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"

	_ "modernc.org/sqlite" // the olddb step writes an older lore's lore.db
)

// The lifecycle story's org, folder and people (placeholders).
const (
	lcOrg     = "acme"
	lcOwn     = "github.com/acme-co/*"
	lcFolder  = lcOrg + "/demo-app"
	lcSetup   = "acme"
	lcFolders = "~/code/**"
)

var (
	lcAlice = journeys.Person{Name: "Alice Doe", Email: "alice@acme.example", Login: "alice-gh"}
	lcBob   = journeys.Person{Name: "Bob Roe", Email: "bob@acme.example", Login: "bob-gh"}
)

// lcRowID finds the row id an add printed (task, memory, rule).
var lcRowID = regexp.MustCompile(`\b(tsk|mem|rul)_[0-9a-f]{20,}\b`)

// lcDataPath finds a path under .lore/data in an output.
var lcDataPath = regexp.MustCompile(`\.lore/data/[^\s:,'"()]+`)

// lcModel is what the generator knows of a repo's state: enough to say which
// step may come next. It never runs lore.
type lcModel struct {
	done                                   map[string]bool
	inited, old, upgraded, ignored, linked bool
	repoRows, joined                       bool
	teamStore, bobAdmin                    bool // devco:D-1087
	deadAttach                             bool // devco:D-1101: stores.yaml attaches a folder that is gone
	oldDB                                  bool // devco:D-1120: an old .lore/lore.db is in the checkout
}

func (m lcModel) clone() lcModel {
	c := m
	c.done = make(map[string]bool, len(m.done))
	for k, v := range m.done {
		c.done[k] = v
	}
	return c
}

// writable is true once a write with no --to has a place to land that
// takes it today: the repo's own data (after init or the upgrade) or the
// store folder the repo is linked to.
func (m lcModel) writable() bool {
	return (m.inited || m.upgraded || m.linked) && (!m.old || m.upgraded) && !m.deadAttach
}

// lcStep is one thing that happens in a repo's life.
type lcStep struct {
	Name   string
	Doc    string
	Repeat bool // may come more than once in an order (sync)
	Ready  func(m lcModel) bool
	Apply  func(m *lcModel)
	Run    func(w *lcWorld)
}

// lcSteps is the step library, by name.
var lcSteps = map[string]lcStep{
	"old": {
		Name: "old", Doc: "a lore 0.1.17 project (format 1) committed in the repo, with a tag and its entity_tags links",
		Ready: func(m lcModel) bool { return len(m.done) == 0 },
		Apply: func(m *lcModel) { m.old, m.repoRows = true, true },
		Run:   func(w *lcWorld) { w.old() },
	},
	"migrate": {
		Name: "migrate", Doc: "lore migrate run: the 0.1.17 project to today's format, committed",
		Ready: func(m lcModel) bool { return m.old && !m.upgraded },
		Apply: func(m *lcModel) { m.upgraded = true },
		Run:   func(w *lcWorld) { w.migrate() },
	},
	// devco:D-1101 (H-366): the 0.1.17 repo's stores.yaml attaches another
	// repo's folder store, and that folder is removed (the other repo was
	// migrated or deleted) before this one migrates
	"deadattach": {
		Name: "deadattach", Doc: "the repo's .lore/stores.yaml attaches another repo's folder store as shared, and that folder is removed, committed",
		Ready: func(m lcModel) bool { return m.old && !m.upgraded && !m.done["deadattach"] },
		Apply: func(m *lcModel) { m.deadAttach = true },
		Run:   func(w *lcWorld) { w.deadAttach() },
	},
	"dropattach": {
		Name: "dropattach", Doc: "the step doctor prints for the dead attach: lore store remove --name shared --yes, committed",
		Ready: func(m lcModel) bool { return m.deadAttach && m.upgraded },
		Apply: func(m *lcModel) { m.deadAttach = false },
		Run:   func(w *lcWorld) { w.dropAttach() },
	},
	"init": {
		Name: "init", Doc: "lore init",
		Ready: func(m lcModel) bool { return !m.inited && !m.old },
		Apply: func(m *lcModel) { m.inited = true },
		Run: func(w *lcWorld) {
			w.lore("init").OK(w.t())
			w.st.inited = true
		},
	},
	"rows": {
		Name: "rows", Doc: "a tagged task, a tagged memory, a rule and a note answered --not-a-secret, written with no --to",
		Ready: func(m lcModel) bool { return m.writable() && !m.done["rows"] },
		Apply: func(m *lcModel) {
			if !m.linked {
				m.repoRows = true
			}
		},
		Run: func(w *lcWorld) { w.rows(1) },
	},
	"settings": {
		Name: "settings", Doc: "every settings kind written with no --to (resource kind, field, resource and a resource import, metadata key, variable, secret rule added, edited, turned off and on, a secret allow for a repo file, policy set, unset and set again) and read back",
		Ready: func(m lcModel) bool { return m.linked },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.settings() },
	},
	"rows2": {
		Name: "rows2", Doc: "a second batch of rows, written with no --to",
		Ready: func(m lcModel) bool { return m.writable() && m.done["rows"] },
		Apply: func(m *lcModel) {
			if !m.linked {
				m.repoRows = true
			}
		},
		Run: func(w *lcWorld) { w.rows(2) },
	},
	"ignore": {
		Name: "ignore", Doc: ".gitignore excludes /.lore/ (taken out of the index when committed), committed through the hook",
		Ready: func(m lcModel) bool { return !m.old || m.upgraded },
		Apply: func(m *lcModel) { m.ignored = true },
		Run:   func(w *lcWorld) { w.ignore() },
	},
	// devco:D-1120 (H-382): an older lore's .lore/lore.db left in a repo
	// already on today's format, `lore fix --all --migrate` over it, and the
	// store copies lore 0.1.98's run left behind, repaired by doctor --fix
	"olddb": {
		Name: "olddb", Doc: "an older lore's .lore/lore.db (untracked) in a repo already on today's format: its project, task lists and actors, rows that are in neither .lore/data nor the store",
		Ready: func(m lcModel) bool { return !m.oldDB && (m.inited || m.upgraded || m.linked) },
		Apply: func(m *lcModel) { m.oldDB = true },
		Run:   func(w *lcWorld) { w.oldDB() },
	},
	"fixall": {
		Name: "fixall", Doc: "lore fix --all --migrate with --jobs 1, then --jobs 8: no row file appears in the repo's .lore/data and the repo, already on today's format, is not migrated",
		Ready: func(m lcModel) bool { return m.oldDB }, Repeat: true,
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.fixAll() },
	},
	"strays": {
		Name: "strays", Doc: "copies of the linked folder's rows left untracked in .lore/data (what lore 0.1.98's fix --all --migrate wrote); doctor names them, doctor --fix backs them up with a manifest and removes them; a newer copy and a committed file stay",
		Ready: func(m lcModel) bool { return m.linked && !m.repoRows },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.strays() },
	},
	"link": {
		Name: "link", Doc: "the org store is made and the repo linked to its folder as its default (org link --own --default)",
		Ready: func(m lcModel) bool { return !m.old || m.upgraded },
		Apply: func(m *lcModel) { m.linked = true },
		Run:   func(w *lcWorld) { w.link() },
	},
	"move": {
		Name: "move", Doc: "lore row move --from repo --to the linked folder: every repo row to the store",
		Ready: func(m lcModel) bool { return m.linked && m.repoRows },
		Apply: func(m *lcModel) { m.repoRows = false },
		Run:   func(w *lcWorld) { w.move() },
	},
	"sync": {
		Name: "sync", Doc: "the code repo pushed and lore sync run (what a person does before a break)", Repeat: true,
		Ready: func(m lcModel) bool { return true },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.push() },
	},
	// devco:D-1096: an own repo's landing onto a shared main goes to branch
	// lore/land for a pull request, never straight onto main
	"landpr": {
		Name: "landpr", Doc: "a task done in the unlinked own repo and lore sync run: the landing goes to branch lore/land for a pull request, the shared main does not move",
		Ready: func(m lcModel) bool { return m.inited && !m.linked && !m.old && !m.done["landpr"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.landPR() },
	},
	"join": {
		Name: "join", Doc: "the admin adds Bob (member add) and syncs, then Bob joins on his laptop",
		Ready: func(m lcModel) bool { return m.linked },
		Apply: func(m *lcModel) { m.joined = true },
		Run:   func(w *lcWorld) { w.join(false) },
	},
	"join-early": {
		Name: "join-early", Doc: "#272: Bob imports the org and joins before the admin's member add is sent; refused as not a member yet, then the admin syncs and Bob joins",
		Ready: func(m lcModel) bool { return m.linked },
		Apply: func(m *lcModel) { m.joined = true },
		Run:   func(w *lcWorld) { w.join(true) },
	},
	// devco:D-1087: an org admin reads every store of the org whatever
	// its audience; demoted, they are told once with the fix
	"teamstore": {
		Name: "teamstore", Doc: "Alice keeps a second org store to team @secret (audience team:@secret), writes a note there, then leaves @secret: as an admin she still reads it",
		Ready: func(m lcModel) bool { return m.linked && !m.teamStore },
		Apply: func(m *lcModel) { m.teamStore = true },
		Run:   func(w *lcWorld) { w.teamStore() },
	},
	"promote": {
		Name: "promote", Doc: "Alice makes Bob an admin (member edit --role admin); Bob, not on @secret, reads the team store after his sync",
		Ready: func(m lcModel) bool { return m.joined && m.teamStore && !m.bobAdmin },
		Apply: func(m *lcModel) { m.bobAdmin = true },
		Run:   func(w *lcWorld) { w.promote() },
	},
	// devco:D-1098 (H-362): a store branch rewritten by hand (the old
	// printed filter-repo line) leaves an open layer on the old fork; the
	// admin's `lore store compact --agent-commits` must re-make it, never
	// archive it
	"branch": {
		Name: "branch", Doc: "Alice writes a memory on code branch feat/h362 (an open layer of the linked folder) and syncs it, then switches back to main",
		Ready: func(m lcModel) bool { return m.linked && !m.done["branch"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.branch() },
	},
	"rewrite": {
		Name: "rewrite", Doc: "the store branch is rewritten by hand from the open layer's base on (same trees, new ids) and force-pushed, and Alice's store clone reset to it, as the printed filter-repo line did: the layer's base is off the branch",
		Ready: func(m lcModel) bool { return m.done["branch"] && !m.done["rewrite"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.rewrite() },
	},
	"resign": {
		Name: "resign", Doc: "an older lore's agent-signed commit is on the store branch; the admin's lore store compact --agent-commits dry run and run re-make every layer (none archived) and the branch's memory is still read on feat/h362",
		Ready: func(m lcModel) bool { return m.linked && !m.done["resign"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.resign() },
	},
	// devco:D-1114 (H-378): Bob's rows written through his coding agent
	// by an older lore (its commits signed "<person> via <tool>" with a
	// Lore-Agent trailer), the admin's agent-commits clean-up re-signs
	// them as Bob, and every reader still takes them
	"agentold": {
		Name: "agentold", Doc: "Bob writes a memory and a task through his coding agent (codex) and syncs; an older lore signed those commits as the agent (\"Bob Roe via codex\" <agent.auto/...@lore.invalid>, a Lore-Agent trailer), which the store history keeps",
		Ready: func(m lcModel) bool { return m.joined && !m.done["agentold"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.agentOld() },
	},
	"agentresign": {
		Name: "agentresign", Doc: "the admin runs lore store compact --agent-commits: Bob's agent commits are signed as Bob; lore fix, render and a write work for Alice and for Bob, nothing is held back, and Bob's agent rows are read",
		Ready: func(m lcModel) bool { return m.done["agentold"] && !m.done["agentresign"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.agentResign() },
	},
	// devco:D-1183 (H-444): the admin's second actor, marked left and
	// merged into the first; what is signed with its address afterwards is
	// the admin's on every machine
	"mergedup": {
		Name: "mergedup", Doc: "Alice adds a second actor for her home address, takes it off the roster (no contact row, as older rosters have it) and merges it into her own; a memory committed under the home address afterwards is read by Alice and Bob, nothing is held back",
		Ready: func(m lcModel) bool { return m.joined && !m.done["mergedup"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.mergeDup() },
	},
	// devco:D-1164 (H-425): a git-ignored tool file in one clone only, a
	// tracked one, and no context.targets row: every clone must render the
	// committed .lore/LORE.md the same (check: Bob's render changes nothing)
	"toolfiles": {
		Name: "toolfiles", Doc: "a tracked GEMINI.md, an AGENTS.md git ignores in Alice's clone only, and no context.targets row; lore render, committed",
		Ready: func(m lcModel) bool { return m.writable() && !m.done["toolfiles"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.toolFiles() },
	},
	// devco:D-1167 (H-428): a tool profile in Alice's ~/.lore/config.yaml
	// only, for a tracked MYTOOL.md, and no context.targets row: every
	// clone must render the committed .lore/LORE.md the same (check: Bob's
	// render changes nothing)
	"ownprofile": {
		Name: "ownprofile", Doc: "a tracked GEMINI.md and MYTOOL.md, a profile for MYTOOL.md in Alice's config.yaml only, and no context.targets row; lore render, committed",
		Ready: func(m lcModel) bool { return m.writable() && !m.done["ownprofile"] && !m.done["sharedprofile"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.ownProfile() },
	},
	// devco:D-1168 (H-429): the context.targets row names mytool, which
	// Alice's config.yaml defines as MYTOOL.md and Bob's (when he joins) as
	// TOOLS/AGENT.md: every clone must wire the same tracked files (check:
	// Bob's render changes or adds none)
	"sharedprofile": {
		Name: "sharedprofile", Doc: "a profile mytool in Alice's config.yaml (MYTOOL.md), listed with lore render --add-target mytool, committed; Bob's config.yaml defines mytool as TOOLS/AGENT.md",
		Ready: func(m lcModel) bool { return m.writable() && !m.done["sharedprofile"] && !m.done["ownprofile"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.sharedProfile() },
	},
	// devco:D-1169 (H-430, the reopen of D-1164): the repo's only tool file
	// is a CLAUDE.md git ignores in Alice's clone, with no tracked tool file
	// and no context.targets row: every clone renders the same default,
	// and no render or fix writes or adds a tracked tool file (check: Bob's
	// render and fix change nothing, Alice's add no tool file)
	"claudeonly": {
		Name: "claudeonly", Doc: "only a CLAUDE.md git ignores in Alice's clone, no tracked tool file, no context.targets row; lore render and lore fix, committed",
		Ready: func(m lcModel) bool {
			return m.writable() && !m.done["claudeonly"] && !m.done["foundfiles"] && !m.done["toolfiles"] && !m.done["ownprofile"] && !m.done["sharedprofile"]
		},
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.claudeOnly() },
	},
	// devco:D-1179 (H-440): a set-up repo whose only pointer is in a
	// CLAUDE.md git ignores, with a hand-written tracked AGENTS.md and
	// .cursorrules and no context.targets row: no render or fix wires them,
	// creates .cursor/ or deletes a committed file (check: Bob's render and
	// fix change nothing, Alice's wire nothing)
	"foundfiles": {
		Name: "foundfiles", Doc: "a CLAUDE.md git ignores in Alice's clone, a hand-written tracked AGENTS.md and .cursorrules, no context.targets row; lore render and lore fix, committed",
		Ready: func(m lcModel) bool {
			return m.writable() && !m.done["foundfiles"] && !m.done["claudeonly"] && !m.done["toolfiles"] && !m.done["ownprofile"] && !m.done["sharedprofile"]
		},
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.foundFiles() },
	},
	// devco:D-1180 (H-441): a notes repo with no git remote whose row moves
	// to the person's own store: commits pass, a push after a remote is added
	// is refused, and the kept refusal is approved
	"localnotes": {
		Name: "localnotes", Doc: "the git remote removed, a rule quoted in a file and committed, the rule moved to Alice's personal store and committed (passes); the remote added again: the push is refused, lore leaks allow --from-refusal approves it, the push passes",
		Ready: func(m lcModel) bool { return m.inited && !m.linked && !m.done["localnotes"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.localNotes() },
	},
	// devco:D-1182 (H-443, issue #90): several rows written to the linked
	// folder by one process, from the code repo and from the store's own
	// clone, where the second line failed "git: closed"
	"batchrows": {
		Name: "batchrows", Doc: "lore batch apply of four notes for the linked folder from the code repo, then of six more run in the store's own clone, two of them for a second folder",
		Ready: func(m lcModel) bool { return m.linked && m.writable() && !m.done["batchrows"] },
		Apply: func(m *lcModel) {},
		Run:   func(w *lcWorld) { w.batchRows() },
	},
	"demote": {
		Name: "demote", Doc: "Alice makes Bob a member again; his next sync says once that lore-secret is no longer read, with who to ask and the command",
		Ready: func(m lcModel) bool { return m.bobAdmin },
		Apply: func(m *lcModel) { m.bobAdmin = false },
		Run:   func(w *lcWorld) { w.demote() },
	},
}

// lcSecretNote is the team store's note (devco:D-1087 steps).
const lcSecretNote = "SECRETNOTE the client deploys from the blue cluster"

// lcSets are the step sets the generator orders: every order of a set that
// respects each step's Ready is a lifecycle. A set names the history a kind
// of repo goes through; one with no init starts linked (H-344's shape).
var lcSets = [][]string{
	{"init", "rows", "ignore", "link", "move", "rows2", "sync", "join"},
	{"init", "rows", "ignore", "link", "rows2", "sync", "join-early"},
	{"old", "migrate", "rows", "ignore", "link", "move", "sync", "join"},
	{"ignore", "link", "rows", "init", "rows2", "sync", "join-early"},
}

// lcNamed are the reported histories, by name: each bug report about a
// repo's history adds its order here (and its steps to lcSteps).
var lcNamed = []struct{ Name, Order string }{
	// #271 as the owner asked it: /.lore/ ignored from the start, lore init
	// before the link, tagged rows in the repo, link, move, sync
	{"r271-ignored-init-rows-link-move", "ignore,init,rows,link,move,sync"},
	// #271 reopened, the reporter's script: rows committed in the repo,
	// pushed, link, move, then /.lore/ ignored
	{"r271-reporter-script", "init,rows,sync,link,move,ignore,sync"},
	// #271 with a 0.1.17 project's entity_tags links in the repo
	{"r271-old-format-moved", "old,migrate,link,move,ignore,sync"},
	// #271 first report: linked from the start, /.lore/ ignored, rows in
	// the store
	{"r271-linked-from-start", "ignore,link,rows,sync"},
	// #272: the teammate joins before the admin's member add is sent
	{"r272-join-before-add-sent", "init,link,rows,join-early,rows2"},
	// devco:D-1089: linked by its remote with no lore init and /.lore/ kept
	// in git (its .lore/ holds the stores.yaml store init wrote): the rows
	// step's link add needs the linked folder's project
	{"h352-linked-no-init-commit-link", "link,rows,sync,rows2"},
	// devco:D-1087: admins read every store whatever its audience; a
	// demoted admin is told once, with the fix
	{"d1087-admin-reads-team-store", "init,link,rows,join,teamstore,promote,demote,sync"},
	// devco:D-1091: lore init after the link (the repo keeps the link's id
	// in its _meta.json), then rows: the tag the rows step adds lands in
	// the linked folder under the folder's project, and tag attach must
	// find it there; a plain lore doctor on the way writes no project row
	{"h354-link-init-teammate-rows", "link,init,ignore,sync,join-early,rows,rows2"},
	{"h354-link-teammate-init-rows", "link,ignore,join-early,init,rows,rows2,sync"},
	// H-349: lore init before the link, /.lore/ ignored, rows in the linked
	// folder, then a teammate joins and clones (no _meta.json in his clone)
	{"r349-teammate-ignored-init-link", "init,link,ignore,rows,join,rows2"},
	// devco:D-1090 (H-353): lore store init --name acme in the repo (its
	// stores.yaml attaches acme at the store root), then the link to
	// acme/demo-app: every add with no --to must land in demo-app/, not
	// the store root's _store/
	{"h353-store-init-then-link-rows", "init,link,rows,rows2,sync"},
	// devco:D-1164 (H-425): an ignored AGENTS.md on Alice's machine only, a
	// tracked GEMINI.md, no context.targets row; Bob joins and renders
	{"h425-ignored-tool-file", "init,toolfiles,rows,link,sync,join,rows2,sync"},
	// devco:D-1167 (H-428): a profile of Alice's config.yaml only for a
	// tracked MYTOOL.md, no context.targets row; Bob joins and renders
	{"h428-own-profile", "init,ownprofile,rows,link,sync,join,rows2,sync"},
	// devco:D-1168 (H-429): the row names mytool, defined differently on
	// Alice's and Bob's machines; Bob joins and renders
	{"h429-shared-profile", "init,sharedprofile,rows,link,sync,join,rows2,sync"},
	// devco:D-1169 (H-430): only a CLAUDE.md git ignores on Alice's machine,
	// no tracked tool file, no row; Bob joins, renders and runs lore fix
	{"h430-ignored-claude-only", "init,claudeonly,rows,link,sync,join,rows2,sync"},
	// devco:D-1179 (H-440): an ignored CLAUDE.md, a hand-written tracked
	// AGENTS.md and .cursorrules, no row; Bob joins, renders and runs lore fix
	{"h440-found-tool-files", "init,foundfiles,rows,link,sync,join,rows2,sync"},
	// devco:D-1180 (H-441): a notes repo with no remote, a row moved to the
	// person's own store, a remote added later; then more rows and the link
	{"h441-local-notes-own-store", "init,rows,localnotes,rows2,sync"},
	{"h441-local-notes-then-link", "init,localnotes,rows,link,sync"},
	// devco:D-1182 (H-443, issue #90): batches of rows from the repo and
	// from the store's clone, into a folder with no row yet and one with
	{"h443-batch-rows-new-folder", "init,link,batchrows,rows,sync,join"},
	{"h443-batch-rows-moved-folder", "init,rows,link,move,batchrows,sync"},
	// devco:D-1098 (H-362): an open layer, the store branch rewritten by
	// hand under it, then the agent-commits clean-up
	{"h362-layer-rewrite-resign", "init,link,rows,sync,branch,rewrite,resign,sync"},
	// devco:D-1114 (H-378): rows a teammate wrote through his agent on an
	// older lore (agent-signed commits), re-signed by the admin's
	// agent-commits clean-up: lore fix / render held them back as forged
	{"h378-agent-rows-resign", "init,link,rows,join,agentold,agentresign,sync"},
	// devco:D-1183 (H-444): the admin merges her left duplicate actor, then
	// something is committed under the duplicate's address
	{"h444-admin-merges-duplicate", "init,link,rows,join,mergedup,rows2,sync"},
	// devco:D-1090 (H-355, owner decision 17): every settings kind written
	// with no --to in a linked repo lands in the linked folder and reads
	// back from there: with no lore data of its own, and after lore init
	// (where they wrote the code repo's .lore/data)
	{"h355-linked-no-init-settings", "link,settings,sync"},
	{"h355-init-link-settings", "init,link,settings,rows,sync"},
	// devco:D-1146 (H-355): every settings writer (import, rule edit, off
	// and on, allow --file, policy unset) in a repo that kept notes, was
	// linked and moved them all to the folder before its settings
	{"h355-init-rows-link-move-settings", "init,rows,link,move,settings,sync"},
	// devco:D-1096 (H-360, owner decision 20): an own repo on a shared
	// remote lands through branch lore/land, before and after more rows
	{"h360-own-repo-lands-through-pr", "init,rows,sync,landpr,rows2,sync"},
	// devco:D-1100 (H-364, drawn by seed 20261216): a 0.1.17 project with a
	// tag, migrated, linked, a teammate joins, every row moved, then tagged
	// rows: the tag the move left in the repo kept the repo on its own
	// project, so tag attach missed the tag tag add had just written in
	// the folder; the narrow order without the teammate fails the same way
	{"h364-old-migrate-link-join-move-rows", "old,sync,migrate,link,join,move,rows,ignore"},
	{"h364-old-migrate-link-move-rows", "old,migrate,link,move,rows"},
	// devco:D-1120 (H-382): lore fix --all --migrate wrote a linked repo's
	// old lore.db rows into its .lore/data: a 0.1.17 project migrated,
	// linked, every row moved (.lore/data empty but for _meta.json), then
	// the fix over the old lore.db; and a repo made today, linked, with
	// rows in the store, then the repair of the copies 0.1.98 left
	{"h382-migrated-linked-moved-olddb-fixall", "old,migrate,link,move,olddb,fixall"},
	{"h382-init-link-rows-olddb-fixall-strays", "init,link,rows,sync,olddb,fixall,strays,fixall"},
	// devco:D-1101 (H-366): a 0.1.17 repo whose stores.yaml attaches a
	// removed folder migrates (the dead attach a doctor warning, every
	// read on), then the person drops the attach and writes again
	{"h366-dead-attach-migrate", "old,deadattach,migrate,sync,dropattach,rows,sync"},
}

// lcOrders lists every order of set that respects the steps' dependencies.
func lcOrders(set []string) [][]string {
	var out [][]string
	var walk func(m lcModel, seq []string)
	walk = func(m lcModel, seq []string) {
		if len(seq) == len(set) {
			out = append(out, append([]string(nil), seq...))
			return
		}
		for _, name := range set {
			st := lcSteps[name]
			if m.done[name] || !st.Ready(m) {
				continue
			}
			n := m.clone()
			st.Apply(&n)
			n.done[name] = true
			walk(n, append(seq, name))
		}
	}
	walk(lcModel{done: map[string]bool{}}, nil)
	return out
}

// lcValid says why order cannot run (a step it names is unknown, repeats or
// is not ready when its turn comes), or "" when it can.
func lcValid(order []string) string {
	m := lcModel{done: map[string]bool{}}
	for i, name := range order {
		st, ok := lcSteps[name]
		switch {
		case !ok:
			return fmt.Sprintf("step %d %q is not a lifecycle step (%s)", i+1, name, strings.Join(lcStepNames(), ", "))
		case m.done[name] && !st.Repeat:
			return fmt.Sprintf("step %d %q comes twice", i+1, name)
		case !st.Ready(m):
			return fmt.Sprintf("step %d %q cannot come after %s", i+1, name, strings.Join(order[:i], ","))
		}
		st.Apply(&m)
		m.done[name] = true
	}
	return ""
}

func lcStepNames() []string {
	names := make([]string, 0, len(lcSteps))
	for n := range lcSteps {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// lcRow is one row the lifecycle wrote, and where it must be found.
type lcRow struct {
	ID      string
	InStore bool   // lives in the linked store folder (else the repo's .lore/data)
	Fact    string // a memory's text `lore ask` must find ("" = not asked)
	Query   string // the question that finds Fact
}

// lcState is what the lifecycle did so far, for the checks.
type lcState struct {
	inited, old, upgraded, ignored, linked bool
	bob                                    *journeys.Machine
	bobApp                                 *teamharness.Clone
	rows                                   []*lcRow
	layerRow                               string   // the memory the branch step wrote on lcBranch (D-1098)
	agentRows                              []string // the rows Bob's agent wrote (D-1114)
	approved                               *lcRow   // the note answered --not-a-secret (devco:D-1161)
	toolFiles                              bool     // the toolfiles step ran (devco:D-1164)
	ownProfile                             bool     // the ownprofile step ran (devco:D-1167)
	sharedProfile                          bool     // the sharedprofile step ran (devco:D-1168)
	claudeOnly                             bool     // the claudeonly step ran (devco:D-1169)
	foundFiles                             bool     // the foundfiles step ran (devco:D-1179)
}

// lcBranch is the code branch the branch step writes on (D-1098).
const lcBranch = "feat/h362"

// lcLayerFact is the memory the branch step writes on lcBranch.
const lcLayerFact = "the h362 branch keeps its layer through a history rewrite"

// lcWorld is one lifecycle's world: Alice's laptop with the code repo, the
// org store's remote, and Bob once he joins.
type lcWorld struct {
	s     *Story
	order []string
	alice *journeys.Machine
	store *teamharness.Remote
	appR  *teamharness.Remote
	app   *teamharness.Clone
	st    lcState
}

func lcNew(t *testing.T, order []string) *lcWorld {
	s := New(t, "LC")
	w := &lcWorld{s: s, order: order, store: s.Remote("github.com/acme-co/notes")}
	w.appR = s.Seed(s.Remote("github.com/acme-co/demo-app"), func(dir string) { PlainRepo(t, dir) })
	w.alice = s.Person(lcAlice.Name, lcAlice.Email)
	w.app = w.alice.Clone(w.appR, "demo-app")
	w.alice.MoveClone(t, w.app, filepath.Join(w.alice.Home, "code", "demo-app"))
	return w
}

func (w *lcWorld) t() *testing.T { return w.s.T }

func (w *lcWorld) lore(args ...string) teamharness.Result {
	w.t().Helper()
	return w.alice.LoreIn(w.app, args...)
}

// replay is the line that reruns this lifecycle alone.
func (w *lcWorld) replay() string {
	return "LORE_LIFECYCLE_ORDER=" + strings.Join(w.order, ",") + " go test -tags 'stories journeys' -run '^TestStoryLCLifecycle$' ./tests/stories"
}

// add writes one row with no --to and records where it must live.
func (w *lcWorld) add(args []string, fact, query string) *lcRow {
	t := w.t()
	t.Helper()
	r := w.lore(args...).OK(t)
	id := lcRowID.FindString(r.Out())
	if id == "" {
		t.Fatalf("%s printed no row id:\n%s", strings.Join(args[:2], " "), r.Out())
	}
	row := &lcRow{ID: id, InStore: w.st.linked, Fact: fact, Query: query}
	w.st.rows = append(w.st.rows, row)
	return row
}

// settings writes one row of every settings kind with no --to and reads
// each back (devco:D-1090, owner decision 17): in a linked repo they land
// in the linked folder, never in the code repo's .lore/data (lore init's
// own context.targets policy stays there; the one this step sets is read
// back from the folder).
func (w *lcWorld) settings() {
	t := w.t()
	csv := filepath.Join(t.TempDir(), "hosts.csv")
	writeFile(t, csv, "name,provider\nhub_stag,hetzner\n")
	writeFile(t, filepath.Join(w.app.Dir, "fixtures.env"), "TOKEN=fixture\n")
	w.app.CommitAll("add a fixtures file")
	for _, s := range []struct {
		table string
		args  []string
	}{
		{"kinds", []string{"resource", "kind", "add", "--kind", "host"}},
		{"kind_fields", []string{"resource", "field", "add", "--kind", "host", "--field", "provider", "--type", "text"}},
		{"resources", []string{"resource", "add", "--kind", "host", "--name", "hub_prod", "--set", "provider=hetzner"}},
		{"meta_keys", []string{"meta", "add", "--name", "priority_band", "--type", "text", "--strict", "--values", "urgent,later"}},
		{"vars", []string{"vars", "set", "--name", "api_host", "--value", "api.example.com"}},
		{"secret_rules", []string{"secrets", "rule", "add", "--id", "acme-token", "--regex", "acmetok_[0-9a-z]{24}", "--yes"}},
		{"policies", []string{"policy", "set", "--key", "trash.retention_days", "--value", "365", "--yes"}},
		// devco:D-1146 (H-355): the rest of the settings writers, each with
		// no --to: a resource import, a secret rule changed, turned off and on
		// again, a finding in a repo file allowed, and a policy unset and set
		{"resources", []string{"resource", "import", "--kind", "host", "--file", csv, "--yes"}},
		{"secret_rules", []string{"secrets", "rule", "edit", "--id", "acme-token", "--description", "acme tokens", "--yes"}},
		{"secret_rules", []string{"secrets", "rule", "off", "--id", "acme-token", "--reason", "too noisy for now", "--yes"}},
		{"secret_rules", []string{"secrets", "rule", "on", "--id", "acme-token", "--yes"}},
		{"secret_allows", []string{"secrets", "allow", "--file", "fixtures.env", "--rule", "acme-token", "--match", "acmetok_" + strings.Repeat("a", 24), "--reason", "a test fixture", "--yes"}},
		{"policies", []string{"policy", "unset", "--key", "trash.retention_days", "--yes"}},
		{"policies", []string{"policy", "set", "--key", "trash.retention_days", "--value", "180", "--yes"}},
	} {
		w.lore(s.args...).OK(t)
		if s.table == "policies" {
			continue
		}
		if _, err := os.Stat(filepath.Join(w.app.Dir, ".lore", "data", s.table)); err == nil {
			w.fail(t, "lore "+strings.Join(s.args[:2], " ")+" with no --to wrote the code repo's .lore/data/"+s.table+" in a linked repo; it belongs in "+lcFolder, w.lore("whoami"))
		}
	}
	w.lore("resource", "kinds").OK(t).Says(t, lcFolder)
	w.lore("resource", "list", "--kind", "host").OK(t).Says(t, "hub_prod").Says(t, "hub_stag")
	w.lore("meta", "keys").OK(t).Says(t, "priority_band")
	w.lore("vars", "show", "--id", "api_host").OK(t).Says(t, "in "+lcFolder)
	w.lore("secrets", "rules").OK(t).Says(t, lcFolder).Says(t, "acme tokens")
	w.lore("secrets", "allow", "list").OK(t).Says(t, "file fixtures.env")
	w.lore("policy", "show", "--id", "trash").OK(t).Says(t, "180").Says(t, "folder "+lcFolder)
}

// rows writes batch n: a tag, a task linked to HEAD and a memory with that
// tag, a rule.
func (w *lcWorld) rows(n int) {
	t := w.t()
	topics := []struct{ tag, task, fact, query string }{
		{"checkout", "Fix the checkout page", "the checkout service listens on port 8080", "which port does the checkout service listen on"},
		{"billing", "Rate-limit the billing API", "the billing worker retries a failed invoice every 45 seconds", "how often does the billing worker retry a failed invoice"},
	}
	tp := topics[n-1]
	// a tag as a person adds it: no --to. In a linked repo it goes to the
	// linked folder, as every other add does (devco:D-1085: it wrote the
	// repo, refused E_STORE_READ_ONLY when the repo kept no data of its own).
	r := w.lore("tag", "add", "--name", tp.tag).OK(t)
	if w.st.linked {
		r.Never(t, ".lore/data/tags")
	}
	task := w.add([]string{"task", "add", "--title", tp.task, "--commitment", "accepted", "--body", "lifecycle batch " + fmt.Sprint(n)}, "", "")
	w.lore("tag", "attach", "--on-id", task.ID, "--tag", tp.tag).OK(t)
	// the task linked to the repo's HEAD commit, no --to: it needs the
	// repo's project, which a repo linked by its remote with no lore init
	// takes from its linked folder (devco:D-1089: link add failed E_NOT_FOUND
	// "no lore project" there once .lore/ held stores.yaml)
	w.lore("link", "add", "--entity", task.ID, "--commit", "HEAD").OK(t).Never(t, "no lore project")
	w.lore("commit", "show", "--id", "HEAD").OK(t).Says(t, task.ID)
	w.add([]string{"memory", "add", "--body", tp.fact, "--tag", tp.tag}, tp.fact, tp.query)
	w.add([]string{"rule", "add", "--body", "every " + tp.tag + " change needs a test (batch " + fmt.Sprint(n) + ")"}, "", "")
	if n == 1 {
		// devco:D-1161 (H-422): a note whose key-shaped test value is answered
		// --not-a-secret; its secret_allows rows must live where it lives
		// after every later step (a move took the note and left them behind)
		w.st.approved = w.add([]string{"memory", "add", "--body", "the staging webhook key is " + lcTestKey,
			"--not-a-secret", "--reason", "a made-up fixture", "--yes"}, "", "")
	}
}

// lcTestKey is a key-shaped test value, put together at run time so no
// scanner flags this file.
var lcTestKey = "sk_live_" + strings.ToUpper("4f9a2c7e1b8d3a6f"+"5c0e9b2d7a4f1c8e")

// allowsFollow fails when the approved note lives in the linked folder but
// its allow entries do not (devco:D-1161): a move left them in the repo.
func (w *lcWorld) allowsFollow(tb testing.TB) {
	a := w.st.approved
	if a == nil || !a.InStore {
		return
	}
	if r := w.lore("secrets", "allow", "list", "--store", lcFolder); !strings.Contains(r.Out(), a.ID) {
		w.fail(tb, a.ID+" lives in "+lcFolder+" but its secret allows do not: they stayed where it was written", r)
	}
}

// old lays down a lore 0.1.17 project with a tag on its first task (the
// entity_tags link file 0.1.17 kept for it) and commits it.
func (w *lcWorld) old() {
	t := w.t()
	p := V017Repo(t, w.app.Dir, "demo-app", Shape{"tasks": 3, "memories": 2, "rules": 2, "actors": 1, "projects": 1})
	data := filepath.Join(w.app.Dir, ".lore", "data")
	const stamp = `"created_at":"2025-10-02T09:00:00.000000000Z","updated_at":"2025-10-02T09:00:00.000000000Z"`
	tag, link := v017ID("tag", 1), v017ID("etg", 1)
	writeFile(t, filepath.Join(data, "tags", tag+".json"), `{"_table":"tags","_v":1,`+stamp+`,"id":"`+tag+`","name":"legacy","project_id":"`+p.ID+`"}`+"\n")
	writeFile(t, filepath.Join(data, "entity_tags", link+".json"), `{"_table":"entity_tags","_v":1,`+stamp+`,"entity_id":"`+p.Rows["tasks"][0]+`","entity_table":"tasks","id":"`+link+`","tag_id":"`+tag+`"}`+"\n")
	for _, tb := range []string{"tasks", "memories", "rules"} {
		for _, id := range p.Rows[tb] {
			w.st.rows = append(w.st.rows, &lcRow{ID: id})
		}
	}
	w.st.old = true
	w.app.CommitAll("notes from lore 0.1.17")
}

// lcDeadStore is the folder the deadattach step attaches and removes:
// another repo's in-repo folder store (devco:D-1101).
const lcDeadStore = "code/other-app/.lore/stores"

// deadAttach attaches another repo's folder store as shared in the old
// project's stores.yaml, then removes that folder (the other repo was
// migrated or deleted since), and commits the file.
func (w *lcWorld) deadAttach() {
	t := w.t()
	dir := filepath.Join(w.alice.Home, filepath.FromSlash(lcDeadStore))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(w.app.Dir, ".lore", "stores.yaml"), "stores:\n  - name: shared\n    url: file://"+filepath.ToSlash(dir)+"\n")
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(dir))); err != nil {
		t.Fatal(err)
	}
	w.app.CommitAll("attach the other repo's notes")
}

// dropAttach runs the step doctor names for the dead attach and commits
// the file; doctor has no warning about it afterwards.
func (w *lcWorld) dropAttach() {
	t := w.t()
	w.lore("doctor").Says(t, "store shared is attached by this repo's .lore/stores.yaml").Says(t, "lore store remove --name shared")
	w.lore("store", "remove", "--name", "shared", "--yes").OK(t)
	w.app.CommitAll("drop the dead store attach")
	w.lore("doctor").Never(t, "store shared is attached")
}

// lcStraysLine starts doctor's warning about store rows copied into a
// linked repo's .lore/data (devco:D-1120).
const lcStraysLine = "store rows in a linked repo's .lore/data"

// oldDB leaves an older lore's .lore/lore.db in the checkout (untracked):
// the repo's project with task lists and actors that are in neither
// .lore/data nor the store, as the cache of a repo's reads kept them
// (devco:D-1120, H-382: lore 0.1.98's fix --all --migrate wrote 164 task
// lists and 8 actors from such a file into a linked repo).
func (w *lcWorld) oldDB() {
	t := w.t()
	pid := v017ID("prj", 7)
	if b, ok := w.app.ReadFile(".lore/data/_meta.json"); ok {
		var m struct {
			ProjectID string `json:"project_id"`
		}
		if json.Unmarshal([]byte(b), &m) == nil && m.ProjectID != "" {
			pid = m.ProjectID
		}
	}
	path := filepath.Join(w.app.Dir, ".lore", "lore.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }() // test fixture: a close error shows in the reads after it
	const at = "2025-10-02 09:00:00.000000000 +0000 UTC"
	stmts := []string{
		`CREATE TABLE projects (id TEXT PRIMARY KEY, created_at datetime NOT NULL, updated_at datetime NOT NULL, name TEXT NOT NULL, origin_url TEXT, archived_at datetime, last_active_at datetime NOT NULL)`,
		`CREATE TABLE task_lists (id TEXT PRIMARY KEY, created_at datetime NOT NULL, updated_at datetime NOT NULL, project_id TEXT NOT NULL, title TEXT NOT NULL, body TEXT, status_str TEXT NOT NULL, created_by_actor_id TEXT)`,
		`CREATE TABLE actors (id TEXT PRIMARY KEY, created_at datetime NOT NULL, updated_at datetime NOT NULL, kind TEXT NOT NULL, display_name TEXT NOT NULL, stable_key TEXT)`,
		`INSERT INTO projects VALUES ('` + pid + `', '` + at + `', '` + at + `', 'demo-app', NULL, NULL, '` + at + `')`,
	}
	for i := 1; i <= 2; i++ {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO actors VALUES ('%s', '%s', '%s', 'human', 'Old Teammate %d', 'human:old%d@acme.example')`, v017ID("act", 40+i), at, at, i, i))
	}
	for i := 1; i <= 3; i++ {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO task_lists VALUES ('%s', '%s', '%s', '%s', 'Phase %d planning', 'specs and plans', 'active', '%s')`, v017ID("tlt", 40+i), at, at, pid, i, v017ID("act", 41+i%2)))
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	excl := filepath.Join(w.app.Dir, ".git", "info", "exclude")
	b, _ := os.ReadFile(excl) //nolint:gosec // the test repo's own exclude file
	writeFile(t, excl, string(b)+"/.lore/lore.db\n")
}

// lcDataFiles lists the row files of the repo's .lore/data (slash paths).
func (w *lcWorld) lcDataFiles() []string {
	var out []string
	data := filepath.Join(w.app.Dir, ".lore", "data")
	_ = filepath.WalkDir(data, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "_meta.json" {
			return nil //nolint:nilerr // a folder that is not there holds no row
		}
		rel, _ := filepath.Rel(data, p)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(out)
	return out
}

// fixAll runs lore fix --all --migrate with one job and with eight: no row
// file may appear in .lore/data, and nothing is imported from lore.db
// (devco:D-1120).
func (w *lcWorld) fixAll() {
	t := w.t()
	for _, jobs := range []string{"1", "8"} {
		before := w.lcDataFiles()
		r := w.lore("fix", "--all", "--migrate", "--jobs", jobs)
		// doctor's fixes may remove leftovers (D-736); nothing may appear
		if added := lcAdded(before, w.lcDataFiles()); len(added) > 0 {
			w.fail(t, fmt.Sprintf("lore fix --all --migrate --jobs %s wrote %d row file(s) into this repo's .lore/data (it is on today's format; an old lore.db is no source): %v", jobs, len(added), added), r)
		}
		r.Never(t, "→ .lore/data")
	}
}

// lcAdded is what after has and before has not.
func lcAdded(before, after []string) []string {
	var out []string
	for _, f := range after {
		if !slices.Contains(before, f) {
			out = append(out, f)
		}
	}
	return out
}

// lcStoreRowFile finds the store clone's file of row id on Alice's machine.
func (w *lcWorld) lcStoreRowFile(id string) string {
	var found string
	_ = filepath.WalkDir(filepath.Join(w.alice.Home, ".lore"), func(p string, d os.DirEntry, err error) error {
		if err != nil || found != "" {
			return nil //nolint:nilerr // an unreadable folder holds no row
		}
		if !d.IsDir() && d.Name() == id+".json" && !strings.Contains(p, string(filepath.Separator)+"trash"+string(filepath.Separator)) {
			found = p
		}
		return nil
	})
	return found
}

// strays leaves copies of the linked folder's rows untracked in .lore/data,
// as lore 0.1.98's fix --all --migrate did (devco:D-1120): doctor names
// them, doctor --fix backs them up with a manifest and removes them; a
// copy newer than the store's and a committed copy stay untouched.
func (w *lcWorld) strays() {
	t := w.t()
	var ids []string
	for _, r := range w.st.rows {
		if r.InStore && (strings.HasPrefix(r.ID, "tsk_") || strings.HasPrefix(r.ID, "mem_") || strings.HasPrefix(r.ID, "rul_")) {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) < 3 {
		t.Fatalf("the strays step needs three rows in the store, have %v", ids)
	}
	plant := func(id string) string {
		src := w.lcStoreRowFile(id)
		if src == "" {
			t.Fatalf("no store file of %s on Alice's machine", id)
		}
		b, err := os.ReadFile(src) //nolint:gosec // the test store's row file
		if err != nil {
			t.Fatal(err)
		}
		rel := filepath.Join(".lore", "data", filepath.Base(filepath.Dir(src)), id+".json")
		w.app.WriteFile(filepath.ToSlash(rel), string(b))
		return filepath.ToSlash(rel)
	}
	stray := plant(ids[0])
	newer := plant(ids[1])
	committed := plant(ids[2])
	// the newer copy: an edit made here after the store's (a later stamp
	// and another text); a later stamp alone with the same fields is still
	// a copy
	nb, _ := w.app.ReadFile(newer)
	nb = regexp.MustCompile(`"_hlc": *"[0-9-]+T`).ReplaceAllString(nb, `"_hlc": "2099-01-01T`)
	w.app.WriteFile(newer, regexp.MustCompile(`"body": *"`).ReplaceAllString(nb, `"body": "edited here: `))
	w.app.Git("add", "-f", "--", committed)
	w.app.Git("commit", "-q", "--no-verify", "-m", "a copy committed by hand")
	d := w.lore("doctor")
	d.Says(t, lcStraysLine, "lore doctor --fix", newer[len(".lore/data/"):len(newer)-len(".json")]+" stays in .lore/data")
	d.Never(t, "still holds notes of its own")
	f := w.lore("doctor", "--fix")
	f.Says(t, "removed 1 store row copied from "+lcFolder, "manifest.json")
	if _, ok := w.app.ReadFile(stray); ok {
		w.fail(t, "lore doctor --fix left the store copy "+stray+" in .lore/data", f)
	}
	for _, kept := range []string{newer, committed} {
		if _, ok := w.app.ReadFile(kept); !ok {
			w.fail(t, "lore doctor --fix removed "+kept+", which is newer than the store's copy or committed", f)
		}
	}
	m, err := filepath.Glob(filepath.Join(w.alice.Home, ".lore", "trash", "stray-rows", "*", "manifest.json"))
	if err != nil || len(m) != 1 {
		t.Fatalf("doctor --fix wrote no backup manifest under the lore home: %v %v", m, err)
	}
	mb, _ := os.ReadFile(m[0]) //nolint:gosec // the backup manifest the fix wrote
	if !strings.Contains(string(mb), ids[0]) || strings.Contains(string(mb), ids[1]) {
		t.Fatalf("the manifest must list the removed copy only:\n%s", mb)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(m[0]), filepath.FromSlash(stray))); err != nil {
		t.Fatalf("the backup holds no copy of %s: %v", stray, err)
	}
	w.lore("doctor").Never(t, lcStraysLine)
	// the person's own leftovers: the newer copy and the committed one go
	if err := os.Remove(filepath.Join(w.app.Dir, filepath.FromSlash(newer))); err != nil {
		t.Fatal(err)
	}
	w.app.Git("rm", "-q", "--", committed)
	w.app.Git("commit", "-q", "--no-verify", "-m", "drop the hand copy")
}

func (w *lcWorld) migrate() {
	w.lore("migrate", "run").OK(w.t())
	w.st.upgraded = true
	w.app.CommitAll("lore migrate run")
}

// ignore makes .gitignore exclude /.lore/ and commits through the hook.
func (w *lcWorld) ignore() {
	if w.app.Git("ls-files", ".lore") != "" {
		w.app.Git("rm", "-r", "-q", "--cached", ".lore")
	}
	gi, _ := w.app.ReadFile(".gitignore")
	w.app.WriteFile(".gitignore", gi+"/.lore/\n")
	w.app.CommitAll("keep lore files out of the repo")
	w.st.ignored = true
}

// toolFiles gives the repo a tracked GEMINI.md and Alice's clone an AGENTS.md
// git ignores (taken out of the index when it was committed), with no context.targets row (as in a repo set up before the
// row existed), renders and commits (devco:D-1164).
func (w *lcWorld) toolFiles() {
	t := w.t()
	gi, _ := w.app.ReadFile(".gitignore")
	if gi != "" && !strings.HasSuffix(gi, "\n") {
		gi += "\n"
	}
	w.app.WriteFile(".gitignore", gi+"AGENTS.md\n")
	if w.app.Git("ls-files", "AGENTS.md") != "" { // the init step's fallback AGENTS.md, committed by the check
		w.app.Git("rm", "-q", "--cached", "AGENTS.md")
	}
	w.app.WriteFile("GEMINI.md", "# Agent notes\n\nBuild with make.\n")
	w.app.WriteFile("AGENTS.md", "# my own agent notes\n")
	// devco:D-1174 (owner 2026-12-20): only committed files choose the
	// targets, so the repo's GEMINI.md is staged before the render
	w.app.Git("add", "--", ".gitignore", "GEMINI.md")
	w.lore("policy", "unset", "--key", "context.targets", "--yes").OK(t)
	w.lore("render").OK(t).Says(t, "AGENTS.md is ignored by git, so lore's pointer in it is for this machine only and it does not choose the targets")
	w.app.CommitAll("tool files")
	w.st.toolFiles = true
}

// claudeOnly leaves the repo with one tool file, a CLAUDE.md git ignores in
// Alice's clone (the init step's tracked AGENTS.md removed), and no
// context.targets row, then renders and runs lore fix and commits
// (devco:D-1169): the render is the default (generic) and neither command
// adds or changes a tracked tool file, while Alice's ignored CLAUDE.md gets
// lore's pointer on her machine.
func (w *lcWorld) claudeOnly() {
	t := w.t()
	gi, _ := w.app.ReadFile(".gitignore")
	if gi != "" && !strings.HasSuffix(gi, "\n") {
		gi += "\n"
	}
	w.app.WriteFile(".gitignore", gi+"CLAUDE.md\n")
	for _, f := range []string{"AGENTS.md", "GEMINI.md"} {
		if w.app.Git("ls-files", f) != "" { // the init step's fallback AGENTS.md
			w.app.Git("rm", "-q", f)
		}
	}
	w.app.WriteFile("CLAUDE.md", "# my own agent notes\n")
	w.app.CommitAll("only an ignored CLAUDE.md")
	w.lore("policy", "unset", "--key", "context.targets", "--yes").OK(t)
	w.lore("render").OK(t).Says(t, "CLAUDE.md is ignored by git, so lore's pointer in it is for this machine only", "lore render --add-target claude_code")
	w.lore("fix").OK(t)
	if body, _ := w.app.ReadFile("CLAUDE.md"); !strings.Contains(body, "lore:pointer:start") {
		t.Errorf("Alice's ignored CLAUDE.md has no lore pointer after render and fix:\n%s", body)
	}
	if st := w.app.Git("status", "--porcelain", "--untracked-files=all", "--", "AGENTS.md", "GEMINI.md", ".claude"); strings.TrimSpace(st) != "" {
		t.Errorf("Alice's render or fix wrote a tool file the repo did not ask for:\n%s", st)
	}
	w.app.CommitAll("render")
	w.st.claudeOnly = true
}

// foundFiles leaves the repo with lore's pointer in a CLAUDE.md git ignores
// in Alice's clone only, a hand-written tracked AGENTS.md and .cursorrules
// and no context.targets row, then renders and runs lore fix and commits
// (devco:D-1179): neither wires AGENTS.md or creates .cursor/, and each
// found tool is named with lore render --add-target.
func (w *lcWorld) foundFiles() {
	t := w.t()
	gi, _ := w.app.ReadFile(".gitignore")
	if gi != "" && !strings.HasSuffix(gi, "\n") {
		gi += "\n"
	}
	w.app.WriteFile(".gitignore", gi+"CLAUDE.md\n")
	for _, f := range []string{"CLAUDE.md", "GEMINI.md"} {
		if w.app.Git("ls-files", f) != "" {
			w.app.Git("rm", "-q", "--cached", f)
		}
	}
	w.app.WriteFile("CLAUDE.md", "<!-- lore:pointer:start -->\n@.lore/LORE.md\n<!-- lore:pointer:end -->\n")
	w.app.WriteFile("AGENTS.md", lcHandAgents)
	w.app.WriteFile(".cursorrules", "Prefer small functions.\n")
	w.lore("policy", "unset", "--key", "context.targets", "--yes").OK(t)
	w.app.CommitAll("own tool files; CLAUDE.md is per person")
	w.lore("render").OK(t).Says(t, "found codex files in this repo", "lore render --add-target codex", "found cursor files in this repo")
	w.lore("fix").OK(t)
	if body, _ := w.app.ReadFile("AGENTS.md"); body != lcHandAgents {
		t.Errorf("Alice's render or fix wired the hand-written AGENTS.md:\n%s", body)
	}
	if st := w.app.Git("status", "--porcelain", "--untracked-files=all", "--", ".cursor"); strings.TrimSpace(st) != "" {
		t.Errorf("Alice's render or fix created .cursor/:\n%s", st)
	}
	w.app.CommitAll("render")
	w.st.foundFiles = true
}

// lcHandAgents is the hand-written AGENTS.md of the foundfiles step.
const lcHandAgents = "# How we work\n\nRun make test before every push.\n"

// ownProfile gives Alice's ~/.lore/config.yaml a tool profile mytool for a
// tracked MYTOOL.md that carries lore's pointer (Bob's machine has no such
// profile) next to a tracked GEMINI.md, with no context.targets row,
// renders and commits (devco:D-1167).
func (w *lcWorld) ownProfile() {
	t := w.t()
	lcProfileConfig(t, w.alice, "context:\n  profiles:\n    - name: mytool\n      pointer_file: MYTOOL.md\n      import: read\n      budget: 8000\n")
	w.app.WriteFile("GEMINI.md", "# Agent notes\n\nBuild with make.\n")
	w.app.WriteFile("MYTOOL.md", "# my tool notes\n")
	// devco:D-1174 (owner 2026-12-20): only committed files choose the
	// targets, so the repo's tool files are staged before the renders
	w.app.Git("add", "--", "GEMINI.md", "MYTOOL.md")
	// an earlier render on Alice's machine wired MYTOOL.md; the repo keeps
	// no row (as one set up before the row existed)
	w.lore("render", "--add-target", "mytool").OK(t)
	w.lore("policy", "unset", "--key", "context.targets", "--yes").OK(t)
	w.lore("render").OK(t).Says(t, "mytool (MYTOOL.md) is a tool profile of your own config.yaml", "lore render --add-target mytool")
	w.app.CommitAll("tool files")
	w.st.ownProfile = true
}

// sharedProfile gives Alice's ~/.lore/config.yaml a tool profile mytool for
// MYTOOL.md, lists it with `lore render --add-target mytool` (which saves
// its definition in the repo's context.profiles setting) and commits
// (devco:D-1168); Bob's machine defines mytool differently when he joins
// (bobSharedProfile).
func (w *lcWorld) sharedProfile() {
	t := w.t()
	lcProfileConfig(t, w.alice, lcMyToolAlice)
	w.lore("render", "--add-target", "mytool").OK(t).Says(t, "saved mytool;pointer_file=MYTOOL.md;import=read in context.profiles")
	w.app.CommitAll("tool files")
	w.st.sharedProfile = true
}

// The two machines' definitions of mytool in the sharedprofile step.
const (
	lcMyToolAlice = "context:\n  profiles:\n    - name: mytool\n      pointer_file: MYTOOL.md\n      import: read\n"
	lcMyToolBob   = "context:\n  profiles:\n    - name: mytool\n      pointer_file: TOOLS/AGENT.md\n      import: at\n"
)

// lcProfileConfig adds add (a context: key) to m's ~/.lore/config.yaml,
// once: a config that has add already is left as it is.
func lcProfileConfig(t testing.TB, m *journeys.Machine, add string) {
	t.Helper()
	cfg := filepath.Join(m.Home, ".lore", "config.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if strings.Contains(string(b), add) {
		return
	}
	if strings.HasPrefix(string(b), "context:") || strings.Contains(string(b), "\ncontext:") {
		t.Fatalf("%s already has a context key", cfg)
	}
	if len(b) > 0 && !strings.HasSuffix(string(b), "\n") {
		b = append(b, '\n')
	}
	if err = os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(cfg, append(b, add...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// link makes the org store and links the repo to its folder as its default.
func (w *lcWorld) link() {
	t := w.t()
	w.lore("store", "init", "--name", lcOrg, "--url", w.store.SSHURL(), "--yes").OK(t)
	w.lore("org", "create", "--org", lcOrg, "--store", w.store.SSHURL(), "--own", lcOwn,
		"--key", "human:"+lcAlice.Email, "--name", lcAlice.Name, "--yes").OK(t)
	w.lore("org", "link", "--org", lcOrg, "--project", "demo-app", "--own", "--default", "--yes").OK(t)
	w.st.linked = true
}

// batchRows writes several rows to the linked folder in one process, once
// from the code repo and once from the store's own clone, whose file also
// writes a second folder (devco:D-1182: its first line there closed the
// store the lines before it waited for). Every row is kept like a single
// add's.
func (w *lcWorld) batchRows() {
	t := w.t()
	clones := w.alice.ClonesOfStore(w.store)
	if len(clones) == 0 {
		t.Fatalf("%v: Alice has no clone of the store", w.order)
	}
	const side = lcOrg + "/side_notes"
	w.lore("store", "folder", "add", "--store", lcOrg, "--folder", "side_notes").OK(t)
	file := filepath.Join(t.TempDir(), "rows.jsonl")
	for _, from := range []struct{ dir, name string }{{w.app.Dir, "repo"}, {clones[0], "clone"}} {
		before := w.folderIDs()
		var b strings.Builder
		for i := range 2 {
			fmt.Fprintf(&b, `{"op":"rule add","input":{"to":"%s","body":"batch rule %d written from the %s"}}`+"\n", lcFolder, i, from.name)
			fmt.Fprintf(&b, `{"op":"memory add","input":{"to":"%s","body":"batch note %d written from the %s"}}`+"\n", lcFolder, i, from.name)
			if from.name == "clone" {
				fmt.Fprintf(&b, `{"op":"memory add","input":{"to":"%s","body":"side note %d written from the clone"}}`+"\n", side, i)
			}
		}
		writeFile(t, file, b.String())
		w.alice.Lore(from.dir, "batch", "apply", "--file", file, "--yes").OK(t).Says(t, "applied "+strconv.Itoa(strings.Count(b.String(), "\n"))+" line(s)", lcFolder)
		added := 0
		for _, id := range w.folderIDs() {
			if !slices.Contains(before, id) {
				w.st.rows = append(w.st.rows, &lcRow{ID: id, InStore: true})
				added++
			}
		}
		if added != 4 {
			t.Fatalf("%v: the batch from the %s added %d rows to %s, want 4", w.order, from.name, added, lcFolder)
		}
	}
}

// folderIDs is the ids of the linked folder's rules and memories.
func (w *lcWorld) folderIDs() []string {
	t := w.t()
	var out []string
	for _, noun := range []string{"rule", "memory"} {
		out = append(out, lcRowID.FindAllString(w.lore(noun, "list", "--store", lcFolder, "--json").OK(t).Out(), -1)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// move moves every repo row to the linked folder.
func (w *lcWorld) move() {
	t := w.t()
	w.lore("row", "move", "--from", "repo", "--to", lcFolder, "--yes").OK(t)
	for _, r := range w.st.rows {
		r.InStore = true
	}
	if !w.st.old {
		return
	}
	// devco:D-1100 (H-364): the 0.1.17 tag stays in the repo (a move
	// leaves a place's tags; the moved task took the folder's tag of its
	// name). The repo holds no notes of its own then, doctor never offers
	// a move that would make a second tag of the name, and the tag is
	// found by name for another moved task.
	w.lore("doctor").Never(t, "still holds notes of its own", "lore move --id tag_")
	for _, r := range w.st.rows {
		if strings.HasPrefix(r.ID, "tsk_") && r.ID != w.st.rows[0].ID {
			w.lore("tag", "attach", "--on-id", r.ID, "--tag", "legacy").OK(t)
			break
		}
	}
	w.lore("tag", "list").OK(t).Says(t, "legacy")
}

// push pushes the code repo and runs lore sync.
func (w *lcWorld) push() {
	w.app.Git("push", "-q", "origin", "HEAD:main")
	w.sync(w.t(), w.alice, w.app)
}

// landPR finishes a task in the unlinked own repo and syncs: the landing
// goes to branch lore/land on the shared remote, whose main does not move
// (devco:D-1096).
func (w *lcWorld) landPR() {
	t := w.t()
	w.app.Git("push", "-q", "origin", "HEAD:main")
	id := lcRowID.FindString(w.lore("task", "add", "--title", "lc lands through a pull request", "--body", "lc", "--commitment", "accepted").OK(t).Out())
	if id == "" {
		t.Fatalf("%v: task add printed no id", w.order)
	}
	w.lore("task", "done", "--id", id).OK(t)
	before := w.appR.Rev("refs/heads/main")
	out := w.lore("sync", "run", "--yes").OK(t).Says(t, "went to branch lore/land, not main: main on a shared remote").Never(t, "landed on main").Out()
	if now := w.appR.Rev("refs/heads/main"); now != before {
		t.Fatalf("%v: an own repo's sync pushed to the shared main (%s -> %s):\n%s", w.order, before, now, out)
	}
	if !w.appR.Has("refs/heads/lore/land") {
		t.Fatalf("%v: no lore/land branch on the remote:\n%s", w.order, out)
	}
}

// localNotes is a notes repo's own history (devco:D-1180): no remote, a rule
// a file quotes, the rule moved to the person's own store. No commit there
// is refused, the push that later takes the text out is, and the refusal
// the hook left is approved with one command.
func (w *lcWorld) localNotes() {
	t := w.t()
	const note = "the boat is moored behind the old mill from october until the end of may every year"
	url := strings.TrimSpace(w.app.Git("config", "--get", "remote.origin.url"))
	w.app.Git("push", "-q", "origin", "HEAD:main")
	w.app.Git("remote", "remove", "origin")
	w.lore("store", "init", "--name", "me", "--url", w.s.Remote("github.com/alice-gh/me").SSHURL(), "--yes").OK(t)
	id := lcRowID.FindString(w.lore("rule", "add", "--body", note, "--to", "repo", "--yes").OK(t).Out())
	if id == "" {
		t.Fatalf("%v: rule add printed no id", w.order)
	}
	w.lore("render").OK(t)
	w.app.CommitAll("the boat")
	w.lore("row", "move", "--id", id, "--to", "me", "--yes").OK(t)
	w.lore("render").OK(t)
	w.app.WriteFile("notes/boat.md", "# boat\n\n"+note+"\n")
	w.app.Git("add", "-A")
	if r := w.app.TryGit("commit", "-q", "-m", "the boat moved"); r.Code != 0 {
		w.fail(t, "a commit in a repo with no remote was refused for the person's own notes", r)
	}
	w.app.Git("remote", "add", "origin", url)
	w.app.Git("fetch", "-q", "origin")
	w.app.Git("branch", "-q", "--set-upstream-to=origin/main")
	r := w.app.TryGit("push", "-q", "origin", "HEAD:main")
	if r.Code == 0 {
		w.fail(t, "the push took the person's own notes off the machine unchecked", r)
	}
	r.Says(t, "E_LEAK_BLOCKED", "notes/boat.md:3")
	for i := 0; r.Code != 0; i++ {
		if i == 4 {
			w.fail(t, "the push is still refused after 4 approvals", r)
		}
		w.lore("leaks", "allow", "--from-refusal", "--reason", "my own notes", "--yes").OK(t)
		r = w.app.TryGit("push", "-q", "origin", "HEAD:main")
	}
}

// branch writes a memory on lcBranch: an open layer of the linked folder,
// pushed by lore sync; then back on main (devco:D-1098).
func (w *lcWorld) branch() {
	t := w.t()
	w.app.Git("switch", "-q", "-c", lcBranch)
	r := w.lore("memory", "add", "--body", lcLayerFact).OK(t).Says(t, lcBranch)
	w.st.layerRow = lcRowID.FindString(r.Out())
	if w.st.layerRow == "" {
		t.Fatalf("%v: memory add on %s printed no id:\n%s", w.order, lcBranch, r)
	}
	w.lore("sync").OK(t)
	w.app.Git("switch", "-q", "main")
	if len(w.store.Refs("refs/lore/layer/")) == 0 {
		t.Fatalf("%v: no open layer on the store remote after the branch step's sync", w.order)
	}
}

// lcGit runs git in dir with extra environment and returns its trimmed
// output (the lifecycle's own hand edits of the store remote).
func lcGit(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// rewrite makes the store branch again by hand from the open layer's base
// on (each commit with its tree and dates, another message) and resets
// Alice's store clone to it: the layer's base is no longer on the branch,
// as the filter-repo line an older lore printed left it (devco:D-1098).
func (w *lcWorld) rewrite() {
	t := w.t()
	layers := w.store.Refs("refs/lore/layer/")
	if len(layers) == 0 {
		t.Fatalf("%v: no open layer to rewrite under", w.order)
	}
	base := ""
	for l := range strings.SplitSeq(lcGit(t, w.store.Dir, nil, "log", "--format=%B", layers[0]), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Lore-Layer-Store-Base: "); ok && base == "" {
			base = v
		}
	}
	clones := w.alice.ClonesOfStore(w.store)
	if len(clones) != 1 {
		t.Fatalf("%v: Alice has %d clones of the store, want 1", w.order, len(clones))
	}
	dir := clones[0] // made there (it holds every object) and pushed by path
	line := strings.Fields(lcGit(t, dir, nil, "rev-list", "--first-parent", "--reverse", "HEAD"))
	from := slices.Index(line, base)
	if base == "" || from < 1 {
		t.Fatalf("%v: the layer's base %q is not on the store branch's first-parent line", w.order, base)
	}
	parent := line[from-1]
	for _, id := range line[from:] {
		date := lcGit(t, dir, nil, "log", "-1", "--format=%cI", id)
		parent = lcGit(t, dir, []string{"GIT_AUTHOR_NAME=" + lcAlice.Name, "GIT_AUTHOR_EMAIL=" + lcAlice.Email, "GIT_AUTHOR_DATE=" + date,
			"GIT_COMMITTER_NAME=" + lcAlice.Name, "GIT_COMMITTER_EMAIL=" + lcAlice.Email, "GIT_COMMITTER_DATE=" + date},
			"commit-tree", id+"^{tree}", "-p", parent, "-m", "lore: rewritten by hand")
	}
	lcGit(t, dir, nil, "reset", "-q", "--hard", parent)
	lcGit(t, dir, nil, "push", "-q", "--force", "--no-verify", w.store.Dir, "HEAD:refs/heads/main")
}

// resign puts an older lore's agent-signed commit on the store branch and
// runs the admin's agent-commits clean-up: the dry run names no layer for
// the archive, the run archives none, and the open layer's memory is read
// on its branch after it (devco:D-1098).
func (w *lcWorld) resign() {
	t := w.t()
	tip := w.store.Rev("refs/heads/main")
	agent := lcGit(t, w.store.Dir, []string{"GIT_AUTHOR_NAME=" + lcAlice.Name + " via codex", "GIT_AUTHOR_EMAIL=agent.auto/codex/abc123@lore.invalid",
		"GIT_COMMITTER_NAME=" + lcAlice.Name + " via codex", "GIT_COMMITTER_EMAIL=agent.auto/codex/abc123@lore.invalid"},
		"commit-tree", tip+"^{tree}", "-p", tip, "-m", "lore: memory add")
	w.store.SetRef("refs/heads/main", agent)
	w.lore("sync").OK(t)
	w.lore("org", "config", "set", "--org", lcOrg, "--key", "min_lore_version", "--value", "0.1.93", "--push", "--yes").OK(t)
	w.lore("store", "compact", "--store", lcOrg, "--agent-commits", "--dry-run").OK(t).
		Says(t, "would sign the agent commits of "+lcOrg).Never(t, "would move", "would stay as they are")
	w.lore("store", "compact", "--store", lcOrg, "--agent-commits", "--yes").OK(t).
		Says(t, "signed the agent commits of "+lcOrg).Never(t, "gone (moved to the archive)", "trashed layer", "could not be re-made")
	if gone := w.store.Refs("refs/lore-archive/refs-epoch-"); len(gone) > 0 {
		t.Fatalf("%v: the clean-up moved layers to the archive: %v", w.order, gone)
	}
	if w.st.layerRow == "" {
		return
	}
	if len(w.store.Refs("refs/lore/layer/")) == 0 {
		t.Fatalf("%v: the open layer is gone from the store remote after the clean-up", w.order)
	}
	w.app.Git("switch", "-q", lcBranch)
	w.lore("memory", "show", "--id", w.st.layerRow).OK(t).Says(t, lcLayerFact)
	w.app.Git("switch", "-q", "main")
}

// wireHeldCheck is lore doctor's check of held-back changes
// (wire.DoctorCheckHeldChanges).
const wireHeldCheck = "held_changes"

// lcProjectID finds a row file's project_id.
var lcProjectID = regexp.MustCompile(`"project_id": *"(prj_[0-9a-f]+)"`)

// lcAgentFact is the memory Bob's agent writes (D-1114).
const lcAgentFact = "the h378 agent note: deploys freeze on fridays"

// lcNaturalID is the id lore derives from a natural key (adapters/identity
// Deterministic: the first 16 bytes of its SHA-256 with a UUIDv7's version
// and variant bits): a detected agent's act_ id from its stable key.
func lcNaturalID(prefix, key string) string {
	sum := sha256.Sum256([]byte(key))
	sum[6], sum[8] = sum[6]&0x0f|0x70, sum[8]&0x3f|0x80
	return prefix + "_" + hex.EncodeToString(sum[:16])
}

// agentOld puts on the store branch the commit an older lore (0.1.18)
// pushed when Bob wrote a memory through his coding agent: his detected
// agent's roster row ("Bob Roe via codex", agent:auto/codex/<the first hex
// of his id>, his id as owner) and the memory, both written by the agent,
// signed "Bob Roe via codex" <agent.auto/codex/<hex>@lore.invalid> with a
// Lore-Agent trailer. Today's lore writes such a row as the person, so
// the commit is made by hand, as the store history of a team that used
// 0.1.18 holds it (devco:D-1114). Alice and Bob sync it.
func (w *lcWorld) agentOld() {
	t := w.t()
	bob, app := w.st.bob, w.st.bobApp
	// a member writes notes in the folder of a team they are on
	w.lore("team", "add", "--handle", "@demo-app", "--members", lcBob.Email, "--yes").OK(t)
	w.lore("sync").OK(t)
	w.sync(t, bob, app)
	dir := filepath.Join(t.TempDir(), "agentold")
	lcGit(t, filepath.Dir(dir), nil, "clone", "-q", w.store.Dir, dir)
	bobRow := lcGit(t, dir, nil, "grep", "-l", "human:"+lcBob.Email, "HEAD", "--", "org/actors")
	bobID := strings.TrimSuffix(filepath.Base(bobRow), ".json")
	hexID := strings.TrimPrefix(bobID, "act_")[:6]
	key := "agent:auto/codex/" + hexID
	agent := lcNaturalID("act", key)
	note := lcNaturalID("mem", "lc-h378-note")
	m := lcProjectID.FindStringSubmatch(lcGit(t, dir, nil, "grep", "-h", "project_id", "HEAD", "--", "demo-app/memories"))
	if m == nil {
		t.Fatalf("%v: no memory of demo-app names its project", w.order)
	}
	project := m[1]
	const at = "2026-01-05T10:00:00.000000000Z"
	stamp := func(n int) string { return fmt.Sprintf("2026-01-05T10:00:00.000Z/%04d/%s", n, agent) }
	writeFile(t, filepath.Join(dir, "org", "actors", agent+".json"), `{"_hlc":"`+stamp(0)+`","_table":"actors","_v":2,"active":true,"created_at":"`+at+`","created_by":"`+agent+
		`","display_name":"`+lcBob.Name+` via codex","id":"`+agent+`","kind":"agent","label":"codex","owner_actor_id":"`+bobID+`","stable_key":"`+key+`","status":"active","updated_at":"`+at+`","updated_by":"`+agent+`"}`+"\n")
	writeFile(t, filepath.Join(dir, "demo-app", "memories", note+".json"), `{"_hlc":"`+stamp(1)+`","_table":"memories","_v":2,"body":"`+lcAgentFact+`","created_at":"`+at+
		`","created_by":"`+agent+`","created_by_actor_id":"`+agent+`","id":"`+note+`","project_id":"`+project+`","updated_at":"`+at+`","updated_by":"`+agent+`"}`+"\n")
	lcGit(t, dir, nil, "add", "-A")
	mail := strings.Replace(key, ":", ".", 1) + "@lore.invalid"
	lcGit(t, dir, []string{"GIT_AUTHOR_NAME=" + lcBob.Name + " via codex", "GIT_AUTHOR_EMAIL=" + mail, "GIT_COMMITTER_NAME=" + lcBob.Name + " via codex", "GIT_COMMITTER_EMAIL=" + mail},
		"commit", "-q", "--no-verify", "-m", "lore: memory add\n\nLore-Agent: codex ("+key+")")
	lcGit(t, dir, nil, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/main")
	w.st.agentRows = []string{note}
	w.lore("sync")
	bob.LoreIn(app, "sync")
}

// lcMergedNote is the memory the mergedup step commits by hand.
const lcMergedNote = "the h444 note was signed with the merged address"

// mergeDup makes, removes and merges Alice's second actor, then commits a
// memory signed with that actor's address straight to the store
// (devco:D-1183): both machines read it and hold nothing back.
func (w *lcWorld) mergeDup() {
	t := w.t()
	const home = "alice@home.example"
	bob, app := w.st.bob, w.st.bobApp
	w.lore("member", "add", "--email", home, "--name", lcAlice.Name, "--handle", "alicehome", "--yes").OK(t)
	w.lore("sync").OK(t)
	w.sync(t, bob, app)
	w.lore("member", "remove", "--who", home, "--yes").OK(t)
	w.lore("sync").OK(t)
	dir := filepath.Join(t.TempDir(), "mergedup")
	lcGit(t, filepath.Dir(dir), nil, "clone", "-q", w.store.Dir, dir)
	idOf := func(email string) string {
		return strings.TrimSuffix(filepath.Base(lcGit(t, dir, nil, "grep", "-l", `"stable_key": *"human:`+email, "HEAD", "--", "org/actors")), ".json")
	}
	keep, dup := idOf(lcAlice.Email), idOf(home)
	// a roster from before contacts: the duplicate has no contact row, so
	// only merged_into says whose address it is
	lcGit(t, dir, nil, "rm", "-q", strings.TrimPrefix(lcGit(t, dir, nil, "grep", "-l", dup, "HEAD", "--", "org/actor_contacts"), "HEAD:"))
	lcGit(t, dir, []string{"GIT_AUTHOR_NAME=" + lcAlice.Name, "GIT_AUTHOR_EMAIL=" + lcAlice.Email, "GIT_COMMITTER_NAME=" + lcAlice.Name, "GIT_COMMITTER_EMAIL=" + lcAlice.Email},
		"commit", "-q", "--no-verify", "-m", "no contact row")
	lcGit(t, dir, nil, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/main")
	w.lore("sync").OK(t)
	w.lore("actor", "merge", "--from", dup, "--into", keep, "--store", lcOrg+"/org", "--yes").OK(t)
	w.lore("sync").OK(t)
	lcGit(t, dir, nil, "pull", "-q")
	m := lcProjectID.FindStringSubmatch(lcGit(t, dir, nil, "grep", "-h", "project_id", "HEAD", "--", "demo-app/memories"))
	if m == nil {
		t.Fatalf("%v: no memory of demo-app names its project", w.order)
	}
	note := lcNaturalID("mem", "lc-h444-note")
	const at = "2026-01-05T10:00:00.000000000Z"
	writeFile(t, filepath.Join(dir, "demo-app", "memories", note+".json"), `{"_hlc":"2026-01-05T10:00:00.000Z/0001/`+dup+`","_table":"memories","_v":2,"body":"`+lcMergedNote+`","created_at":"`+at+
		`","created_by":"`+dup+`","created_by_actor_id":"`+dup+`","id":"`+note+`","project_id":"`+m[1]+`","updated_at":"`+at+`","updated_by":"`+dup+`"}`+"\n")
	lcGit(t, dir, nil, "add", "-A")
	lcGit(t, dir, []string{"GIT_AUTHOR_NAME=" + lcAlice.Name, "GIT_AUTHOR_EMAIL=" + home, "GIT_COMMITTER_NAME=" + lcAlice.Name, "GIT_COMMITTER_EMAIL=" + home},
		"commit", "-q", "--no-verify", "-m", "a note from home")
	lcGit(t, dir, nil, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/main")
	for _, who := range []struct {
		m *journeys.Machine
		c *teamharness.Clone
	}{{w.alice, w.app}, {bob, app}} {
		if r := who.m.LoreIn(who.c, "sync"); r.Code != 0 || strings.Contains(r.Out(), "held") || strings.Contains(r.Out(), "marked as left") {
			w.fail(t, "lore sync after the admin merged her duplicate actor holds changes back", r)
		}
		if r := who.m.LoreIn(who.c, "memory", "show", "--id", note); r.Code != 0 || !strings.Contains(r.Out(), lcMergedNote) {
			w.fail(t, "a memory signed with the merged address is not read", r)
		}
	}
}

// agentResign runs the admin's agent-commits clean-up on a history that
// holds Bob's agent's commits, then lore fix, render and a write as Alice
// and as Bob: nothing is held back for "claims to be written by", and
// Bob's agent rows read for both (devco:D-1114).
func (w *lcWorld) agentResign() {
	t := w.t()
	bob, app := w.st.bob, w.st.bobApp
	w.lore("sync").OK(t)
	w.lore("org", "config", "set", "--org", lcOrg, "--key", "min_lore_version", "--value", "0.1.93", "--push", "--yes").OK(t)
	w.lore("store", "compact", "--store", lcOrg, "--agent-commits", "--yes").OK(t).Says(t, "signed the agent commits of "+lcOrg)
	w.sync(t, bob, app)
	for _, who := range []struct {
		m *journeys.Machine
		c *teamharness.Clone
	}{{w.alice, w.app}, {bob, app}} {
		if r := who.m.LoreIn(who.c, "doctor", "--json"); strings.Contains(r.Out(), string(wireHeldCheck)) {
			w.fail(t, "lore doctor names a change held back after the agent-commits clean-up (Bob's agent rows are his own)", r)
		}
		for _, args := range [][]string{{"fix"}, {"render"}, {"memory", "add", "--body", "after the h378 clean-up " + who.m.Persona.Name}} {
			r := who.m.LoreIn(who.c, args...)
			if r.Code != 0 || strings.Contains(r.Out(), "held back") || strings.Contains(r.Out(), "E_POLICY_DENIED") {
				w.fail(t, "lore "+strings.Join(args, " ")+" after the agent-commits clean-up holds back Bob's agent rows", r)
			}
		}
		for _, id := range w.st.agentRows {
			noun := "memory"
			if strings.HasPrefix(id, "tsk_") {
				noun = "task"
			}
			if r := who.m.LoreIn(who.c, noun, "show", "--id", id); r.Code != 0 {
				w.fail(t, "a row Bob's agent wrote is not read after the agent-commits clean-up", r)
			}
		}
	}
}

// join adds Bob to the roster and has him join on his laptop. early: Bob
// imports the org and runs the join step before the admin's add is sent
// (#272): refused as not a member yet, never as one who left.
func (w *lcWorld) join(early bool) {
	t := w.t()
	w.lore("member", "add", "--email", lcBob.Email, "--name", lcBob.Name, "--yes").OK(t)
	bob := w.s.Person(lcBob.Name, lcBob.Email)
	journeys.GitHubLogin(t, w.s.World, bob, lcBob.Login)
	app := bob.Clone(w.appR, "demo-app")
	bob.MoveClone(t, app, filepath.Join(bob.Home, "code", "demo-app"))
	if early {
		bob.LoreIn(app, "org", "import", "--url", w.store.SSHURL(), "--key", "human:"+lcBob.Email, "--name", lcBob.Name, "--yes").OK(t)
		for _, s := range []struct {
			step string
			ans  map[string]any
		}{
			{"kind", map[string]any{"kind": "member", "name": lcSetup}},
			{"identity", map[string]any{"name": lcBob.Name, "email": lcBob.Email}},
			{"github", map[string]any{"github_account": lcBob.Login, "host_alias": "github.com"}},
			{"personal_store", map[string]any{"personal_store": "local"}},
		} {
			b, err := json.Marshal(s.ans)
			if err != nil {
				t.Fatal(err)
			}
			bob.Lore(app.Dir, "setup", "apply", lcSetup, "--step", s.step, "--answers", string(b), "--json").OK(t)
		}
		bob.Lore(app.Dir, "setup", "apply", lcSetup, "--step", "join", "--answers", `{"invite":"`+w.store.SSHURL()+`"}`).
			Refused(t).Says(t, lcBob.Email+" is not a member of "+lcOrg, "lore member add --email "+lcBob.Email+", then lore sync").
			Never(t, "marked as left", "rejoin")
	}
	w.lore("sync").OK(t)
	journeys.Join(t, bob, app.Dir, lcSetup, w.store.SSHURL(), lcBob, []string{lcFolders})
	w.st.bob, w.st.bobApp = bob, app
}

// teamStore adds lore-secret for team @secret, a note in it, and takes
// Alice (an admin) off the team: she must still read it (devco:D-1087).
func (w *lcWorld) teamStore() {
	t := w.t()
	secret := w.s.Remote("github.com/acme-co/lore-secret")
	w.lore("team", "add", "--handle", "@secret", "--members", lcAlice.Email, "--yes").OK(t)
	w.lore("sync").OK(t)
	w.lore("org", "store", "add", "--org", lcOrg, "--url", secret.SSHURL(), "--audience", "team:@secret", "--push", "--yes").OK(t)
	w.lore("store", "folder", "add", secret.SSHURL(), "secret").OK(t)
	w.lore("memory", "add", "--body", lcSecretNote, "--to", "lore-secret/secret", "--yes").OK(t)
	w.lore("team", "member", "remove", "--handle", "@secret", "--members", lcAlice.Email, "--yes").OK(t)
	if r := w.lore("sync"); r.Code != 0 || strings.Contains(r.Out(), "no longer read") {
		w.fail(t, "the admin's sync dropped the team store after she left @secret", r)
	}
	// Alice has no setup here: her org entry, the list every reader of
	// hers works from, must still hold the store
	if cfg, err := os.ReadFile(filepath.Join(w.alice.Home, ".lore", "config.yaml")); err != nil || !strings.Contains(string(cfg), "lore-secret") {
		t.Fatalf("lifecycle %s: an admin not on @secret lost the team store from her org entry (%v):\n%s\nreplay: %s", strings.Join(w.order, ","), err, cfg, w.replay())
	}
}

// promote makes Bob an admin: he reads the team store without being on
// @secret (devco:D-1087).
func (w *lcWorld) promote() {
	t := w.t()
	w.lore("member", "edit", "--who", lcBob.Email, "--role", "admin", "--yes").OK(t)
	w.lore("sync").OK(t)
	w.sync(t, w.st.bob, w.st.bobApp)
	w.sync(t, w.st.bob, w.st.bobApp)
	if r := w.st.bob.LoreIn(w.st.bobApp, "search", "blue cluster", "--everywhere"); !strings.Contains(r.Out(), "SECRETNOTE") {
		w.fail(t, "Bob, made admin, does not read the team store", r)
	}
}

// demote makes Bob a member again: his next sync says once that the
// team store is no longer read, naming the admin and the command that
// puts him on @secret (devco:D-1087), and he no longer reads it.
func (w *lcWorld) demote() {
	t := w.t()
	w.lore("member", "edit", "--who", lcBob.Email, "--role", "member", "--yes").OK(t)
	w.lore("sync").OK(t)
	r := w.sync(t, w.st.bob, w.st.bobApp)
	for _, want := range []string{"lore-secret: no longer read: audience team:@secret", "ask an admin of " + lcOrg + " (" + lcAlice.Email,
		"lore team member add --handle @secret --members " + lcBob.Email + " --yes"} {
		if !strings.Contains(r.Out(), want) {
			w.fail(t, "the demoted admin's sync does not say "+want, r)
		}
	}
	if r := w.st.bob.LoreIn(w.st.bobApp, "search", "blue cluster", "--everywhere"); strings.Contains(r.Out(), "SECRETNOTE") {
		w.fail(t, "Bob, no longer admin and not on @secret, still reads the team store", r)
	}
}

// sync runs lore sync on m in c and checks what it may say in this state.
func (w *lcWorld) sync(tb testing.TB, m *journeys.Machine, c *teamharness.Clone) teamharness.Result {
	tb.Helper()
	r := m.LoreIn(c, "sync")
	if strings.Contains(r.Out(), "E_SYNC_DATA_IGNORED") {
		// a refusal is right only for rows git would lose: an unlinked repo
		// whose own files sit in an ignored .lore/data, named as they are
		if w.st.linked || !w.st.ignored {
			w.fail(tb, "lore sync refused E_SYNC_DATA_IGNORED in a "+w.shape()+" repo", r)
		}
		paths := lcDataPath.FindAllString(r.Out(), -1)
		if len(paths) == 0 {
			w.fail(tb, "lore sync refused E_SYNC_DATA_IGNORED naming no file", r)
		}
		for _, p := range paths {
			if _, err := os.Stat(filepath.Join(c.Dir, p)); err != nil {
				w.fail(tb, "lore sync refused naming "+p+", which does not exist", r)
			}
		}
		return r
	}
	if r.Code != 0 {
		w.fail(tb, fmt.Sprintf("lore sync exited %d in a %s repo", r.Code, w.shape()), r)
	}
	return r
}

// shape says the repo's state in words, for failures.
func (w *lcWorld) shape() string {
	var p []string
	for _, f := range []struct {
		on   bool
		name string
	}{{w.st.inited, "inited"}, {w.st.old, "0.1.17"}, {w.st.upgraded, "migrated"}, {w.st.ignored, "/.lore/ ignored"}, {w.st.linked, "linked"}, {w.st.bob != nil, "with Bob"}} {
		if f.on {
			p = append(p, f.name)
		}
	}
	if len(p) == 0 {
		return "plain"
	}
	return strings.Join(p, ", ")
}

// fail stops the lifecycle with what broke, the order, the step and the
// line that replays it.
func (w *lcWorld) fail(tb testing.TB, what string, r teamharness.Result) {
	tb.Helper()
	tb.Fatalf("lifecycle %s, at %s: %s\n%s\nreplay: %s", strings.Join(w.order, ","), w.s.CurrentStep(), what, r, w.replay())
}

// check is what runs after every step: lore sync, lore doctor, lore ask for
// a fact written earlier, a code commit through the hook, and every row
// written so far readable where it lives (and on the store remote once
// synced). Bob, once he joined, syncs and reads the store's rows too.
func (w *lcWorld) check() {
	t := w.t()
	t.Helper()
	tb := testing.TB(t)
	synced := w.sync(tb, w.alice, w.app)
	if d := w.lore("doctor"); d.Code == 2 {
		w.fail(tb, "lore doctor says broken in a "+w.shape()+" repo", d)
	} else if w.st.linked && strings.Contains(d.Out(), ".lore/data is gitignored") {
		w.fail(tb, "lore doctor warns about ignored lore data in a linked repo", d)
	} else if strings.Contains(d.Out(), "linked_rows_in_store_root") {
		w.fail(tb, "lore doctor finds rows of this repo in the root of the org's store: an add with no --to missed the linked folder (devco:D-1090)", d)
	} else if strings.Contains(d.Out(), lcStraysLine) {
		w.fail(tb, "lore doctor finds store rows in this linked repo's .lore/data: a step copied the store's rows into the repo (devco:D-1120)", d)
	}
	w.rowsReadable(tb, w.alice, w.app, false)
	w.allowsFollow(tb)
	if synced.Code == 0 && w.st.linked {
		for _, r := range w.st.rows {
			if r.InStore && len(w.store.FilesMatching("main", r.ID)) == 0 {
				w.fail(tb, r.ID+" lives in the store but is not on the store remote after lore sync: a teammate never receives it", synced)
			}
		}
	}
	w.ask(tb, w.alice, w.app, false)
	// a code change, committed and pushed through the hooks
	w.app.WriteFile("CHANGES.md", "step "+w.s.CurrentStep()+"\n")
	w.app.Git("add", "-A")
	if c := w.app.TryGit("commit", "-q", "-m", "code change"); c.Code != 0 {
		w.fail(tb, "a code commit was refused (the commit hook) in a "+w.shape()+" repo", c)
	}
	if p := w.app.TryGit("push", "-q", "origin", "HEAD:main"); p.Code != 0 {
		w.fail(tb, "a code push was refused (the pre-push hook) in a "+w.shape()+" repo", p)
	}
	if w.st.bob == nil {
		return
	}
	// Bob keeps up with the code, then syncs and reads what lives in the store
	if p := w.st.bobApp.TryGit("pull", "-q", "--ff-only", "origin", "main"); p.Code != 0 {
		w.fail(tb, "Bob's git pull of the code repo failed", p)
	}
	bob := func(tb testing.TB) {
		w.sync(tb, w.st.bob, w.st.bobApp)
		w.rowsReadable(tb, w.st.bob, w.st.bobApp, true)
		w.ask(tb, w.st.bob, w.st.bobApp, true)
	}
	// devco:D-1086 (H-349): with /.lore/ ignored and the repo linked, Bob's
	// clone finds the link by its remote and reads the linked folder too
	bob(tb)
	if w.st.sharedProfile { // devco:D-1168: Bob's machine defines mytool otherwise
		lcProfileConfig(tb, w.st.bob, lcMyToolBob)
	}
	if w.st.toolFiles || w.st.ownProfile || w.st.sharedProfile || w.st.claudeOnly || w.st.foundFiles {
		w.sameRender(tb)
	}
}

// sameRender is the toolfiles, ownprofile and sharedprofile check
// (devco:D-1164, D-1167, D-1168): Bob's clone has no AGENTS.md (Alice's is
// ignored) and his machine no profile for MYTOOL.md, or one for another
// file, yet his render of the same state is byte for byte Alice's and
// touches or adds no tool file. (A render is
// compared with a fresh one, not with the committed file: the committed
// file may lag the rows, which is not this check's question.)
func (w *lcWorld) sameRender(tb testing.TB) {
	tb.Helper()
	ar := w.lore("render")
	if ar.Code != 0 {
		w.fail(tb, "Alice's lore render failed", ar)
	}
	br := w.st.bob.LoreIn(w.st.bobApp, "render")
	if br.Code != 0 {
		w.fail(tb, "Bob's lore render failed", br)
	}
	// devco:D-1169: Bob's lore fix decides as his render does
	if w.st.claudeOnly || w.st.foundFiles { // devco:D-1179 too
		if fr := w.st.bob.LoreIn(w.st.bobApp, "fix"); fr.Code != 0 {
			w.fail(tb, "Bob's lore fix failed", fr)
		}
	}
	if st := w.st.bobApp.Git("status", "--porcelain", "--untracked-files=all", "--", "GEMINI.md", "AGENTS.md", "CLAUDE.md", "MYTOOL.md", "TOOLS", ".cursor"); strings.TrimSpace(st) != "" {
		w.fail(tb, "Bob's render changed a tracked tool file (the targets depend on a file git ignores in Alice's clone or a profile of her machine):\n"+st+"\n"+w.st.bobApp.Git("diff", "--", "GEMINI.md", "AGENTS.md", "MYTOOL.md"), br)
	}
	a, _ := w.app.ReadFile(".lore/LORE.md")
	b, _ := w.st.bobApp.ReadFile(".lore/LORE.md")
	if a != b {
		w.fail(tb, "Alice's and Bob's renders of the same state differ (the render depends on a file git ignores in Alice's clone or a profile of her machine):\nAlice: "+firstLines(a, 3)+"\nBob: "+firstLines(b, 3), br)
	}
	// Bob only reads: his refreshed render goes, so his next pull is clean
	if changed := strings.Fields(w.st.bobApp.Git("diff", "--name-only")); len(changed) > 0 {
		w.st.bobApp.Git(append([]string{"checkout", "--"}, changed...)...)
	}
}

// firstLines is the first n lines of s (a render's stamp and budget).
func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	return strings.Join(lines[:min(n, len(lines))], "\n")
}

// rowsReadable checks every row is shown, from the place lore says it
// lives: the repo (its .lore/data or the live ref) or the linked store.
// storeOnly: only the store's rows (a teammate cannot read Alice's repo rows
// when .lore/ is out of git).
func (w *lcWorld) rowsReadable(tb testing.TB, m *journeys.Machine, c *teamharness.Clone, storeOnly bool) {
	tb.Helper()
	for _, r := range w.st.rows {
		if storeOnly && !r.InStore {
			continue
		}
		s := m.LoreIn(c, "show", "--id", r.ID, "--json")
		var got struct {
			ID    string `json:"id"`
			Store string `json:"store"`
		}
		if s.Code != 0 || json.Unmarshal([]byte(s.Stdout), &got) != nil || got.ID != r.ID {
			w.fail(tb, r.ID+" written earlier cannot be read on "+m.Name+"\nwhoami there: "+m.LoreIn(c, "whoami").Out(), s)
		}
		// devco:D-1090 (H-353): a store row lives in exactly the linked
		// folder, never the root of the store `lore store init` attached
		// under the org's name (which is "not the repo" too). Where this
		// clone's .lore/stores.yaml attaches that root as acme, the folder
		// is acme/demo-app; in a clone without it (Bob's, /.lore/ out of
		// git) the folder itself is attached as acme.
		want := []string{"repo"}
		if r.InStore {
			want = []string{lcFolder}
			if !lcRootAttached(c.Dir) {
				want = append(want, lcOrg)
			}
		}
		if !slices.Contains(want, got.Store) {
			w.fail(tb, r.ID+" should live in "+strings.Join(want, " or ")+" on "+m.Name+", lore show says store "+got.Store, s)
		}
	}
}

// lcRootAttached reports whether the clone at dir attaches the org's
// store root under the org's bare name (.lore/stores.yaml, written by the
// link step's `lore store init --name acme`), which renames the linked
// folder acme/demo-app there.
func lcRootAttached(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, ".lore", "stores.yaml"))
	return err == nil && strings.Contains(string(b), "name: "+lcOrg+"\n")
}

// ask asks for every fact written earlier and wants its memory back.
func (w *lcWorld) ask(tb testing.TB, m *journeys.Machine, c *teamharness.Clone, storeOnly bool) {
	tb.Helper()
	for _, r := range w.st.rows {
		if r.Fact == "" || (storeOnly && !r.InStore) {
			continue
		}
		a := m.LoreIn(c, "ask", "--query", r.Query)
		if a.Code != 0 || (!strings.Contains(a.Out(), r.ID) && !strings.Contains(a.Out(), r.Fact)) {
			w.fail(tb, "lore ask "+fmt.Sprintf("%q", r.Query)+" on "+m.Name+" does not find "+r.ID+"\nwhoami there: "+m.LoreIn(c, "whoami").Out(), a)
		}
	}
}
