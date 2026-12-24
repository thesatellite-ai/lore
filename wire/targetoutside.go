package wire

// targetoutside.go — a write that names its store (`--to <store>` or
// `--to <store>/<folder>`) run outside any git work tree, or in a git repo
// lore is not set up in (no .lore/, F-15), e.g. an admin's
// `lore rule add --to acme/org …` from the home folder or a fresh clone.
//
//	App.run ─▶ write, not inside a work tree or a store checkout, `to` set
//	        ─▶ outsideTarget: the org's stores, then `me`, then an org
//	           store by short name (baseStore), plus the folder
//	        ─▶ openStoreOnlyOn: the App on that one store, no repo store
//	        ─▶ engine Run; the folder gets its project row
//
// Why: the target names a store folder, so the write needs no repo, as
// `lore member add`, `lore team add` and `lore store folder add` need none.
// Before it the full open failed on the missing repo with "run git init
// here first", which in the home folder would turn ~ into a repository.
// A write with no `to` (or `--to repo`) keeps needing a repo.

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/op"
	contextop "github.com/thesatellite-ai/lore/ops/context"
	opsinfra "github.com/thesatellite-ai/lore/ops/infra"
	opslive "github.com/thesatellite-ai/lore/ops/live"
	opsmigrate "github.com/thesatellite-ai/lore/ops/migrate"
	opsrender "github.com/thesatellite-ai/lore/ops/render"
	opssetup "github.com/thesatellite-ai/lore/ops/setup"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
	"github.com/thesatellite-ai/lore/store"
)

// readStoreField is the input field a read names its store with
// (`--store <store>[/<folder>]`, alias `--to`): the read's form of the
// write's `to` (engine.InputTarget).
const readStoreField = "store"

// projectField is the input field naming a project by prj_ id or folder
// name (`repo add --project …`): outside a repo it names the org-store
// folder whose project it is.
const projectField = "project"

// runOutsideRepo runs e on a store-only App when the folder is no git work
// tree (or, for a write, a repo with no .lore/) and the command names its
// store; handled is false when the command takes the usual path (inside a
// repo, a store checkout, a write with no target).
//
// One resolution for reads and writes (devco D-421, D-422): the store is
// `to`, else the read's `store`, else the org-store folder `--project`
// names; a read (and the roster's actor merge) naming none reads the
// setup's default store, the org store holding this folder's org roster.
func (a *App) runOutsideRepo(ctx context.Context, e op.Entry, d op.Decoder, c op.Caller) (res op.Result, handled bool, err error) {
	spec := e.Spec()
	// devco:D-1071: --setup naming a setup that does not cover this repo
	// wins over it: the command runs as from a plain folder (setupwins.go)
	setupWins := a.setupWinsOverRepo(ctx)
	if spec.Local && !storeRoutedLocal(e, d) && !a.contextOutsideRepo(ctx, e) {
		return op.Result{}, false, nil
	}
	write := spec.Access == op.AccessWrite
	if !write && !rowRead(spec.Name) {
		return op.Result{}, false, nil
	}
	if setupWins {
		return a.runStoreOnly(ctx, e, d, c)
	}
	if inStore(a.opts.RepoDir) {
		// devco D-640: the store-here open attaches the clone's folder (and
		// its company folder), never the personal store, so `--to me` and
		// `--store me` there answered "no store named me is attached; your
		// personal store is not set up" while whoami showed it. A command
		// naming the personal store runs on it alone, as from a plain folder.
		if namesPersonalStore(e, d) || storeRender(e, d) {
			return a.runStoreOnly(ctx, e, d, c)
		}
		// a store clone's top, or a read naming its scope there (scope.go)
		return a.runInStoreClone(ctx, e, d, c)
	}
	if insideWorkTree(ctx, a.opts.RepoDir) {
		// A git repo lore is not set up in counts as no repo for a write
		// (F-15): it names its store, and the repo is left untouched (S-2).
		// A repo linked to a store folder by its remote is not such a repo:
		// its open attaches the stores its link and its org name (the org
		// store's roster for --assign @team, a folder of a second org store
		// by name), which the store-only open here lacks. A read there keeps
		// its own paths (the read-only open, rosterread_noproject.go,
		// personalread_noproject.go).
		//
		// A read naming an org (`--store <org>[/<folder>]`) is the exception
		// (devco D-471): it reads the org's stores here as from a plain
		// folder, whatever this repo attaches.
		// A read whose --store is op.StoreFlag (D-499: its operation
		// does not filter by it) reads the store it names alone too.
		// A read naming the personal store (`--store me[/<folder>]`) reads
		// it alone too (devco D-756): the repo's open attaches the personal
		// store's root only, so `lore search --store me` and `lore sql run
		// --store me` found none of the notes kept in its folders.
		// A store render (D-1073) reads the store it names alone too.
		orgRead := !write && (a.namesOrgRead(ctx, e, d) || routedStoreRead(e, d) || a.personalRead(e, d) || storeRender(e, d))
		// A read by id in a repo lore is not set up in reads the org
		// folder holding the row, as an edit by id there writes it
		// (devco D-551: memory edit --id worked, memory show --id refused).
		idRead := !write && !orgRead && UntouchedRepo(ctx, a.opts.RepoDir) != "" && linkedByRemote(ctx, a.opts) == "" && a.namesHeldRow(ctx, e, d)
		if !orgRead && !idRead && (!write || UntouchedRepo(ctx, a.opts.RepoDir) == "" || linkedByRemote(ctx, a.opts) != "") {
			// a list or search read in an own repo not linked to a folder
			// answers from the folder whose resource names the repo's
			// remote (resourcefolder.go, devco D-556)
			if f, ok := a.resourceRoutedRead(ctx, e, d); ok {
				return a.runResourceRouted(ctx, e, d, c, f)
			}
			return op.Result{}, false, nil
		}
		if orgRead {
			return a.runOrgReadAside(ctx, e, d, c)
		}
	}
	if !plainFolder(ctx, a.opts.RepoDir) {
		// no git on PATH, a bare repository or a .git folder: the usual
		// path names what the folder is and the way out (E_GIT_MISSING,
		// "bare repository … git clone", ".git folder"); a store-only open
		// here would hide it behind "no store to read"
		return op.Result{}, false, nil
	}
	return a.runStoreOnly(ctx, e, d, c)
}

