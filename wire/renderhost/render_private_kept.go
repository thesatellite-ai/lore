package renderhost

// render_private_kept.go — the private render after `lore sync` reuses
// its store files when nothing they are made from changed (devco:D-1148,
// bug hunt H-409).
//
// Why: every `lore sync` re-renders the private context (syncrender.go),
// and building a store file lists every row of the store's tables from
// the row files, expands and fits them: 1.2 s of a 1.8 s sync on the
// measured shape A (~9,800 rows), to write the same bytes again when the
// sync brought nothing. A write of the private render keeps what its
// store files were made from next to their hashes:
//
//	a private render that writes (lore render, a sync's re-render)
//	  ─▶ ~/.lore/state/private-render/<sha256(repo)[:16]> (wire.PrivateKeptDir)
//	       inputs  the stores read now (App.StoreKeysNow: the setup, every
//	               store clone's files at HEAD, changed paths and layer refs,
//	               the code branch's layers, the repo's rows and .gitleaks.toml),
//	               lore's version, the repo and store names, the budget and
//	               what LORE.md takes of it
//	       files   each store file's path and sha256 as written
//	the re-render after a sync: same inputs and every file as written
//	  ─▶ the store files are kept: no row read (index.md and the import
//	     lines are planned as always, from the setup)
//	anything else (no kept file, inputs changed, a file edited, removed or
//	added, a store that is not a git clone) ─▶ the full render, as before
//
// Since devco:D-1152 (bug hunt H-413) the kept file also holds what each
// source (a store, or one folder of a store clone; one store file may
// read several) gave the store files: each row's origin and "Other notes"
// bullet and its pinned candidates, with the key of what they were made
// from (App.StoreKeysNow: that source's own tables, plus what every
// source reads: the setup, the shared tables, the names). A sync that
// changed one folder lists that folder's rows, takes the others as kept,
// and builds and fits every store file as a full render does: the same
// bytes, the other folders' rows unread (shape A: 1 of 7 folders, ~9,800
// rows in one store). A source whose rows expanded a reference reads
// other sources' rows, so it is never kept.
//
// The inputs are read before any row, so a change during the render is a
// change for the next one. `lore render`, doctor and the dry run always
// build the files from the rows; the sync's quiet re-render and, since
// devco:D-1152, the refresh after a write and in the SessionStart hook
// (render_private_refresh.go) reuse them.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire"
)

// privateKeptFormat is the layout of a kept file; raise it whenever
// privateKept or the inputs text changes meaning, so an old file is never
// read as a new one.
const privateKeptFormat = 2

// privateKept is one kept file: the inputs the store files were made
// from and each file as written.
type privateKept struct {
	Format int              `json:"format"`
	Inputs string           `json:"inputs"`
	Files  []privateKeptSum `json:"files"`
	// Sources are what each source gave the store files (devco:D-1152).
	Sources []privateKeptSource `json:"sources,omitempty"`
}

// privateKeptSource is privateSourceRows as kept, with the key of what
// it was made from (privateInputs).
type privateKeptSource struct {
	Source  string              `json:"source"`
	Key     string              `json:"key"`
	Origins []string            `json:"origins,omitempty"`
	Notes   []privateKeptNote   `json:"notes,omitempty"`
	Pins    []privateKeptPinRow `json:"pins,omitempty"`
}

// privateKeptNote is one privateNote of a table.
type privateKeptNote struct {
	Table string `json:"table"`
	ID    string `json:"id"`
	Line  string `json:"line"`
}

// privateKeptPinRow is one pinned candidate, the expanded row as its row
// file document (row.Encode).
type privateKeptPinRow struct {
	Table string          `json:"table"`
	Row   json.RawMessage `json:"row"`
}

// keptSourceOf is part as kept; ok is false for a part that is never kept
// (it expanded a reference) or whose rows cannot be encoded.
func keptSourceOf(src store.Source, key string, part privateSourceRows) (privateKeptSource, bool) {
	if part.refs {
		return privateKeptSource{}, false
	}
	out := privateKeptSource{Source: string(src), Key: key, Origins: part.origins}
	for _, t := range privateTables {
		for _, n := range part.notes[t.table] {
			out.Notes = append(out.Notes, privateKeptNote{Table: t.table.String(), ID: n.id, Line: n.line})
		}
		for _, r := range part.pins[t.table] {
			b, err := row.Encode(r)
			if err != nil {
				return privateKeptSource{}, false
			}
			out.Pins = append(out.Pins, privateKeptPinRow{Table: t.table.String(), Row: b})
		}
	}
	return out, true
}

