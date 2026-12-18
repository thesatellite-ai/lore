package wire

// linkidentity.go — a linked repo's identity lives in the store link, not
// in rows of its .lore/data (devco D-736, owner item 29: a linked repo's
// .lore/data holds no rows).
//
//	repo linked to <org>/<folder> (`lore org link`), with its own .lore/
//	  Project()       no project row in the repo ─▶ the linked folder's
//	                  project (the folder is the project; its rows live
//	                  there), never "run lore init"
//	  EnsureIdentity  no repos row in the repo ─▶ _meta.json alone (repo
//	                  id, confirmed addresses); no repos row is written
//	                  back (opsinfra.RepoLinkIdentity)
//	  _meta.json      kept: the store's link names the repo by its
//	                  project_id (orgcfg link records), its repo_id stamps
//	                  every row the repo writes, and its format marker says
//	                  the folder is lore's
//	  doctor --fix    removes the project, repos and actor rows once the
//	                  folder is open (hostbase_doctor_linkrows.go)
//
// An unlinked repo keeps its project and repos rows as before.

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	opsinfra "github.com/thesatellite-ai/lore/ops/infra"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// RepoIdentityInLink implements opsinfra.RepoLinkIdentity: the checkout
// (with lore files of its own) is linked to a store folder, so its repo
// identity is _meta.json and the link, never a repos row.
func (a *App) RepoIdentityInLink(ctx context.Context) bool {
	return a.ownLinkedTop(ctx) != ""
}

var _ opsinfra.RepoLinkIdentity = (*App)(nil)

// ownLinkedTop is the git top of the repo this command runs in when it
// has lore files of its own and an org link names a store folder for it;
// "" otherwise (an unlinked repo, a store checkout, a repo linked by its
// remote with no lore files, which never had identity rows).
func (a *App) ownLinkedTop(ctx context.Context) string {
	dir := a.opts.RepoDir
	if dir == "" || inStore(dir) {
		return ""
	}
	if a.opts.RepoLinkedByRemote != nil && a.opts.RepoLinkedByRemote(ctx) != "" {
		return ""
	}
	return a.repoLinkedTop(ctx)
}

// ownProjectAt reports whether the checkout at top holds a project id of
// its own (.lore/data/_meta.json), the test orgcfg's Situation decides
// LinkedByRemote by. Why (devco D-750): open used "a .lore/ with anything
// in it" instead, so a repo whose .lore/ held only the stores.yaml that
// `lore store init` writes, then linked by `lore org link --own`, was
// neither linked by its remote (it had a .lore/) nor an own linked repo
// (ownLinkedTop: the link names it by its remote), and every write failed
// "this repository has no lore project" while whoami showed the link.
// One test on both sides keeps the two cases each other's complement.
func ownProjectAt(top string) bool {
	return orgcfg.ProjectID(top) != ""
}

// linkedRepoProject is Project() of a linked repo whose .lore/data holds
// no project row (D-736): the project of the folder its link names. ok is
// false when the repo is not linked. A linked folder this command has not
// opened is E_STORE_UNREACHABLE naming the link, never "run lore init".
func (a *App) linkedRepoProject(ctx context.Context, eng *engine.Engine) (ids.ID[ids.Project], bool, error) {
	top := a.ownLinkedTop(ctx)
	if top == "" {
		return ids.ID[ids.Project]{}, false, nil
	}
	name := a.linkedFolderTarget(ctx, top)
	src, open := a.linkedFolderSource(ctx, eng, name)
	if !open {
		return ids.ID[ids.Project]{}, true, errs.New(errs.StoreUnreachable, "wire: this repo is linked to "+name+", which holds its project, and that folder is not attached here").
			WithHint("run `lore sync` to fetch the store; `lore whoami` shows the link")
	}
	st, err := a.state(ctx)
	if err != nil {
		return ids.ID[ids.Project]{}, true, err
	}
	pid, err := a.folderProject(ctx, st, src)
	return pid, true, err
}