// runStoreOnly is the store-only half of runOutsideRepo: the store the
// command names (outsideTo), opened alone with the folders it covers.
// handled is false when the command names no store and needs a repo.
func (a *App) runStoreOnly(ctx context.Context, e op.Entry, d op.Decoder, c op.Caller) (res op.Result, handled bool, err error) {
	spec := e.Spec()
	write := spec.Access == op.AccessWrite
	in, derr := e.Decode(d)
	if derr != nil {
		return op.Result{}, false, nil // the usual path reports the decode error
	}
	if write {
		// `--to <org>/<folder>` from a folder no setup covers runs as with
		// --setup <the org's setup> (devco:D-538): reads name an org with
		// --store from anywhere, and a write refused "only the setup's
		// stores can be named" until --setup was added by hand
		ctx = a.withSetupOfTarget(ctx, in)
	}
	to, useDefault, err := a.outsideTo(ctx, in, write, spec.Name)
	if err != nil {
		return op.Result{}, true, err
	}
	// a write naming a row by id (edit, delete, move --id) runs on the org
	// folder holding the row, beside the folder `to` names (devco D-433):
	// before it every such write outside a repo needed one
	var holder []attach.Store
	h, ok, look := a.rowLookupOutside(ctx, in)
	if err := look.answer(to); err != nil {
		return op.Result{}, true, err
	}
	if named, found := look.holderNamed(to); found {
		h = named // an id live in two folders: the one --store names
	}
	byRow := false // to is the place holding the row, not one the person typed
	if ok {
		switch {
		case to == "":
			// ids are unique across the org's stores: a read by id finds
			// its row as an edit by id does (devco D-550, D-553), with no
			// --store and no setup covering this folder
			to, useDefault, byRow = string(h.Name), false, true
		case string(h.Name) == to:
		case write:
			holder = append(holder, h)
		case strings.Contains(to, targetSep) && !strings.HasPrefix(string(h.Name), to+targetSep) &&
			!strings.HasPrefix(to, string(h.Name)+targetSep):
			// (a row in the org folder the named folder's read attaches beside
			// it, e.g. task show --from agency/client2 of a row in agency, is
			// read there as before: not "elsewhere")
			// a read naming one folder that does not hold the row: say
			// where it is instead of a branch hint that has no meaning
			// outside a repo (devco D-552)
			return op.Result{}, true, rowElsewhereErr(in, to, string(h.Name), spec.Name, look.tombstonedIn(to))
		}
	}
	personalDefault := false
	if useDefault && a.personalDefaultRead(ctx, e) {
		// ask and search with no store named and no setup covering this
		// folder read the personal store, as with --store me, where they
		// refused E_NOT_A_STORE (personaldefault.go, devco:D-828)
		to, useDefault, personalDefault = personalDefaultStore, false, true
	}
	if useDefault {
		return a.runOnDefaultStore(ctx, e, d, c)
	}
	if to == "" {
		return op.Result{}, false, nil
	}
	target, created, err := a.outsideTarget(ctx, to, write, write && (c.Yes || createAsked(in)))
	if err != nil && byRow && errs.CodeOf(err) == errs.NotFound {
		return op.Result{}, true, a.rowStoreUnreachedErr(rowIDOf(in), to)
	}
	if err != nil {
		return op.Result{}, true, err
	}
	if write && !byRow {
		// devco:D-1068: `--to <org store>` (no folder) wrote into the store
		// root, which no read here covers (orgroottarget.go)
		if err := a.refuseOrgRootWrite(ctx, e, in, to, target); err != nil {
			return op.Result{}, true, err
		}
	}
	// the operations call back into a (its Env), so a itself is opened on
	// the target, which answers for the repo store (its project, its rows);
	// the org's company folder of the same store is attached beside it, as
	// a linked repo's open attaches it, so kinds and policy defined there
	// resolve (D-422)
	if !write && target.Folder != "" && target.Folder != rowfs.FolderRoot {
		// `--store <org>` in a repo linked to one folder: the org's name is
		// that folder's entry there, but the read covers the whole org
		// (D-471), so it reads from the store root like a plain folder
		root := target
		root.Folder = rowfs.FolderRoot
		if len(a.orgWideFolders(ctx, to, root)) > 0 {
			target = root
		}
	}
	also := append(a.companyFolderOf(ctx, target), holder...)
	// devco D-712: a bulk move's --from folder is attached beside its
	// target, writable (its tombstones land there), as prepareTarget
	// attaches it in a repo; from the home folder `lore move --from
	// <org>/<folder> --to <org>/<folder> --setup <s>` found "no attached
	// store or folder" for the source while the target resolved
	if src := bulkMoveSource(e, d); src != "" && write {
		s, _, serr := a.outsideTarget(ctx, src, true, false)
		if serr != nil {
			return op.Result{}, true, serr
		}
		s.ReadOnly = false
		also = append(also, s)
	}
	if !write {
		// `--store <org>` reads every folder of the org's stores (D-431)
		also = append(also, a.orgWideFolders(ctx, to, target)...)
	} else if routedWriteStore(in) == to {
		// a write finding its row by name with `--store <org>` looks in
		// every folder of the org, as the read does, and writes the row
		// where it is (devco D-586: resource check --id <name> --store
		// <org> found no row stored in a folder)
		for _, f := range a.orgWideFolders(ctx, to, target) {
			f.ReadOnly = false
			also = append(also, f)
		}
	}
	also = uniqueBeside(target, also)
	if err := a.openStoreOnlyOn(ctx, target, target.Name, also...); err != nil {
		return op.Result{}, true, err
	}
	eng, err := a.Engine(ctx)
	if err != nil {
		return op.Result{}, true, err
	}
	if created.target != "" {
		ctx = context.WithValue(ctx, newFolderKey{}, created)
	}
	res, err = a.runAsCaller(ctx, eng, e, d, c)
	if err == nil && write && !previewRun(e, d) { // D-712: a dry run makes no project row
		a.ensureFolderProject(ctx)
	}
	if err == nil && personalDefault {
		markPersonalDefault(ctx) // App.Run adds the note after its other hooks
	}
	return res, true, err
}

