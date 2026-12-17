package wire

// hostbase_doctor_linkstrays.go — store rows copied into a linked repo's
// .lore/data (devco:D-1120, H-382). lore 0.1.98's `lore fix --all
// --migrate` read a linked client repo's old 0.1.17 .lore/lore.db (which
// holds the store's rows that repo's reads cached) and wrote 164 task_lists
// and 8 actors from it into the repo's .lore/data, untracked. The cause is
// fixed in migrate (repoDBStale); this check finds the copies it left and
// `lore doctor --fix` takes them out, keeping a backup:
//
//	linked repo (own or client) whose linked folder is open here
//	  ─▶ each live NOTE row file of .lore/data (a kind a bulk move takes:
//	     tasks, task lists, memories, rules, …) git does not track, whose
//	     id the linked folder holds, and whose copy here is not newer than
//	     the store's (same fields, or an HLC no later than the store copy's)
//	        ─▶ a stray: plain doctor warns with the count (and the other
//	           linked-repo checks wait for the next run, so they never
//	           offer to move the strays into the store)
//	        ─▶ doctor --fix copies each file to
//	           <lore home>/trash/stray-rows/<time>-<repo>/ with a
//	           manifest.json, then removes it
//	  ─▶ a copy here newer than the store's: named, never touched
//	  ─▶ committed files, rows the folder does not hold, and rows that are
//	     no note (actors, the project and repos rows, tags, policies: what
//	     lore init and a link leave, untracked too while /.lore/ is out of
//	     git): not this check's (D-736 removes those once no note is left,
//	     in the same doctor --fix run; D-729 names the notes the folder
//	     lacks)

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// doctorLinkedStraysWarning is the plain doctor line; %[1]s counts the
// rows, %[2]s is the linked folder.
const doctorLinkedStraysWarning = "store rows in a linked repo's .lore/data: this repo is linked to %[2]s, but its .lore/data holds %[1]s of notes copied from the store (git does not track them, and %[2]s holds each one, as new or newer); an older lore's migrate wrote them from .lore/lore.db. Back them up and remove them with: lore doctor --fix"

// strayNewerLine names a candidate kept because its copy here is newer;
// %[1]s is "<table>/<id>", %[2]s the linked folder.
const strayNewerLine = "%[1]s stays in .lore/data: %[2]s holds it too, but the copy here is newer; lore doctor --fix leaves it alone (compare them with lore show --id %[3]s)"

// strayTrashDir is the folder under the lore home the fix backs strays up to.
const strayTrashDir = "trash/stray-rows"

// strayManifestName is the manifest file of one backup.
const strayManifestName = "manifest.json"

// strayManifest is what one backup holds (manifest.json): enough to put
// every file back by hand.
type strayManifest struct {
	Repo     string             `json:"repo"`
	LinkedTo string             `json:"linked_to"`
	At       string             `json:"at"`
	Why      string             `json:"why"`
	Files    []strayManifestRow `json:"files"`
}

// strayManifestRow is one backed-up file.
type strayManifestRow struct {
	Path   string `json:"path"` // slash path from the repo top (.lore/data/...)
	Table  string `json:"table"`
	ID     string `json:"id"`
	HeldBy string `json:"held_by"` // the store that holds the row
	SHA256 string `json:"sha256"`
}

// strayRow is one store copy found in the repo.
type strayRow struct {
	Key    store.Key
	Rel    string // slash path from the repo top
	HeldBy store.Source
}

// strayPlan is what the check found.
type strayPlan struct {
	Strays []strayRow
	Kept   []string
}

// linkedStraysHere finds the strays of the linked repo this command runs
// in; ok is false when the check does not apply (no link, or the linked
// folder is not open in this command).
func (a *App) linkedStraysHere(ctx context.Context, eng *engine.Engine) (top, name string, plan strayPlan, ok bool, err error) {
	top = a.ownLinkedTop(ctx)
	if top == "" {
		return "", "", plan, false, nil
	}
	name = a.linkedFolderTarget(ctx, top)
	to, open := a.linkedFolderSource(ctx, eng, name)
	if !open {
		return "", "", plan, false, nil
	}
	files, err := readLinkedRowFiles(top)
	if err != nil || len(files) == 0 {
		return "", "", plan, false, err
	}
	tracked, err := strayTrackedFiles(ctx, top)
	if err != nil {
		return "", "", plan, false, err
	}
	for _, f := range files {
		rel := path.Join(dataDirRel, rowfs.RowPath(f.Key.Table, f.Key.ID))
		if f.Deleted || tracked[rel] || !isLeftoverNote(string(f.Key.Table)) {
			continue
		}
		_, here, gerr := eng.Get(ctx, engine.Ref{Store: store.SourceRepo, Table: f.Key.Table, ID: f.Key.ID})
		if gerr != nil {
			continue
		}
		held, there, found := strayHolder(ctx, eng, to, f.Key)
		if !found {
			continue
		}
		if !sameOrOlder(here, there) {
			plan.Kept = append(plan.Kept, fmt.Sprintf(strayNewerLine, f.path(), name, f.Key.ID.String()))
			continue
		}
		plan.Strays = append(plan.Strays, strayRow{Key: f.Key, Rel: rel, HeldBy: held})
	}
	return top, name, plan, true, nil
}