// ownLinkedFolderProject is Project() of an own repo linked to a store
// folder whose .lore/data still holds a project row (`lore init` before or
// after `lore org link`): the linked folder's project, the one its rows
// carry. ok is false in an unlinked repo, a client repo (F14 keeps some
// kinds in the repo there, under the repo's own project), a command that
// names the repo itself (--to repo, --store repo), a repo whose
// .lore/data still holds notes of its own (they carry the repo's id; doctor's
// D-729 warning moves them to the folder with one command, and this rule
// applies from then on), and when the folder is not open here or has no
// project id yet (the repo's own row answers then, as before).
//
// Why (devco:D-1091, hunt H-354): such a repo writes every row with no --to
// into the linked folder (D-723, D-729), where the engine gives it the
// folder's project (placeFolderProject, D-718), while Project() answered
// the repo's own row. `lore tag add` then wrote the tag under the folder's
// project and `lore tag attach` looked it up under the repo's and answered
// "not found in project"; every read that filters by this project missed
// the rows the repo had just written, and a teammate's clone that keeps
// .lore/ out of git (linked by its remote: linkedFolderProject) named the
// folder's project, so two clones of one repo disagreed. The repo's own id
// stays its name in the link (_meta.json, D-736); the folder is the project.
func (a *App) ownLinkedFolderProject(ctx context.Context, eng *engine.Engine) (ids.ID[ids.Project], bool, error) {
	top := a.ownLinkedTop(ctx)
	if top == "" {
		return ids.ID[ids.Project]{}, false, nil
	}
	if orgcfg.HoldsNotes(top, isLeftoverNote) {
		return ids.ID[ids.Project]{}, false, nil
	}
	if a.mayBeClientRepo(ctx) {
		return ids.ID[ids.Project]{}, false, nil
	}
	if named, _ := ctx.Value(repoTargetKey{}).(bool); named {
		return ids.ID[ids.Project]{}, false, nil // --to repo / --store repo: the repo's own rows, under its own project
	}
	src, open := a.linkedFolderSource(ctx, eng, a.linkedFolderTarget(ctx, top))
	if !open {
		return ids.ID[ids.Project]{}, false, nil
	}
	st, err := a.state(ctx)
	if err != nil {
		return ids.ID[ids.Project]{}, false, nil
	}
	if pid, perr := folderProjectIDOf(ctx, st, src); perr != nil || pid.IsZero() {
		return ids.ID[ids.Project]{}, false, nil
	}
	pid, err := a.folderProject(ctx, st, src)
	return pid, true, err
}

// repoTargetKey marks a command that names the repo store itself as its
// target (`--to repo`, `--store repo`; prepareTarget): its rows are the
// repo's own, under the repo's own project row, never the linked
// folder's (ownLinkedFolderProject).
type repoTargetKey struct{}

// mayBeClientRepo reports whether this repo is, or may be, a client repo
// of its org (Options.ClientRepo, and repoIsClient: the class the open
// gives the repo store, where no hook or an error counts as client, fail
// closed): F14 keeps some kinds in a client repo under its own project,
// and F15 refuses a client row that points at an internal folder's
// project, so its project is never the linked folder's by default.
func (a *App) mayBeClientRepo(ctx context.Context) bool {
	if c := a.clientRepo(ctx); c.Org != "" || c.Unlisted != "" {
		return true
	}
	client, _ := repoIsClient(ctx, a.opts)
	return client
}

// LinkedFolderStore is the store a linked repo's own settings go to
// (D-736, the D-729 class): the attached store folder its org link names,
// so a setting such as context.targets that `lore init` or `lore render
// --add-target` saves never adds a row to the repo's .lore/data. ok is
// false in an unlinked repo, and when the folder is not open here (the
// caller keeps today's repo write then).
func (a *App) LinkedFolderStore(ctx context.Context) (store.Source, bool) {
	top := a.ownLinkedTop(ctx)
	if top == "" {
		return "", false
	}
	eng, err := a.Engine(ctx)
	if err != nil {
		return "", false
	}
	return a.linkedFolderSource(ctx, eng, a.linkedFolderTarget(ctx, top))
}