// rowRead reports whether a read op reads rows, the class the outside-repo
// resolution serves. The store, sync, migrate and live ops are marked
// reads but edit or report configuration, sync state or the repo's live
// ref, and keep their own paths outside a repo (store init me, sync status
// from ~, the live refusal).
func rowRead(name string) bool {
	return !opsstores.IsStoreOp(name) && !opslive.IsOp(name) &&
		name != opssync.OpRun && name != opssync.OpStatus && name != opsmigrate.OpRun && name != opsmigrate.OpStatus
}

// outsideTo is the store a command run outside a repo names: `to`, else
// the read's `store`, else the folder of `--project`. A read naming none
// gets useDefault (the setup's org store), as does actor merge (a roster
// write, named by opName); any other write naming none, or naming the
// repo, gets "" (it keeps needing a repo).
func (a *App) outsideTo(ctx context.Context, in op.Input, write bool, opName string) (to string, useDefault bool, err error) {
	var filter, project string
	for _, tv := range in.Texts() {
		switch tv.Field {
		case engine.InputTarget:
			to = tv.Text
		case readStoreField:
			filter = tv.Text
		case projectField:
			project = tv.Text
		}
	}
	if _, typed := in.TargetFieldName(); typed {
		// a write whose target flag is not --to (op.TargetFielder:
		// handoff add --store) runs where it names, as --to does (D-966)
		_, to = typedTarget(in)
	}
	// an input naming its store through op.StoreRouter routes as its
	// router says: under another field (task show --from, devco D-507),
	// or wider than its --store (resource show --with-refs, D-792)
	if r, ok := in.RoutedStore(); ok {
		filter = r
	}
	if to == "" && !write {
		to = filter
	}
	if to == "" && write {
		// a write finding its row by name in the store --store names
		// (op.StoreFlag: resource check, devco D-586)
		to = routedWriteStore(in)
	}
	if to == "" && !write {
		// a read the folder of a resource naming this repo answers
		// (resourcefolder.go, devco D-556)
		to = autoStoreOf(ctx)
	}
	if to == string(store.SourceRepo) {
		return "", false, nil
	}
	if to != "" {
		return to, false, nil
	}
	if project != "" {
		if f, ok := a.projectFolderOutside(ctx, project); ok {
			return f, false, nil
		}
	}
	if write && opName != opsinfra.OpActorMerge {
		return "", false, nil
	}
	return "", true, nil
}

// projectFolderOutside is the `<org>/<folder>` target of the org-store
// folder whose project id or folder name is project (orgFolders); ok is
// false when no folder of the org's stores matches, so the usual path
// gives its own refusal.
func (a *App) projectFolderOutside(ctx context.Context, project string) (string, bool) {
	scan := a.orgFolders(ctx)
	for _, f := range scan.Folders {
		if f.ID.String() != project && f.Folder != project {
			continue
		}
		base := f.Org
		if base == "" {
			base = f.Label
		}
		return base + targetSep + f.Folder, true
	}
	return "", false
}

// runOnDefaultStore runs e on the setup's default store outside a repo:
// the org store that holds this folder's org roster (repoRoster), the
// write target (actor merge writes the roster), with every other folder
// of the org's stores attached beside it for reads. Rows are read per
// folder (rowfs), so the roster folder alone would hide a project
// folder's rows from `rule show <id>` or `resource list`. A folder no org
// covers has no default, and the refusal names the flag instead of
// "run git init".
func (a *App) runOnDefaultStore(ctx context.Context, e op.Entry, d op.Decoder, c op.Caller) (op.Result, bool, error) {
	r, err := a.repoRoster(ctx)
	if noOrgDefault(r, err) {
		// E_NOT_A_STORE as before (exit 19, scripts key on it), but the
		// hint names the flag: never "run git init here first". It names
		// --setup too (devco:D-510, the where-you-stand matrix): from any
		// folder a person can name the store or the setup, and the hint
		// named only --to/--store for every read but the roster's (D-499).
		// It names only the flags e takes (devco D-674: a read was told
		// "a write: --to", and context takes no --to).
		return op.Result{}, true, errs.New(errs.NotAStore, "git: the folder is not inside a git work tree, and no org's setup covers it, so there is no store to read").
			WithHint(noStoreHint(e, strings.TrimSpace(op.SetupOf(ctx)) != ""))
	}
	one, err := orgStoreNamed(ctx, a.opts, r.src)
	if err != nil {
		return op.Result{}, true, err
	}
	if err := a.openStoreOnlyOn(ctx, one, "", a.orgFoldersBeside(ctx, one)...); err != nil {
		return op.Result{}, true, err
	}
	eng, err := a.Engine(ctx)
	if err != nil {
		return op.Result{}, true, err
	}
	res, err := a.runAsCaller(ctx, eng, e, d, c)
	return res, true, err
}

