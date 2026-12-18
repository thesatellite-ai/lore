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
//	       inputs  the stores read now (App.StoresKeyNow: the setup, every
//	               store clone's HEAD, changed paths and layer refs, the
//	               code branch's layers, the repo's rows and .gitleaks.toml),
//	               lore's version, the repo and store names, the budget and
//	               what LORE.md takes of it
//	       files   each store file's path and sha256 as written
//	the re-render after a sync: same inputs and every file as written
//	  ─▶ the store files are kept: no row read (index.md and the import
//	     lines are planned as always, from the setup)
//	anything else (no kept file, inputs changed, a file edited, removed or
//	added, a store that is not a git clone) ─▶ the full render, as before
//
// The inputs are read before any row, so a change during the render is a
// change for the next one. `lore render`, doctor and the session hook
// always build the files from the rows; only the sync's quiet re-render
// reuses them.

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
	"github.com/thesatellite-ai/lore/wire"
)

// privateKeptFormat is the layout of a kept file; raise it whenever
// privateKept or the inputs text changes meaning, so an old file is never
// read as a new one.
const privateKeptFormat = 1

// privateKept is one kept file: the inputs the store files were made
// from and each file as written.
type privateKept struct {
	Format int              `json:"format"`
	Inputs string           `json:"inputs"`
	Files  []privateKeptSum `json:"files"`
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
	return "private render: built from the rows (" + rec.why + "), " + took
}

// privateKeptPath is the kept file of the repo at root ("" without a home).
func privateKeptPath(home, root string) string {
	if home == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return filepath.Join(home, filepath.FromSlash(wire.PrivateKeptDir), hex.EncodeToString(sum[:8]))
}

// privateInputs is the inputs text of plan p for the repo at root ("" when
// the stores cannot be told without reading rows). Called before any row is
// read, after p's names and budget are set.
func (h *Host) privateInputs(ctx context.Context, root string, p *privatePlan, repoName string) string {
	stores, ok := h.app.StoresKeyNow(ctx)
	if !ok {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "format %d\nlore %s\nhome %s\nrepo %s\nstores %s\n", privateKeptFormat, h.app.BinaryVersion(), h.opts.Home, filepath.Clean(root), stores)
	fmt.Fprintf(&b, "names %s\x00%s\x00%s\x00%s\n", repoName, p.repoKey, p.projectID, p.dirName)
	for _, s := range p.stores {
		fmt.Fprintf(&b, "store %s %s\n", s.stem, strings.Join(s.names(), ","))
	}
	fmt.Fprintf(&b, "%s %d %d %d\n", policy.KeyContextBudgetInternal, p.setting, p.loreBytes, p.budget)
	return b.String()
}

// sha256Text is the hex sha256 of s.
func sha256Text(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// readPrivateKept is the store files kept for inputs, in the order of
// paths, when every one is on disk as written; why says what differs.
func readPrivateKept(keptPath, inputs string, paths []string) (texts []string, why string) {
	raw, err := os.ReadFile(keptPath) // #nosec G304 -- lore's own state file
	if err != nil {
		return nil, privateWhyNoFile
	}
	var k privateKept
	if json.Unmarshal(raw, &k) != nil || k.Format != privateKeptFormat || k.Inputs != inputs {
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
