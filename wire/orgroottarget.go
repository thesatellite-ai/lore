package wire

// orgroottarget.go — a write outside a code repo naming an org store by
// its bare name (devco:D-1068, issue #255). From a plain folder a setup
// covers, `lore memory add --to acme` matched the org entry's attach of
// the store root and wrote the row into _store/ under an unnamed project,
// with a normal ✓. No read there covers that place: search and lists read
// the company folder and the project folders (runOnDefaultStore), and
// row show / row move by id scan the store's folders (rowLookupOutside),
// so the row was lost to every later read but `--store acme` and a bulk
// `lore move --from acme`.
//
//	plain folder, --to acme       ─▶ refused: names acme/org, acme/<folder>
//	plain folder, --to acme/ops   ─▶ written to the folder (reads cover it)
//	plain folder, --to acme/.     ─▶ the store root, on purpose (unchanged)
//	git repo,     --to acme       ─▶ unchanged: the repo's reads attach the
//	                                 root it writes (devco D-497)
//	--to me, a plain store        ─▶ unchanged: their reads cover the root

import (
	"context"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
)

// orgRootFolderExamples caps how many of the store's folders the refusal
// names (the hint points at the full list).
const orgRootFolderExamples = 3

// refuseOrgRootWrite refuses a write run outside a git work tree whose
// typed target (to) is an org store's bare name resolving to the store
// root (target): the reads of that place never read the root, so the row
// would be written where nothing finds it. nil for every other write,
// including `<store>/.`, which names the root on purpose.
func (a *App) refuseOrgRootWrite(ctx context.Context, e op.Entry, in op.Input, to string, target attach.Store) error {
	if opsstores.IsStoreOp(e.Spec().Name) {
		return nil
	}
	field, typed := typedTarget(in)
	typed = strings.TrimSpace(typed)
	if typed == "" || typed != to || strings.Contains(to, targetSep) || to == attach.ReservedMe {
		return nil
	}
	if target.Folder != "" && target.Folder != rowfs.FolderRoot {
		return nil // an org entry attached at its linked folder: the reads cover it
	}
	if _, found, fromOrg, err := a.baseStore(ctx, to); err != nil || !found || !fromOrg {
		return nil
	}
	if insideWorkTree(ctx, a.opts.RepoDir) {
		return nil
	}
	return orgRootWriteErr(targetFlag(field), to, a.orgRootFolders(ctx, target))
}

// orgRootFolders is the folders of target's store a refusal names: the
// folders the org attaches here (its company folder) first, then the
// store's other folders.
func (a *App) orgRootFolders(ctx context.Context, target attach.Store) []string {
	var out []string
	add := func(f string) {
		if f != "" && f != rowfs.FolderRoot && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	place := placeKey(target.URL, target.Branch)
	for _, s := range orgStores(ctx, a.opts, "") {
		if placeKey(s.URL, s.Branch) == place {
			add(strings.Trim(s.Folder, "/"))
		}
	}
	for _, c := range a.companyFolderOf(ctx, target) {
		add(c.Folder)
	}
	dir, err := a.storeDir(ctx, target)
	if err != nil {
		return out
	}
	for _, f := range dataFolders(dir) {
		add(f)
	}
	return out
}

// orgRootWriteErr is the refusal of refuseOrgRootWrite: flag is the target
// flag as typed (--to, --store), name the store, folders its folders
// (company folder first). Every --to it names is a folder the reads cover.
func orgRootWriteErr(flag, name string, folders []string) error {
	examples := folders
	if len(examples) > orgRootFolderExamples {
		examples = examples[:orgRootFolderExamples]
	}
	var tos []string
	for _, f := range examples {
		tos = append(tos, flag+" "+name+targetSep+f)
	}
	if len(tos) == 0 {
		tos = append(tos, flag+" "+name+targetSep+"<folder>")
	}
	return errs.New(errs.InvalidInput, flag+" "+name+" names the store's own records (its "+rowfs.StoreDataDir+"/ folder), which no search, list or read by id here covers; nothing written").
		WithHint("name the folder the row belongs to: " + strings.Join(tos, " or ") + "; lore store folder list --store " + name + " lists the store's folders")
}