// orgFoldersBeside is every folder of the org's stores (orgFolders) but
// the one one already attaches, each named `<org>/<folder>` as --to names
// it. Folder names are unique across an org's stores, so no two clash.
func (a *App) orgFoldersBeside(ctx context.Context, one attach.Store) []attach.Store {
	var out []attach.Store
	for _, f := range a.orgFolders(ctx).Folders {
		if f.Folder == one.Folder && placeKey(f.URL, f.Branch) == placeKey(one.URL, one.Branch) {
			continue
		}
		base := f.Org
		if base == "" {
			base = f.Label
		}
		out = append(out, attach.Store{Name: store.Source(base + targetSep + f.Folder), URL: f.URL, Folder: f.Folder, Branch: f.Branch, ReadOnly: true})
	}
	return out
}

// companyFolderOf is the org's company folder entry (`<org>/org`) of the
// store target is a folder of, when target is another folder of it: the
// level a linked repo's open attaches above its own folder. None for the
// store root, the company folder itself, or a store no org entry names.
// The org entry's org_folder names it (cloneCompanyFolder, as a store
// clone's folder attaches it): devco D-583, `--store <org>/<folder>` took
// the first other attached folder of the store instead, so with any
// folder sorting before the company one the org's kinds were missing
// (E_KIND_UNKNOWN) and `resource list` printed "(no resources)".
func (a *App) companyFolderOf(ctx context.Context, target attach.Store) []attach.Store {
	if target.Folder == "" || target.Folder == rowfs.FolderRoot {
		return nil
	}
	if org := cloneOrgEntry(a.opts.Home, target.URL); org != nil && org.OrgFolderStore() != nil {
		return cloneCompanyFolder(org, target)
	}
	tk := placeKey(target.URL, target.Branch)
	for _, s := range orgStores(ctx, a.opts, "") {
		if s.Folder == "" || s.Folder == rowfs.FolderRoot || s.Folder == target.Folder || s.Name == target.Name {
			continue
		}
		if !strings.Contains(string(s.Name), targetSep) || placeKey(s.URL, s.Branch) != tk {
			continue
		}
		return []attach.Store{s}
	}
	// no setup covers this folder (a read from the home folder naming
	// `--store <org>/<folder>`): the company folder comes from the home's
	// org config, as the target did (orgConfigTarget). Without it the
	// org's roster was not attached, and `trash list --store acme/web`
	// printed "by act_…" where every other list names the person (devco
	// D-604), and the org's kinds and policy did not resolve (D-422).
	base, _, _ := strings.Cut(string(target.Name), targetSep)
	return a.orgConfigCompany(base, tk, target.Folder)
}

// orgConfigCompany is the company folder (org_folder) of org base in the
// home's org config on the store place tk, as a read-only attach named
// "<org>/<org folder>"; nil when base has none there or it is folder.
func (a *App) orgConfigCompany(base, tk, folder string) []attach.Store {
	cfg, _, err := orgcfg.LoadConfig(a.opts.Home)
	if err != nil || cfg == nil || base == "" {
		return nil
	}
	for i := range cfg.Orgs {
		if cfg.Orgs[i].Name != base {
			continue
		}
		for j := range cfg.Orgs[i].Stores {
			sc := &cfg.Orgs[i].Stores[j]
			if sc.OrgFolder == "" || sc.OrgFolder == orgconf.OrgFolderRoot || sc.OrgFolder == folder || placeKey(sc.URL, attachBranch(sc)) != tk {
				continue
			}
			return []attach.Store{{Name: store.Source(base + targetSep + sc.OrgFolder), URL: sc.URL, Folder: sc.OrgFolder, Branch: attachBranch(sc), ReadOnly: true}}
		}
	}
	return nil
}

// outsideTarget resolves `to` with no repo: an org store by its attached
// name (acme/org), else a base store (an org store, `me`, an org store's
// short name) and the folder after the separator. create allows a folder
// the store does not have yet (--create or --yes), as inside a repo; a
// read naming a missing folder gets the read's refusal (readMissingFolder).
func (a *App) outsideTarget(ctx context.Context, to string, write, create bool) (attach.Store, newFolder, error) {
	name := store.Source(to)
	for _, s := range orgStores(ctx, a.opts, "") {
		if s.Name == name {
			return s, newFolder{}, nil
		}
	}
	base, folderName, hasFolder := strings.Cut(to, targetSep)
	src, found, _, err := a.baseStore(ctx, base)
	if err != nil {
		return attach.Store{}, newFolder{}, err
	}
	if !found && !write {
		// a read naming an org of the home's setup works in any folder
		// (D-471), also one no setup's folders cover
		if t, ok, rerr := a.orgConfigTarget(ctx, name, base, folderName, hasFolder); ok || rerr != nil {
			return t, newFolder{}, rerr
		}
	}
	if !found && base == attach.ReservedMe {
		// devco D-690: with personal_store: none, `--to me` from a store
		// folder or the home folder said "no store named me … cd into a
		// repo that attaches me" (no repo does); give the setup's refusal,
		// whose placeholder form names `lore setup list`, as a repo does
		if err := checkPersonalTarget(a.withSetupOfClone(ctx), a.opts.Home, a.projectDir(), to, func() []string { return nil }); err != nil {
			return attach.Store{}, newFolder{}, err
		}
	}
	if !found {
		return attach.Store{}, newFolder{}, errs.New(errs.NotFound, "no store named "+base+" is set up for this folder, and outside a repo only the setup's stores can be named").
			WithHint("lore store list shows the stores --to takes here; or cd into a repo that attaches " + base)
	}
	if !hasFolder || folderName == rowfs.FolderRoot {
		src.Name = name
		return src, newFolder{}, nil
	}
	if f, ok := a.otherOrgStoreFolder(ctx, src, folderName); ok {
		src = attach.Store{Name: src.Name, URL: f.URL, Branch: f.Branch, ReadOnly: src.ReadOnly}
	}
	exists, err := a.folderExists(ctx, src, folderName)
	if err != nil {
		return attach.Store{}, newFolder{}, err
	}
	if !exists && !write {
		return attach.Store{}, newFolder{}, a.readMissingFolder(ctx, src, base, folderName)
	}
	if !exists && !create {
		return attach.Store{}, newFolder{}, a.missingFolder(ctx, src, base, folderName)
	}
	if !exists {
		if err := a.refuseStaleLinkFolder(ctx, to, folderName, src); err != nil { // stalelink.go (L-7)
			return attach.Store{}, newFolder{}, err
		}
	}
	target := attach.Store{Name: name, URL: src.URL, Folder: folderName, ReadOnly: src.ReadOnly, Branch: src.Branch}
	return target, newFolder{target: name, folder: folderName}, nil
}