// LinkedFolderProject implements repohome.LinkedProjecter: the project of
// the store folder this repo's org link names (that folder's _meta.json
// id, the one engine.placeFolderProject gives every row written there).
// ok is false in an unlinked repo and when the folder is not open here.
// It only reads: no project row is made. Why (devco D-911, issue #134): a
// repo with its own project row linked to a folder writes its rows with
// the folder's project, so "a row of this project" (--supersedes) must
// count that project too.
func (a *App) LinkedFolderProject(ctx context.Context) (ids.ID[ids.Project], bool) {
	src, ok := a.LinkedFolderStore(ctx)
	if !ok {
		return ids.ID[ids.Project]{}, false
	}
	st, err := a.state(ctx)
	if err != nil {
		return ids.ID[ids.Project]{}, false
	}
	pid, err := folderProjectIDOf(ctx, st, src)
	if err != nil || pid.IsZero() {
		return ids.ID[ids.Project]{}, false
	}
	return pid, true
}

// RepoHomeStore is the store a write that names "this repo" with no --to
// goes to (devco D-736, the secrets-allow class): the repo store in an
// unlinked repo, the attached store folder its org link names in a linked
// own repo whose .lore/data holds no project row (after lore doctor
// --fix; the condition Project() uses), and in a repo with no lore files
// that a link names by its remote (a client repo, remoteLinkedHome).
// linked says which. A linked folder this command has not opened is
// E_STORE_UNREACHABLE naming the link: the write is refused, never put
// back into the repo. It satisfies the optional repoHomer upgrade of
// ops/settings and ops/scope structurally.
func (a *App) RepoHomeStore(ctx context.Context) (src store.Source, linked bool, err error) {
	if src, linked, err = a.remoteLinkedHome(ctx); linked {
		return src, linked, err
	}
	top := a.ownLinkedTop(ctx)
	if top == "" {
		return store.SourceRepo, false, nil
	}
	eng, err := a.hookRowsEngine(ctx) // eng.List reads the row files
	if err != nil {
		return "", true, err
	}
	// As Project() (linkedRepoProject): only a linked repo with no project
	// row of its own has moved its home to the folder; one that still holds
	// its rows keeps its repo-level settings where they are.
	prj, err := eng.List(ctx, store.SourceRepo, schema.TableProjects)
	if err != nil {
		return "", false, err
	}
	for _, r := range prj {
		if !r.Deleted {
			return store.SourceRepo, false, nil
		}
	}
	name := a.linkedFolderTarget(ctx, top)
	src, open := a.linkedFolderSource(ctx, eng, name)
	if !open {
		return "", true, errs.New(errs.StoreUnreachable, "this repo is linked to "+name+", which holds its settings, and that folder is not attached here").
			WithHint("run `lore sync` to fetch the store; `lore whoami` shows the link")
	}
	return src, true, nil
}