// part is the kept k as listed; ok is false when a row does not decode.
func (k privateKeptSource) part() (privateSourceRows, bool) {
	tables := map[string]row.Table{}
	for _, t := range privateTables {
		tables[t.table.String()] = t.table
	}
	out := privateSourceRows{origins: k.Origins, notes: map[row.Table][]privateNote{}, pins: map[row.Table][]row.Row{}}
	for _, n := range k.Notes {
		t, ok := tables[n.Table]
		if !ok {
			return privateSourceRows{}, false
		}
		out.notes[t] = append(out.notes[t], privateNote{id: n.ID, line: n.Line})
	}
	for _, p := range k.Pins {
		t, ok := tables[p.Table]
		if !ok {
			return privateSourceRows{}, false
		}
		r, err := row.Decode(p.Row)
		if err != nil {
			return privateSourceRows{}, false
		}
		out.pins[t] = append(out.pins[t], r)
	}
	return out, true
}

// privateKeptSum is one store file as written.
type privateKeptSum struct {
	Path string `json:"path"`
	Sum  string `json:"sha256"`
}

// Why a re-render built its files from the rows (LORE_TRACE).
const (
	privateWhyNoFile  = "no kept file"
	privateWhyInputs  = "a store, the setup or a setting changed"
	privateWhyFiles   = "a private file was changed or removed"
	privateWhyUnknown = "the stores cannot be told from git status (a store that is not a git clone)"
)

// privateReuseKey marks a plan that may reuse kept store files; its
// value records what the plan did, for the trace line.
type privateReuseKey struct{}

// privateReuseRec is what a plan under withPrivateReuse did.
type privateReuseRec struct {
	planned bool   // a plan with internal stores ran
	kept    bool   // its store files were kept
	why     string // why they were built from the rows ("" when kept)
	sources int    // sources of the plan's internal stores (a store's folders)
	read    int    // of them, listed from their rows (the rest kept, devco:D-1152)
}

// withPrivateReuse is ctx for the sync's quiet re-render: planPrivate may
// reuse the kept store files (see the file comment).
func withPrivateReuse(ctx context.Context) context.Context {
	return context.WithValue(ctx, privateReuseKey{}, &privateReuseRec{})
}

// privateReuseOf is the record of withPrivateReuse (nil without it).
func privateReuseOf(ctx context.Context) *privateReuseRec {
	rec, _ := ctx.Value(privateReuseKey{}).(*privateReuseRec)
	return rec
}

// privatePlanWritesKey marks a plan whose files are about to be written.
type privatePlanWritesKey struct{}

// withPrivatePlanWrites is ctx for a plan renderPrivateIn writes: only it
// reads the inputs a kept file records (a dry run, doctor and the session
// hook never pay the git status per store clone).
func withPrivatePlanWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, privatePlanWritesKey{}, true)
}

// privatePlanWrites reports withPrivatePlanWrites.
func privatePlanWrites(ctx context.Context) bool {
	on, _ := ctx.Value(privatePlanWritesKey{}).(bool)
	return on
}

// privateTraceLine is the LORE_TRACE line of a sync's re-render started
// at start: kept, or built from the rows and why (counts and times only).
func privateTraceLine(ctx context.Context, start time.Time) string {
	took := time.Since(start).Round(time.Millisecond).String()
	rec := privateReuseOf(ctx)
	switch {
	case rec == nil || !rec.planned:
		return "private render: no internal store, " + took
	case rec.kept:
		return "private render: kept, 0 rows read, " + took
	}
	return fmt.Sprintf("private render: built from the rows (%s), %d of %d sources read, %s", rec.why, rec.read, rec.sources, took)
}

// privateKeptPath is the kept file of the repo at root ("" without a home).
func privateKeptPath(home, root string) string {
	if home == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return filepath.Join(home, filepath.FromSlash(wire.PrivateKeptDir), hex.EncodeToString(sum[:8]))
}

// privateOwnTables are the tables a store file lists of its own store
// (buildPrivateStore); privateSharedTables are the ones a store file
// without a reference reads of any store: the metadata keys its lines
// name (renderMetaKeys), and the setup that names the stores and the
// project. Keep both in step with buildPrivateStore: a table it starts to
// read goes here, or a sync keeps a store file made from old rows
// (TestPrivateKeyTablesMatchTheBuild).
var (
	privateOwnTables = func() []row.Table {
		out := make([]row.Table, len(privateTables))
		for i, t := range privateTables {
			out[i] = t.table
		}
		return out
	}()
	privateSharedTables = []row.Table{schema.TableMetaKeys, schema.TableProjects, schema.TableRepos, schema.TableProjectMembers, schema.TablePolicies}
)