// plainFolder reports whether dir is a folder in no git repository at all,
// with git on PATH: the only place the outside-repo resolution serves.
// No git, a bare repository or a .git folder answer false, so the usual
// path reports them (E_GIT_MISSING; "bare repository … git clone"; ".git
// folder"), never "no store to read" (devco D-421 follow-up).
func plainFolder(ctx context.Context, dir string) bool {
	if _, err := exec.LookPath("git"); err != nil {
		return false
	}
	out, err := gitRun{dir: dir, args: []string{"rev-parse", "--is-bare-repository", "--is-inside-git-dir"}}.output(ctx)
	if err != nil {
		return true // not a git repository: a plain folder
	}
	return !strings.Contains(string(out), "true")
}

// storeRoutedLocal reports a Local read that names its store with
// --store: `lore context --store <org>[/<folder>]` (devco D-555) runs on
// the store-only open every other store read gets, from the home folder or
// a repo not linked to a folder, instead of the repo-only local path.
func storeRoutedLocal(e op.Entry, d op.Decoder) bool {
	return (e.Spec().Name == contextop.OpFetch && routedStoreRead(e, d)) || storeRender(e, d)
}

// storeRender reports `lore render --store <org>/<folder>` (devco
// D-1073): render is a Local write of the checkout's files, but with
// --store it reads that one store and writes only the --out file, so it
// runs on a store-only open of the named store from any folder (a plain
// folder, a repo with no remote, an unrelated repo), never on the repo's
// own stores and never needing a link or a .lore folder.
func storeRender(e op.Entry, d op.Decoder) bool {
	if e.Spec().Name != opsrender.OpRun {
		return false
	}
	in, err := e.Decode(d)
	if err != nil {
		return false
	}
	name, ok := in.RoutedStore()
	if !ok {
		return false
	}
	base, _, _ := strings.Cut(name, targetSep)
	return base != string(store.SourceRepo)
}

// contextOutsideRepo reports `lore context` run in a plain folder (no git
// work tree, no store clone): it reads the setup's stores as search and
// sql do there (runOnDefaultStore), under --setup or the setup covering
// the folder. devco D-632: its own refusal named --setup, and `context
// --topics --setup <setup>` from the home folder still failed "not inside
// a git work tree", because the Local op only took the store path with
// --store.
//
// devco:D-1071: in a repo that --setup's setup does not cover, the setup
// wins (setupWinsOverRepo): context reads its stores as from a plain folder.
func (a *App) contextOutsideRepo(ctx context.Context, e op.Entry) bool {
	if e.Spec().Name != contextop.OpFetch {
		return false
	}
	dir := a.opts.RepoDir
	return (!inStore(dir) && !insideWorkTree(ctx, dir)) || a.setupWinsOverRepo(ctx)
}

// namesHeldRow reports whether e's input names a row by id that a folder
// of the org's stores holds (rowFolderOutside).
func (a *App) namesHeldRow(ctx context.Context, e op.Entry, d op.Decoder) bool {
	in, err := e.Decode(d)
	if err != nil {
		return false
	}
	_, ok := a.rowFolderOutside(ctx, in)
	return ok
}

// rowElsewhereErr is a read's refusal when the folder it names (to) does
// not hold the row its --id (or --on-id) names but the org folder held
// does: ids are unique, so it says where the row is and the read that
// finds it. moved says to holds the row's tombstone: the row was moved
// out of it, so the refusal says where it moved to.
//
// devco:D-1163: the id and the flag come from rowRef, the same fields the
// lookup reads; `comment list --on-id <id> --store <old folder>` said "no
// row  in" and hinted `--id  --store`, an empty id under the wrong flag.
func rowElsewhereErr(in op.Input, to, held, opName string, moved bool) error {
	id, flag := rowRef(in)
	where := "; it is in " + held
	if moved {
		where = "; it moved to " + held
	}
	return errs.New(errs.NotFound, "no row "+id+" in "+to+where).
		WithHint(OpCommandName(opName) + " " + flag + " " + id + " --store " + held)
}

// idField is the input field naming one row (`--id`).
const idField = "id"

// rowFolderOutside is the org-store folder holding the row the input names
// by id (its file <folder>/<table>/<id>.json in the store's clone), as a
// writable attach entry named <org>/<folder>; ok is false when the input
// names no id or no folder of the org's stores holds it.
func (a *App) rowFolderOutside(ctx context.Context, in op.Input) (attach.Store, bool) {
	h, ok, _ := a.rowLookupOutside(ctx, in)
	return h, ok
}