// remoteLinkedHome is RepoHomeStore of a repo with no lore files that a
// store link names by its remote (`lore org link` in a client repo: the
// state's linkedByRemote): the store folder the link names, the same one
// Project() answers with (linkedFolderProject). linked is false for any
// other repo. Why (issue #126, devco D-912): RepoHomeStore knew only an own
// linked repo, so in a client repo `lore secrets allow --file` (the "not a
// secret?" line a refused commit prints) wrote into the repo store, a
// client-class store, pointing at the folder's project (F15 refused it),
// and the commit check never read the folder's allows either. A folder not
// attached here is E_STORE_UNREACHABLE, never a write into the repo.
// It reads only what the open settles (linkedByRemote, repoTop, byName),
// so a commit check asks it through the row-only open (hookRowsState):
// through the full open, the cold first check in a client repo filled
// the SQLite row cache of every attached store for the secret allows'
// home (devco:D-1142: 2.2 s of a 2.6 s check on 16,000 row files).
func (a *App) remoteLinkedHome(ctx context.Context) (store.Source, bool, error) {
	st, err := a.hookRowsState(ctx)
	if err != nil || st.linkedByRemote == "" {
		return "", false, nil
	}
	src, ok := orgAliases(ctx, a.opts, st.repoTop)[attach.ReservedTeam]
	if !ok || st.byName[src] == nil {
		return "", true, errs.New(errs.StoreUnreachable, "this repo is linked to a store folder by its remote ("+st.linkedByRemote+"), which holds its settings, and that folder is not attached here").
			WithHint("run `lore sync` to fetch the store; `lore whoami` shows the link")
	}
	return src, true, nil
}

// RepoScopeRows is the scopes rows of this checkout as written: the repo
// store's, plus the linked folder's in a linked repo (devco D-736:
// `--scope dir:<path>` writes its scopes row to RepoHomeStore). A linked
// folder not open here adds nothing. Callers filter by repo_id.
func (a *App) RepoScopeRows(ctx context.Context) ([]row.Row, error) {
	rows, err := a.List(ctx, store.SourceRepo, schema.TableScopes)
	if err != nil {
		return nil, err
	}
	if home, linked, herr := a.RepoHomeStore(ctx); herr == nil && linked {
		more, lerr := a.List(ctx, home, schema.TableScopes)
		if lerr == nil {
			rows = append(rows, more...)
		}
	}
	return rows, nil
}

// linkedIdentityHolder is the engine's IdentityHolder (armEngine): in a
// linked own repo whose home moved to its folder (RepoHomeStore), the
// repo's own repos id (_meta.json repo_id) is held by that folder, since
// the store link names the repo and doctor --fix removed its repos row
// (devco D-736). So `--scope dir:<path>` writes its scopes row (repo_id →
// that id) in the folder, and `--scope repo` stamps the id, without a
// repos row being made again anywhere. Any other ref: ok false.
func (a *App) linkedIdentityHolder(ctx context.Context, table row.Table, id ids.AnyID) (store.Source, bool) {
	if table != schema.TableRepos {
		return "", false
	}
	rid, known := a.RepoIdentity(ctx)
	if !known || rid != id.String() {
		return "", false
	}
	home, linked, err := a.RepoHomeStore(ctx)
	if err != nil || !linked {
		return "", false
	}
	return home, true
}

var _ engine.IdentityHolder = (*App)(nil).linkedIdentityHolder

// linkedOwnRepo answers `--repo <ref>` for this checkout when it is a
// linked repo whose home moved to its folder (no repos row anywhere,
// devco D-736): its _meta.json repo_id or one of its aliases, or the
// mount name its repos row had (the checkout folder's name, lower case,
// as ops/infra mountFor gave it). ok false otherwise; the caller keeps
// its "no repo" answer.
func (a *App) linkedOwnRepo(ctx context.Context, ref string) (ids.ID[ids.Repo], bool) {
	top, err := a.knownRepoTop(ctx)
	if err != nil || top == "" {
		return ids.ID[ids.Repo]{}, false
	}
	m, _, err := rowfs.ReadRepoMeta(top)
	if err != nil || m.RepoID == "" {
		return ids.ID[ids.Repo]{}, false
	}
	hit := ref == m.RepoID || slices.Contains(m.Aliases, ref) || ref == strings.ToLower(filepath.Base(top))
	if !hit {
		return ids.ID[ids.Repo]{}, false
	}
	if _, linked, herr := a.RepoHomeStore(ctx); herr != nil || !linked {
		return ids.ID[ids.Repo]{}, false
	}
	id, err := ids.Parse[ids.Repo](m.RepoID)
	return id, err == nil
}
