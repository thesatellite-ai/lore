//go:build stories && !windows

package stories

// WU_setupwins_test.go — story WU, devco D-1071 (finding H-334): an
// explicit --setup wins over the folder it runs in.
//
//	day1: StartTeam (acme, folders ~/code/**), a task in the team store
//	      assigned to the admin; a personal repo outside every setup's
//	      folders, with its own lore project
//	D-1071: inside the personal repo, `task list --setup acme-admin` lists
//	        the org's task as it does from the home folder (never "(no
//	        tasks)"), `--setup acme-admin --store acme` finds the setup's
//	        store (never E_NOT_FOUND "no store named acme"); inside a repo
//	        the setup covers and with no --setup nothing changes; context
//	        reads the setup's stores, a write naming its store goes there
//	        and one naming none is refused naming --to <org>/<folder>

import (
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/tests/journeys"
)

// Names of the setup-wins story (made up).
const (
	wsPersonalSlug = "github.com/ada-home/notes"
	wsTaskTitle    = "ship the pricing page"
	wsOrgTask      = "renew the company domain"
	wsFolder       = "web"
)

func TestStoryWUSetupWins(t *testing.T) {
	t.Parallel()
	s := &Story{World: journeys.NewWorld(t), ID: "WU"}
	store := s.Remote(wStoreSlug)
	app := s.Seed(s.Remote(wAppSlug), func(dir string) { PlainRepo(t, dir) })
	notes := s.Seed(s.Remote(wsPersonalSlug), func(dir string) { PlainRepo(t, dir) })
	m := s.Persona(wAdmin.Name, wAdmin.Email).Laptop()
	journeys.GitHubLogin(t, s.World, m, wAdmin.Login)
	pc := m.Clone(app, "platform")
	m.MoveClone(t, pc, filepath.Join(m.Home, "code", "platform"))
	journeys.StartTeam(t, m, pc.Dir, wSetup, wOrg, store.SSHURL(), wAdmin, []string{wFolders})
	m.Lore(m.Home, "org", "config", "set", "--org", wOrg, "--key", "own", "--add", "github.com/acme-co/*", "--yes").OK(t)
	m.Lore(pc.Dir, "store", "folder", "add", "team", wsFolder).OK(t)
	m.Lore(pc.Dir, "org", "link", "--org", wOrg, "--project", wsFolder, "--own", "--yes").OK(t)
	m.Lore(pc.Dir, "task", "add", "--title", wsTaskTitle, "--assign", "@ada", "--yes").OK(t)
	m.Lore(pc.Dir, "task", "add", "--title", wsOrgTask, "--assign", "@ada", "--to", wOrg+"/org", "--yes").OK(t)
	// a personal repo no setup covers, with a lore project of its own
	nc := m.Clone(notes, "notes")
	m.MoveClone(t, nc, filepath.Join(m.Home, "personal", "notes"))
	m.Lore(nc.Dir, "init", "--non-interactive", "--name=notes").OK(t)
	m.Lore(nc.Dir, "memory", "add", "--body", "notes repo scratch idea", "--yes").OK(t)
	m.Lore(pc.Dir, "rule", "add", "--to", wOrg+"/org", "--body", "every service logs in UTC", "--yes").OK(t)

	s.Step("D-1071/setup-wins-over-an-unrelated-repo", func() {
		for _, cell := range []struct{ name, dir string }{
			{"home folder", m.Home},
			{"personal repo no setup covers", nc.Dir},
			{"repo the setup covers", pc.Dir},
		} {
			m.Lore(cell.dir, "task", "list", "--assignee", "@ada", "--setup", wSetup).OK(t).
				Says(t, wsTaskTitle).Never(t, "(no tasks)")
			m.Lore(cell.dir, "task", "list", "--setup", wSetup, "--store", wOrg).OK(t).
				Says(t, wsTaskTitle).Never(t, "E_NOT_FOUND", "(no tasks)")
			m.Lore(cell.dir, "task", "list", "--setup", wSetup, "--store", wOrg+"/"+wsFolder).OK(t).
				Says(t, wsTaskTitle).Never(t, "E_NOT_FOUND", wsOrgTask)
			m.Lore(cell.dir, "search", "pricing", "--setup", wSetup).OK(t).Says(t, wsTaskTitle)
			m.Lore(cell.dir, "task", "next", "--setup", wSetup).OK(t).Says(t, "tsk_")
			m.Lore(cell.dir, "member", "list", "--setup", wSetup).OK(t).Says(t, "@ada")
		}
		// the personal repo without --setup still reads its own rows
		m.Lore(nc.Dir, "memory", "list").OK(t).Says(t, "notes repo scratch idea")
		m.Lore(nc.Dir, "memory", "list", "--setup", wSetup).OK(t).Never(t, "notes repo scratch idea")
		// context reads the setup's stores there too
		m.Lore(nc.Dir, "context", "--internal", "--setup", wSetup).OK(t).Says(t, "every service logs in UTC")
		// a write naming its store goes there; one naming none is refused
		m.Lore(nc.Dir, "memory", "add", "--body", "pricing copy is final", "--to", wOrg+"/"+wsFolder, "--setup", wSetup, "--yes").OK(t)
		m.Lore(m.Home, "memory", "list", "--store", wOrg+"/"+wsFolder).OK(t).Says(t, "pricing copy is final")
		m.Lore(nc.Dir, "memory", "add", "--body", "notes repo second idea", "--setup", wSetup, "--yes").Refused(t, "--to "+wOrg+"/<folder>")
		m.Lore(nc.Dir, "memory", "list").OK(t).Never(t, "notes repo second idea")
		// no --setup: the repo the setup covers still reads the org
		m.Lore(pc.Dir, "task", "list", "--assignee", "@ada").OK(t).Says(t, wsTaskTitle)
	})
}