// rowLookup is what rowLookupOutside found for an id no live row file
// holds: a tombstone of it (gone), and every folder it looked in.
type rowLookup struct {
	id     string
	gone   *goneRow
	looked []string
	// tombs names each folder holding a tombstone of the row (a folder it
	// was moved out of or deleted from), so a read naming one of them says
	// the row moved (devco:D-1163)
	tombs []string
	// skipped names each store the scans could not look in (no access at
	// its last fetch, or unreadable), so "in no store" never hides one
	// (devco D-741: a refused fetch's record hid two reachable stores and
	// the refusal named only the other org's folders)
	skipped []string
	// livePath is the live row file found (a trashed row is live), ""
	// when none was
	livePath string
	// live is every folder of the scan holding the id live, in scan
	// order (the first is the holder rowFolderIn answers). Two or more is
	// an id an older lore derived without the folder (devco D-689): a
	// read by id with no --store is refused naming each (answer), and
	// one naming a place reads that place's row (holderNamed).
	live []liveHolder
	// held asks the stores for the held changes of id (heldremoval.go)
	held *heldLookup
}

// liveHolder is one folder holding a looked-up id live: the store --to
// takes for it and its <org>/<folder> label.
type liveHolder struct {
	store attach.Store
	place string
	dir   string // the folder on disk: one folder reached twice counts once
}

// holderNamed is the live holder the command's --store/--to value names
// (by its store name or its <org>/<folder> label), when the id is live in
// more than one folder; ok is false otherwise.
func (l *rowLookup) holderNamed(to string) (attach.Store, bool) {
	if l == nil || len(l.live) < 2 || to == "" {
		return attach.Store{}, false
	}
	for _, h := range l.live {
		if string(h.store.Name) == to || h.place == to {
			return h.store, true
		}
	}
	return attach.Store{}, false
}

// rowLookupOutside is rowFolderOutside with what it found when no folder
// holds the row live (nil when the input names no id): a tombstone
// (devco:D-590) or the folders it looked in (devco:D-589).
func (a *App) rowLookupOutside(ctx context.Context, in op.Input) (attach.Store, bool, *rowLookup) {
	// trash restore and purge name their row as target (--id on the CLI):
	// the trashed row stays in its folder, so a restore by id finds it
	// there as an edit by id does (devco:D-543: the `restore: lore trash
	// restore --id …` line a delete prints)
	id := rowIDOf(in)
	if id == "" {
		return attach.Store{}, false, nil
	}
	look := &rowLookup{id: id, held: a.heldLookupOf(id)}
	// this folder's org first; then every org of the config (the home
	// folder is under no setup, and an id names one row anywhere: D-553)
	if h, ok := a.rowFolderIn(ctx, a.orgFolders(ctx), id, look); ok {
		return h, true, look
	}
	if h, ok := a.rowFolderIn(ctx, a.everyOrgFolders(ctx), id, look); ok {
		return h, true, look
	}
	// devco:D-755: then the folders of the personal store (me/<folder>)
	h, ok := a.rowFolderIn(ctx, a.personalIDScan(ctx), id, look)
	return h, ok, look
}

// rowFolderIn is rowFolderOutside over one scan of org-store folders; a
// folder holding only a tombstone of id is no holder (look records it,
// with every folder looked in).
func (a *App) rowFolderIn(ctx context.Context, scan orgFolderScan, id string, look *rowLookup) (attach.Store, bool) {
	for _, label := range scan.NoAccess {
		if note := label + " (no access)"; !slices.Contains(look.skipped, note) {
			look.skipped = append(look.skipped, note)
		}
	}
	for _, label := range slices.Sorted(maps.Keys(scan.Unread)) {
		if note := label + " (could not read it)"; !slices.Contains(look.skipped, note) {
			look.skipped = append(look.skipped, note)
		}
	}
	for _, f := range scan.Folders {
		if f.Dir == "" {
			continue
		}
		base := f.Org
		if base == "" {
			base = f.Label
		}
		place := base + targetSep + f.Folder
		if !slices.Contains(look.looked, place) {
			look.looked = append(look.looked, place)
		}
		hits, _ := filepath.Glob(filepath.Join(f.Dir, filepath.FromSlash(f.Folder), "*", id+".json"))
		if len(hits) == 0 {
			continue
		}
		live, gone := liveHit(hits, id, place)
		if gone != nil && !slices.Contains(look.tombs, place) {
			look.tombs = append(look.tombs, place)
		}
		if !live {
			if look.gone == nil {
				look.gone = gone
			}
			continue
		}
		if look.held.unreadIn(ctx, f) {
			continue // a held new row: no read serves it here (devco:D-1185)
		}
		// devco D-689: keep scanning, so an id live in two folders is seen
		// as two rows (answer refuses it) rather than the first folder's
		dir := filepath.Clean(filepath.Join(f.Dir, filepath.FromSlash(f.Folder)))
		if !slices.ContainsFunc(look.live, func(h liveHolder) bool { return h.place == place || h.dir == dir }) {
			look.live = append(look.live, liveHolder{store: a.orgFolderStore(ctx, f), place: place, dir: dir})
		}
		if look.livePath == "" {
			look.livePath = liveFile(hits)
		}
	}
	if len(look.live) == 0 {
		// devco:D-1185: a row whose removal is held back has no live file
		// here, and every read of its folder still serves it
		for _, f := range scan.Folders {
			if look.held.removedIn(ctx, f) {
				look.live = append(look.live, liveHolder{store: a.orgFolderStore(ctx, f), place: f.place(), dir: filepath.Clean(filepath.Join(f.Dir, filepath.FromSlash(f.Folder)))})
				break
			}
		}
	}
	if len(look.live) == 0 {
		return attach.Store{}, false
	}
	return look.live[0].store, true
}

// orgFolderStore is org folder f as a store --to takes: the org entry
// attaching this very folder, else <org>/<folder>. rowFolderIn names the
// folder holding a row by it; the store task queue (devco:D-666) each
// folder it ranks.
func (a *App) orgFolderStore(ctx context.Context, f orgFolder) attach.Store {
	base := f.Org
	if base == "" {
		base = f.Label
	}
	k := placeKey(f.URL, f.Branch)
	for _, s := range orgStores(ctx, a.opts, "") {
		if strings.Trim(s.Folder, "/") == f.Folder && placeKey(s.URL, s.Branch) == k {
			return attach.Store{Name: s.Name, URL: f.URL, Folder: f.Folder, Branch: f.Branch}
		}
	}
	return attach.Store{Name: store.Source(base + targetSep + f.Folder), URL: f.URL, Folder: f.Folder, Branch: f.Branch}
}

