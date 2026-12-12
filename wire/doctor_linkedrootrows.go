package wire

// doctor_linkedrootrows.go — the doctor warning for rows of this repo's
// project in a store root that the repo's .lore/stores.yaml attaches under
// its org's bare name (devco:D-1090, bug hunt H-353). Up to lore 0.1.91 a
// repo that ran `lore store init --name <org>` and was then linked to
// <org>/<folder> filed every add with no --to in that store's _store/
// root, not the linked folder (the default target answered the bare name, which
// stores.yaml attaches at the root; devco:D-1086 fixed new adds). The
// rows already in the root are named here with the one move that puts
// them where they belong, never moved silently.

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// DoctorCheckLinkedRootRows is the check name.
const DoctorCheckLinkedRootRows DoctorCheck = "linked_rows_in_store_root"

// projectIDField is the field a routed row names its project in.
const projectIDField = "project_id"

// DoctorLinkedRootRows warns once per clashing stores.yaml root entry that
// holds live rows of a routed kind (routeKinds) of this repo's project:
// the entry's bare name is the org's, the org's linked folder is attached
// as "<org>/<folder>" (renameOrgClashes), and those rows belong there.
func (a *App) DoctorLinkedRootRows(ctx context.Context) ([]DoctorFinding, error) {
	top, err := a.repoTop(ctx)
	if err != nil || top == "" {
		return nil, nil //nolint:nilerr // outside a repo there is no stores.yaml to clash with
	}
	cfg, err := readStoresFile(top)
	if err != nil {
		return nil, nil //nolint:nilerr // an unreadable stores.yaml is the stores checks' finding
	}
	raw := rawOrgStores(ctx, a.opts)
	named := renameOrgClashes(raw, top)
	var out []DoctorFinding
	for i, s := range raw {
		if named[i].Name == s.Name || strings.Contains(string(s.Name), targetSep) {
			continue // no clash, or the company folder
		}
		root := slices.IndexFunc(cfg.Stores, func(c attach.Store) bool {
			f := strings.Trim(c.Folder, "/")
			return c.Name == s.Name && (f == "" || f == rowfs.FolderRoot)
		})
		if root < 0 || !slices.Contains(a.Stores(), s.Name) {
			continue // stores.yaml attaches the name at a folder (not the bug's shape), or it is not open
		}
		pid, perr := a.Project(ctx)
		if perr != nil {
			return nil, nil //nolint:nilerr // no project here: no rows of it to find (the project checks report why)
		}
		n, counts, lerr := a.projectRowsIn(ctx, s.Name, pid.String())
		if lerr != nil {
			return nil, lerr
		}
		if n == 0 {
			continue
		}
		from := string(s.Name) + targetSep + rowfs.FolderRoot
		to := string(named[i].Name)
		out = append(out, DoctorFinding{Check: DoctorCheckLinkedRootRows, Level: DoctorWarning, Store: s.Name,
			Message: strconv.Itoa(n) + " row(s) of this repo's project " + pid.String() + " (" + counts + ") are in the root (" + rowfs.StoreDataDir + "/) of store " + string(s.Name) +
				", which .lore/stores.yaml attaches under the org's name; this repo is linked to " + to + ", where adds with no --to now go (lore 0.1.91 and earlier filed them in the root)",
			Fix: "lore move --from " + from + " --to " + to + " --where " + projectIDField + "=" + pid.String() + " --dry-run (then the same with --yes instead of --dry-run)"})
	}
	return out, nil
}

// projectRowsIn counts the live rows of every routed kind in src whose
// project is pid, with a "<table> <n>" summary in table order.
func (a *App) projectRowsIn(ctx context.Context, src store.Source, pid string) (int, string, error) {
	tables := make([]row.Table, 0, len(routeKinds))
	for t := range routeKinds {
		tables = append(tables, t)
	}
	slices.Sort(tables)
	total := 0
	var parts []string
	for _, t := range tables {
		rows, err := a.List(ctx, src, t)
		if err != nil {
			return 0, "", err
		}
		n := 0
		for _, r := range rows {
			if v := r.Fields[projectIDField]; v != nil && v.String() == pid {
				n++
			}
		}
		if n > 0 {
			total += n
			parts = append(parts, string(t)+" "+strconv.Itoa(n))
		}
	}
	return total, strings.Join(parts, ", "), nil
}