// strayHolder is the store that holds k live (the linked folder), with its
// copy. An actor may live in any store the repo reads (an org keeps actors
// in its company folder, D-486); the check passes notes only, but the
// lookup stays general.
func strayHolder(ctx context.Context, eng *engine.Engine, to store.Source, k store.Key) (store.Source, row.Row, bool) {
	get := func(in store.Source) (row.Row, bool) {
		src, r, err := eng.Get(ctx, engine.Ref{Store: in, Table: k.Table, ID: k.ID})
		return r, err == nil && src == in && !r.Deleted
	}
	if r, ok := get(to); ok {
		return to, r, true
	}
	if k.Table != schema.TableActors {
		return "", row.Row{}, false
	}
	for _, s := range eng.Stores() {
		if s == store.SourceRepo || s == store.SourceMachine || s == to {
			continue
		}
		if r, ok := get(s); ok {
			return s, r, true
		}
	}
	return "", row.Row{}, false
}

// sameOrOlder reports whether the repo copy here adds nothing to the
// store's copy there: the same fields, or an edit stamp no later than the
// store's (the engine reads the store's copy then anyway).
func sameOrOlder(here, there row.Row) bool {
	if here.HLC.Compare(there.HLC) <= 0 {
		return true
	}
	if len(here.Fields) != len(there.Fields) {
		return false
	}
	for k, v := range here.Fields {
		w, ok := there.Fields[k]
		if !ok || !(value.Equal(v, w) || fmt.Sprint(v) == fmt.Sprint(w)) {
			return false
		}
	}
	return true
}

// strayTrackedFiles is the set of .lore/data paths git tracks at top (slash,
// from the top).
func strayTrackedFiles(ctx context.Context, top string) (map[string]bool, error) {
	out, err := gitRun{dir: top, args: []string{"ls-files", "-z", "--full-name", "--", dataDirRel}}.output(ctx)
	if err != nil {
		return nil, errs.Prefix("list the tracked files of "+dataDirRel, err)
	}
	set := map[string]bool{}
	for p := range strings.SplitSeq(string(out), "\x00") {
		if p != "" {
			set[p] = true
		}
	}
	return set, nil
}

// doctorLinkedStrays is the D-1120 check (see the file comment). It
// returns true when strays are still in .lore/data after it (a plain
// doctor): the other linked-repo checks then wait, so they never offer a
// move or removal plan that counts the strays as the repo's own notes.
func (a *App) doctorLinkedStrays(ctx context.Context, fix bool, warn, fixed func(string)) bool {
	eng, err := a.Engine(ctx)
	if err != nil {
		return false
	}
	top, name, plan, ok, err := a.linkedStraysHere(ctx, eng)
	if err != nil {
		warn("could not read this repo's .lore/data for store rows: " + err.Error())
		return false
	}
	if !ok {
		return false
	}
	for _, k := range plan.Kept {
		warn(k)
	}
	if len(plan.Strays) == 0 {
		return false
	}
	if !fix {
		warn(fmt.Sprintf(doctorLinkedStraysWarning, plural(len(plan.Strays), "row"), name))
		return true
	}
	line, err := a.fixLinkedStrays(ctx, top, name, plan.Strays)
	if err != nil {
		warn("lore doctor --fix could not remove the store rows from this repo's .lore/data: " + err.Error() + "; run lore doctor --fix again")
		return true
	}
	fixed(line)
	return false
}

// fixLinkedStrays backs strays up under the lore home (with a manifest),
// then removes them from .lore/data. It returns the line doctor prints.
func (a *App) fixLinkedStrays(ctx context.Context, top, name string, strays []strayRow) (string, error) {
	now := time.Now().UTC()
	dir := filepath.Join(a.opts.Home, filepath.FromSlash(strayTrashDir), now.Format("20060102T150405Z")+"-"+filepath.Base(top))
	m := strayManifest{Repo: top, LinkedTo: name, At: now.Format(time.RFC3339),
		Why: "store rows an older lore's migrate copied from .lore/lore.db into this linked repo's .lore/data (devco:D-1120); the store holds each one"}
	for _, s := range strays {
		src := filepath.Join(top, filepath.FromSlash(s.Rel))
		b, err := os.ReadFile(src) //nolint:gosec // a row file under the repo's .lore/data
		if err != nil {
			return "", errs.FileIO("read a stray row file", src, err)
		}
		dst := filepath.Join(dir, filepath.FromSlash(s.Rel))
		if err := os.MkdirAll(filepath.Dir(dst), cacheDirMode); err != nil {
			return "", errs.FileIO("create the backup folder", filepath.Dir(dst), err)
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			return "", errs.FileIO("back up a stray row file", dst, err)
		}
		sum := sha256.Sum256(b)
		m.Files = append(m.Files, strayManifestRow{Path: s.Rel, Table: string(s.Key.Table), ID: s.Key.ID.String(), HeldBy: string(s.HeldBy), SHA256: hex.EncodeToString(sum[:])})
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", errs.Wrap(errs.Internal, "encode the stray rows manifest", err)
	}
	if err := os.WriteFile(filepath.Join(dir, strayManifestName), append(raw, '\n'), 0o600); err != nil {
		return "", errs.FileIO("write the stray rows manifest", dir, err)
	}
	keys := make([]store.Key, 0, len(strays))
	for _, s := range strays {
		keys = append(keys, s.Key)
	}
	removed, err := removeAdopted(top, keys)
	if err != nil {
		return "", err
	}
	pruneEmptyDirs(filepath.Join(top, filepath.FromSlash(dataDirRel)))
	if st, serr := a.state(ctx); serr == nil {
		if _, rerr := st.eng.Refresh(ctx, store.SourceRepo); rerr != nil {
			return "", rerr
		}
	}
	return fmt.Sprintf("this linked repo's .lore/data: removed %s copied from %s (it holds each one); backup and %s in %s", plural(len(removed), "store row"), name, strayManifestName, dir), nil
}