// answer is the refusal for an id no folder holds live, when the command
// names no store of its own (to): the tombstone's "deleted from …"
// (devco:D-590), else "in no store of any setup" with the folders looked
// in (devco:D-589). nil when the id was found, or a store is named (that
// store's own read answers, rowElsewhereErr and the not-found hint), or
// when there was no store folder to look in at all (no setup, no org
// entry: devco:D-625): the folder's own E_NOT_A_STORE refusal then says
// how to get one, as it did before D-589 — "in no store of any setup"
// names stores that were searched, never an empty machine.
func (l *rowLookup) answer(to string) error {
	switch {
	case l != nil && to == "" && len(l.live) > 1:
		places := make([]string, len(l.live))
		for i, h := range l.live {
			places[i] = h.place
		}
		return engine.AmbiguousIDErr(l.id, places, "") // no HLC read here: both directions
	case l == nil || to != "" || len(l.live) > 0:
		return nil
	case l.gone != nil:
		return l.gone.err()
	case len(l.looked) == 0:
		return nil
	case storedRowID(l.id):
		return noStoreHoldsErr(l.id, l.looked, l.skipped)
	}
	return nil
}

// tombstonedIn reports whether place (<store>/<folder>) holds a tombstone
// of the looked-up row: it was moved or deleted out of that folder.
func (l *rowLookup) tombstonedIn(place string) bool {
	return l != nil && slices.Contains(l.tombs, place)
}

// rowStoreUnreachedErr is the refusal when the row an id command names was
// found in place (<org>/<folder>) but no setup of this machine attaches
// that store here. Why (devco:D-696): outsideTarget's own refusal talks
// about "the stores --to takes here", and the person never typed --to;
// this names the row's place and the --setup that reaches it.
func (a *App) rowStoreUnreachedErr(id, place string) error {
	base, _, _ := strings.Cut(place, targetSep)
	setup := a.setupOfOrg(base)
	hint := "add --setup " + setup + " to the same command (the setup of org " + base + ")"
	if setup == "" {
		hint = "add --setup <setup> to the same command, naming a setup of org " + base + "; lore setup list shows the setups"
	}
	return errs.New(errs.NotFound, "row "+id+" is in "+place+", a store no setup attaches here").WithHint(hint)
}

// onIDField is the input field comment, tag and reminder writes name the
// row they are put on by (--on-id).
const onIDField = "on_id"

// trashTargetField is the input field trash restore and trash purge name
// their row by (ops/trash TargetIn, PurgeIn).
const trashTargetField = "target"

// withSetupOfTarget is ctx with the setup of the org a write's
// `--to <org>[/<folder>]` names, when no setup is named already (--setup,
// LORE_SETUP) and exactly one enabled setup belongs to that org: the
// store-only open then attaches that setup's stores and commits as its
// identity, as `--setup <name>` does. Any other case keeps ctx, and the
// usual refusal names --setup.
func (a *App) withSetupOfTarget(ctx context.Context, in op.Input) context.Context {
	if strings.TrimSpace(op.SetupOf(ctx)) != "" || strings.TrimSpace(os.Getenv(opssetup.EnvSetup)) != "" {
		return ctx
	}
	_, to := typedTarget(in)
	if to == "" {
		to = routedWriteStore(in) // --store of a write (devco D-586)
	}
	base, _, _ := strings.Cut(to, targetSep)
	if to == "" {
		// an edit, delete or restore naming its row by id: the org whose
		// store clone holds the row (devco:D-543: `lore trash restore --id`
		// and `lore rule delete --id` from the home folder found no store)
		base = a.orgHoldingRow(ctx, in)
	}
	if base == "" || base == attach.ReservedMe || to == string(store.SourceRepo) {
		return ctx
	}
	if name := a.setupOfOrg(base); name != "" {
		return op.WithSetup(ctx, name)
	}
	return ctx
}

// withSetupOfClone is ctx with the setup of the org whose stores include
// the store clone this folder is in, when no setup is named already and
// exactly one enabled setup belongs to that org (setupOfOrg); any other
// case keeps ctx. Why (devco D-690): a store clone sits under no setup's
// folders, so `--to me` there under personal_store: none found no setup
// and said "no store named me … cd into a repo that attaches me" instead
// of the setup's refusal. The org is found as the clone's read scope finds
// it (cloneOrgEntry: the org entry listing the clone's store url).
func (a *App) withSetupOfClone(ctx context.Context) context.Context {
	if op.SetupOf(ctx) != "" {
		return ctx
	}
	sc, in := storeHere(a.opts.RepoDir)
	if !in {
		return ctx
	}
	root, err := storeHereEntry(a.opts.Home, storeCheckout{top: sc.top, shown: sc.shown, folder: rowfs.FolderRoot, isGit: sc.isGit})
	if err != nil {
		return ctx
	}
	org := cloneOrgEntry(a.opts.Home, root.URL)
	if org == nil {
		return ctx
	}
	if name := a.setupOfOrg(org.Name); name != "" {
		return op.WithSetup(ctx, name)
	}
	return ctx
}

// setupOfOrg is the one enabled setup of org ("" for none, or for two:
// the person then picks with --setup).
func (a *App) setupOfOrg(org string) string {
	cfg, err := ReadSetupsConfig(a.opts.Home)
	if err != nil {
		return ""
	}
	var name string
	for _, s := range cfg.Setups {
		if s.Disabled || s.Org != org {
			continue
		}
		if name != "" {
			return ""
		}
		name = s.Name
	}
	return name
}