// privateInputs is the inputs text of plan p for the repo at root ("" when
// the stores cannot be told without reading rows) and, per source of p's
// stores, the key of what its rows of a store file are made from
// (devco:D-1152). Called before any row is read, after p's names and
// budget are set.
func (h *Host) privateInputs(ctx context.Context, root string, p *privatePlan, repoName string) (string, map[store.Source]string) {
	keys, ok := h.app.StoreKeysNow(ctx, privateOwnTables, privateSharedTables)
	if !ok {
		return "", nil
	}
	var common strings.Builder
	fmt.Fprintf(&common, "format %d\nlore %s\nhome %s\nrepo %s\nshared %s\n", privateKeptFormat, h.app.BinaryVersion(), h.opts.Home, filepath.Clean(root), keys.Shared)
	fmt.Fprintf(&common, "names %s\x00%s\x00%s\x00%s\n", repoName, p.repoKey, p.projectID, p.dirName)
	b := common.String()
	sourceKeys := map[store.Source]string{}
	for _, s := range p.stores {
		line := fmt.Sprintf("store %s %s", s.stem, strings.Join(s.names(), ","))
		for _, src := range s.sources {
			line += " " + keys.Of[src]
			sourceKeys[src] = sha256Text(common.String() + "source " + string(src) + " " + keys.Of[src])
		}
		b += line + "\n"
	}
	b += fmt.Sprintf("%s %d %d %d\n", policy.KeyContextBudgetInternal, p.setting, p.loreBytes, p.budget)
	return b, sourceKeys
}

// sha256Text is the hex sha256 of s.
func sha256Text(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// loadPrivateKept is the kept file at keptPath; found is false for a
// missing one, and a file of another format reads as kept for no inputs.
func loadPrivateKept(keptPath string) (k privateKept, found bool) {
	raw, err := os.ReadFile(keptPath) // #nosec G304 -- lore's own state file
	if err != nil {
		return privateKept{}, false
	}
	if json.Unmarshal(raw, &k) != nil || k.Format != privateKeptFormat {
		return privateKept{}, true
	}
	return k, true
}

// sourcesFor are the kept sources whose key is still the one of keys.
func (k privateKept) sourcesFor(keys map[store.Source]string) map[store.Source]privateSourceRows {
	out := map[store.Source]privateSourceRows{}
	for _, ks := range k.Sources {
		src := store.Source(ks.Source)
		if want, ok := keys[src]; !ok || want != ks.Key {
			continue
		}
		if part, ok := ks.part(); ok {
			out[src] = part
		}
	}
	return out
}

// filesFor is k's store files for inputs, in the order of paths, when
// every one is on disk as written; why says what differs (found: a kept
// file was read).
func (k privateKept) filesFor(found bool, inputs string, paths []string) (texts []string, why string) {
	if !found {
		return nil, privateWhyNoFile
	}
	if k.Format != privateKeptFormat || k.Inputs != inputs {
		return nil, privateWhyInputs
	}
	if len(k.Files) != len(paths) {
		return nil, privateWhyInputs
	}
	texts = make([]string, len(paths))
	for i, p := range paths {
		if k.Files[i].Path != p {
			return nil, privateWhyInputs
		}
		b, rerr := os.ReadFile(p) // #nosec G304 -- the private render's own file
		if rerr != nil || sha256Text(string(b)) != k.Files[i].Sum {
			return nil, privateWhyFiles
		}
		texts[i] = string(b)
	}
	return texts, ""
}

// keepPrivate records, after a render wrote p's files, what they were
// made from. Best effort: a file not kept only means the next sync
// renders from the rows, as it did before. A plan whose inputs could not
// be told removes an earlier file.
func (h *Host) keepPrivate(root string, p *privatePlan) {
	path := privateKeptPath(h.loreHome(), root)
	if path == "" || p.keptFiles {
		return
	}
	if p.inputs == "" {
		_ = os.Remove(path) // nothing sure to compare with: the next sync renders
		return
	}
	k := privateKept{Format: privateKeptFormat, Inputs: p.inputs}
	for _, f := range p.storeFiles() {
		k.Files = append(k.Files, privateKeptSum{Path: f.path, Sum: sha256Text(f.body)})
	}
	for _, s := range p.stores {
		for _, src := range s.sources {
			part, listed := p.parts[src]
			key, keyed := p.sourceKeys[src]
			if !listed || !keyed {
				continue
			}
			if ks, ok := keptSourceOf(src, key, part); ok {
				k.Sources = append(k.Sources, ks)
			}
		}
	}
	b, err := json.Marshal(k)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	_ = atomicWriteFile(path, b, 0o600)
}

// storeFiles are p's store files (every file but index.md).
func (p *privatePlan) storeFiles() []privateFile {
	if len(p.files) == 0 {
		return nil
	}
	return p.files[:len(p.files)-1] // planPrivate appends index.md last
}

// privateStorePaths are the store file paths of p, in file order.
func (p *privatePlan) privateStorePaths() []string {
	paths := make([]string, len(p.stores))
	for i, s := range p.stores {
		paths[i] = filepath.Join(p.dir, s.stem+privateFileExt)
	}
	return paths
}
