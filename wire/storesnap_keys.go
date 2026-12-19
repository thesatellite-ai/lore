package wire

// storesnap_keys.go — the stores' snapshot read now, split by store, for
// an answer kept per store outside wire (the private render's store
// files, renderhost render_private_kept.go; devco:D-1152, bug hunt H-413).
//
// Why: devco:D-1148 keeps the private render's files when nothing the
// stores give changed, but a sync that brought one row into one folder
// changed the one key of every store, and the render built every store's
// file from the rows again (1.0 s of shape A's 1.8 s sync with a new
// row). A key per store lets the render build only the store that
// changed:
//
//	per clone   git ls-tree -r HEAD (one process) + git status (as before)
//	  a row file of an attached folder's own tables (the caller's list)
//	      ─▶ that folder's key (every store the folder is attached as)
//	  a row file of a shared table of an attached folder (the caller's
//	  list), any other file of an attached folder's data dir (_meta.json)
//	  or of the clone outside every attached folder (lore-org.yaml)
//	      ─▶ the shared key
//	  a row file of any other table ─▶ no key: the caller reads none
//	shared also holds the setup (configStamp), the repo's .gitleaks.toml,
//	the branch view and every clone's layer refs and attached folders
//
// Every store and the shared key equal ⇔ nothing the caller reads of
// the stores changed. ok is false when it cannot be told from git alone
// (a store that is not a git clone, a clone git cannot read).

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// StoreKeys is StoreKeysNow's answer.
type StoreKeys struct {
	// Shared changes with anything every store's answer may read.
	Shared string
	// Of is each attached store's own key (the repo store has none).
	Of map[store.Source]string
}

// StoreKeysNow keys what the attached stores give a read that lists own
// tables of one store and reads shared tables of any store (see the file
// comment). Everything is read now, never from the App's memo.
func (a *App) StoreKeysNow(ctx context.Context, own, shared []row.Table) (StoreKeys, bool) {
	st, err := a.hookRowsState(ctx) // the setup only
	if err != nil {
		return StoreKeys{}, false
	}
	type folder struct {
		data    string // the folder's data dir in its clone ("client", "_store")
		sources []store.Source
	}
	clones := map[string]map[string]*folder{} // clone dir ─▶ data dir ─▶ folder
	for _, name := range st.eng.Stores() {
		if name == store.SourceRepo {
			continue // its rows are in configStamp
		}
		gb := gitOf(st.byName[name])
		if gb == nil || !gb.CloneMode() || gb.RowFolder() == nil {
			return StoreKeys{}, false
		}
		data := strings.Trim(gb.RowFolder().DataPath(), "/")
		if clones[gb.Dir()] == nil {
			clones[gb.Dir()] = map[string]*folder{}
		}
		f := clones[gb.Dir()][data]
		if f == nil {
			f = &folder{data: data}
			clones[gb.Dir()][data] = f
		}
		f.sources = append(f.sources, name)
	}
	ownT, sharedT := tableSet(own), tableSet(shared)
	var sh strings.Builder
	sh.WriteString("config " + a.configStamp() + "\n")
	of := map[store.Source]*strings.Builder{}
	for _, dir := range slices.Sorted(maps.Keys(clones)) {
		folders := clones[dir]
		datas := slices.Sorted(maps.Keys(folders))
		// longest data dir first: a folder inside another (a root folder
		// "." holds the others' paths) takes its own paths
		slices.SortStableFunc(datas, func(x, y string) int { return len(y) - len(x) })
		sh.WriteString("clone " + dir + "\n")
		for _, d := range slices.Sorted(maps.Keys(folders)) {
			names := make([]string, len(folders[d].sources))
			for i, s := range folders[d].sources {
				names[i] = string(s)
			}
			sh.WriteString("folder " + d + " " + strings.Join(names, ",") + "\n")
		}
		c, ok := readCloneSnap(ctx, dir)
		if !ok {
			return StoreKeys{}, false
		}
		sh.WriteString("refs " + c.Refs + "\n")
		// route puts one path's line in the key it belongs to
		route := func(p, line string) {
			use, _ := storeFileUseOf(p)
			if use == storeFileInert {
				return // a purge record, a starter file: no read reads it (devco:D-1154)
			}
			for _, d := range datas {
				rel, in := dataRel(p, d)
				if !in {
					continue
				}
				table, _, isRow := strings.Cut(rel, "/")
				switch {
				case !isRow:
					sh.WriteString(line) // a folder file (_meta.json): its identity and format
				case ownT[table]:
					for _, s := range folders[d].sources {
						if of[s] == nil {
							of[s] = &strings.Builder{}
						}
						of[s].WriteString(line)
					}
				case sharedT[table]:
					sh.WriteString(line)
				}
				return // a row of another table: never read
			}
			// outside every attached folder. devco:D-1154 (bug hunt H-416):
			// a row of a folder the repo does not attach was a change of
			// every source's key, so a teammate's note in any other folder
			// of the store built every store file from the rows again; its
			// own tables are listed per attached source only, and only its
			// shared tables (the setup, keys, policies) may reach a file
			switch t := rowTableOf(p); {
			case use == storeFileRow && !sharedT[t]:
				return
			case use == storeFileFolder:
				return // another folder's identity: which folders attach is the setup's (configStamp)
			}
			sh.WriteString(line) // the org file (lore-org.yaml), the marker, a shared table's row
		}
		if c.Head != "" {
			out, lerr := gitRun{dir: dir, args: []string{"-c", "core.quotePath=false", "ls-tree", "-r", "-z", "--full-tree", c.Head}}.output(ctx)
			if lerr != nil {
				return StoreKeys{}, false
			}
			for _, ent := range bytes.Split(out, []byte{0}) {
				meta, p, found := strings.Cut(string(ent), "\t")
				if !found {
					continue
				}
				route(p, p+" "+meta+"\n")
			}
		}
		for _, p := range c.Dirty {
			route(p, "dirty "+p+" "+fileStamp(filepath.Join(dir, filepath.FromSlash(p)))+"\n")
		}
	}
	view, err := json.Marshal(a.snapView(ctx))
	if err != nil {
		return StoreKeys{}, false
	}
	sh.WriteString("view " + string(view) + "\n")
	if top := gitTopOf(a.projectDir()); top != "" {
		sh.WriteString("gitleaks " + fileStamp(filepath.Join(top, repoGitleaksFile)) + "\n")
	}
	keys := StoreKeys{Shared: hashHex(sh.String()), Of: map[store.Source]string{}}
	for _, folders := range clones {
		for _, f := range folders {
			for _, s := range f.sources {
				text := ""
				if b := of[s]; b != nil {
					text = b.String()
				}
				keys.Of[s] = hashHex(string(s) + "\n" + text)
			}
		}
	}
	return keys, true
}

// tableSet is ts by name.
func tableSet(ts []row.Table) map[string]bool {
	out := make(map[string]bool, len(ts))
	for _, t := range ts {
		out[t.String()] = true
	}
	return out
}

// dataRel is clone path p relative to the data dir data ("." holds every
// path); in is false for a path outside it.
func dataRel(p, data string) (rel string, in bool) {
	if data == "" || data == "." {
		return p, true
	}
	rel, in = strings.CutPrefix(p, data+"/")
	return rel, in
}