// orgHoldingRow is the org of the home's org config whose store clone
// holds the row in's id (or trash target) names, in any folder; "" when
// none does or the input names no row. It reads only this machine's
// clones of the stores the config lists (no setup needs to cover the
// folder the command runs in); ids are unique, so the first hit is it.
func (a *App) orgHoldingRow(ctx context.Context, in op.Input) string {
	return a.orgOfRow(ctx, rowIDOf(in))
}

// orgOfRow is orgHoldingRow for row id itself ("" for none): the org of
// the home's org config whose store clone holds it. The org of that store
// is storeOrgs' answer, the same org the row's place is named by
// (orgFolderStore), so the setup picked for it attaches the store under
// that name (devco:D-696: a store two org entries list was the first
// entry's here and the last one's there).
func (a *App) orgOfRow(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	cfg, _, err := orgcfg.LoadConfig(a.opts.Home)
	if err != nil || cfg == nil {
		return ""
	}
	owners := a.storeOrgs()
	orgOf := func(s attach.Store, entry string) string {
		if k, ok := storeKey(s.URL); ok && owners[k] != "" {
			return owners[k]
		}
		return entry
	}
	// noFile are the clones with no file of the row, asked for a held
	// removal of it when no clone has one (devco:D-1185)
	type cloneOf struct {
		org string
		f   orgFolder
	}
	var noFile []cloneOf
	for i := range cfg.Orgs {
		for _, s := range a.orgConfigStores(cfg.Orgs[i].Name) {
			dir, derr := a.storeDir(ctx, s)
			if derr != nil {
				continue
			}
			if hits, _ := filepath.Glob(filepath.Join(dir, "*", "*", id+".json")); len(hits) > 0 {
				return orgOf(s, cfg.Orgs[i].Name)
			}
			org := orgOf(s, cfg.Orgs[i].Name)
			noFile = append(noFile, cloneOf{org: org, f: orgFolder{Org: org, URL: s.URL, Branch: s.Branch, Dir: dir}})
		}
	}
	anyID, err := ids.ParseAny(id)
	if err != nil {
		return ""
	}
	for _, c := range noFile {
		if slices.ContainsFunc(a.heldRowsOf(ctx, c.f, anyID), gitbackend.HeldRow.Removal) {
			return c.org
		}
	}
	return ""
}

// rowIDOf is the row id an input names (--id, or trash restore's target;
// else the row a comment, tag or reminder is put on, --on-id); "" when
// none, or when it is a pattern rather than one id. Why --on-id (devco:
// D-696): `comment add --on-id <task>` from the home folder refused "not
// inside a git work tree" while every --id command there found the row's
// store; the comment belongs beside its row, so it finds it the same way.
func rowIDOf(in op.Input) string {
	id, _ := rowRef(in)
	return id
}

// rowRef is rowIDOf with the flag that names the row on the command line
// ("--id" for id and trash's target, "--on-id" for on_id), so a refusal
// that repeats the command repeats the flag the person typed (devco:
// D-1163). ("", "") when the input names no single row.
func rowRef(in op.Input) (id, flag string) {
	on := ""
	for _, tv := range in.Texts() {
		switch tv.Field {
		case idField, trashTargetField:
			id = strings.TrimSpace(tv.Text)
		case onIDField:
			on = strings.TrimSpace(tv.Text)
		}
	}
	flag = "--id"
	if id == "" {
		id, flag = on, "--on-id"
	}
	if id == "" || strings.ContainsAny(id, `/\*?[`) {
		return "", ""
	}
	return id, flag
}

// routedWriteStore is the store a write names with op.StoreFlag's
// --store (resource check --id <name> --store <org>[/<folder>], devco
// D-586): it finds its row by name there, so outside a repo it runs on
// that store as a write naming --to does. "" for a write naming none or
// the repo.
func routedWriteStore(in op.Input) string {
	name, ok := in.RoutedStore()
	name = strings.TrimSpace(name)
	if !ok || name == string(store.SourceRepo) {
		return ""
	}
	return name
}

// namesPersonalStore reports whether the command names the personal store
// as its place: `--to me[/<folder>]`, or a read's `--store me[/<folder>]`
// (devco D-640: inside a store clone those run on the personal store, which
// the clone's own open does not attach). An input that does not decode
// names nothing; the usual path reports the decode error.
func namesPersonalStore(e op.Entry, d op.Decoder) bool {
	in, err := e.Decode(d)
	if err != nil {
		return false
	}
	n := scopeOf(in)
	for _, place := range []string{n.to, n.store} {
		base, _, _ := strings.Cut(place, targetSep)
		if base == attach.ReservedMe {
			return true
		}
	}
	return false
}

// personalRead reports whether d is a row read naming the personal store
// with --store (or its alias --to): `--store me` or `--store me/<folder>`.
// Such a read runs on the personal store alone from any folder, a repo
// included, so it sees every folder of that store (personalFolders).
// v0.1.17's local personal store (`personal.store: local`) is the
// exception: only a repo's open attaches it (as me and me/everywhere,
// localPersonalStores), so its reads keep the repo's path.
func (a *App) personalRead(e op.Entry, d op.Decoder) bool {
	if !orgReadOp(e.Spec()) || !namesPersonalStore(e, d) {
		return false
	}
	mc, err := readMachineConfig(a.opts.Home)
	return err == nil && mc.localPersonalV017(a.opts.Home) == ""
}

// previewRun reports whether d asks e for a preview only (--dry-run,
// Spec.Previews): what Run does after a write (the folder's project row,
// the machine profile) is skipped for it, since it wrote nothing (D-712).
func previewRun(e op.Entry, d op.Decoder) bool {
	in, err := e.Decode(d)
	return err == nil && e.Spec().Previews(in)
}
