package wire

// hooksecrets_kept.go — what the secret check of the commit hooks reads
// from the stores, kept between commands (devco:D-1106, hunt H-370).
//
// Why: `lore check leaks` (the pre-commit and the commit-msg hook) built
// its secret scanner from every attached store's secret rules and read the
// linked folder's allows through a full open of the App: every store
// opened, its cache refreshed, its branch layers read. On a team store of
// the real shape that open was most of a warm hook's ~7 s on a laptop,
// though the rules and allows change a few times a year. They are kept
// with a snapshot of what they were read from (storesnap.go):
//
//	same snapshot                  the kept rules and allows, no store opened
//	only other rows changed        kept, with the new snapshot
//	secret rules or allows changed,
//	a folder or store file changed,
//	a layer moved under a layered
//	read, the config changed       read again from the open stores
//
// A store that is not a git clone (a folder store), or a repo lore is not
// set up in, is read as before and never kept.

import (
	"bytes"
	"context"
	"encoding/gob"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/scanner/gitleaks"
	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/logic/scan"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// hookSecretsPrefix starts the kept file's name in the leak cache folder,
// one per repo (the folder's pruning keeps it with the leak files).
const hookSecretsPrefix = "secrets-"

// hookSecretsFormat is the layout of a kept file; raise it whenever
// hookSecretsKept or what it holds changes.
const hookSecretsFormat = 1

// hookSecretsKept is one kept file.
type hookSecretsKept struct {
	Format  int
	Scope   string
	Snap    storeSnap
	Layered bool
	// RepoTop is the folder whose .gitleaks.toml the scanner reads.
	RepoTop string
	Rules   []keptRule
	// Linked is the linked folder's allows (linkedAllows), LinkedHome
	// the folder as a person names it.
	Linked     []keptAllow
	LinkedHome string
	// LayerRefs are the branch layer refs the read went through, by clone
	// folder (stateLayerRefs); LayerRefsKept says they were recorded.
	// devco:D-1126: a move of another layer keeps the file, a move of a
	// read layer keeps it unless it changed a rule or an allow.
	LayerRefs     map[string]map[string]string
	LayerRefsKept bool
}

// keptRule is a ruleEntry as the file keeps it.
type keptRule struct {
	Store store.Source
	Level policy.Level
	Row   gitleaks.RuleRow
}

// keptAllow is a scan.Allow as the file keeps it.
type keptAllow struct {
	RowID     string
	Field     string
	RuleID    string
	MatchHash uint32
}

// hookSecretInputs are the scanner and the linked folder's allows of the
// commit check, kept or read from the open stores. setUp is true when lore
// is known to be set up here (the kept file is written only after the
// stores opened, and is used only while nothing it was read from changed),
// so a refusal's hint knows `lore secrets allow` saves without opening the
// stores to ask (secretsAllowSaves, devco:D-1107); false is "not known".
func (a *App) hookSecretInputs(ctx context.Context) (sc scan.Scanner, linked linkedAllowSet, setUp bool, err error) {
	scope := hashHex("format 1\nrepo " + a.projectDir())
	path := filepath.Join(a.opts.Home, cacheDir, leakRowsCacheDir, hookSecretsPrefix+scope[:32]+".gob")
	// devco:D-1126: LORE_TRACE=1 says whether the rules were kept or read
	// from the open stores, why, and how long the read (the store open
	// with it) took, so a slow first commit on a laptop splits the store
	// open from the leak index build
	trace, start := leakTrace(os.Stderr), time.Now()
	why := leakWhyNoFile
	if k, ok := readHookSecrets(path, scope); ok {
		d, snapWhy := a.snapCompareWhy(ctx, k.Snap)
		why = snapWhy
		if snapWhy == "" && !d.Same && !hookSecretsStillHold(ctx, &k, d) {
			why = "a rule, an allow, a store file or a read branch layer changed"
		}
		if why == "" {
			kept, kerr := k.scanner(ctx)
			if kerr == nil {
				if !d.Same {
					k.Snap = d.Now
					writeHookSecrets(path, k)
				}
				trace("secret rules: kept")
				return kept, k.linked(), true, nil
			}
			why = "the kept rules could not be compiled"
		}
	}
	defer func() {
		trace("secret rules: read from the open stores (" + why + "), " + time.Since(start).Round(time.Millisecond).String())
	}()
	dirs, layered, cacheable := a.leakCloneDirs(ctx) // opens the stores (a repo lore is not set up in fails here)
	var snaps []string                               // the clones to snapshot, only when the rules can be kept
	if cacheable {
		snaps = dirs
	}
	a.checkStoresAtOnce(ctx, snaps)
	var snap storeSnap
	if cacheable {
		snap, cacheable = a.snapBuild(ctx, dirs)
	}
	sc, err = a.HookScanner(ctx)
	if err != nil {
		return nil, linkedAllowSet{}, false, err
	}
	linked = a.linkedAllows(ctx)
	if !cacheable {
		return sc, linked, false, nil
	}
	st, err := a.hookRowsState(ctx) // rule rows are read from the row files (ruleRows)
	if err != nil {
		return sc, linked, false, nil // HookScanner's fallback for a repo lore is not set up in: nothing to keep
	}
	backends, folders := hookSecretStores(st) // the rules HookScanner read (hookreadonly.go)
	entries, _, err := ruleRows(ctx, backends, folders)
	if err != nil {
		return sc, linked, true, nil
	}
	k := hookSecretsKept{Format: hookSecretsFormat, Scope: scope, Snap: snap, Layered: layered, RepoTop: st.repoTop, LinkedHome: linked.home}
	k.LayerRefs, k.LayerRefsKept = stateLayerRefs(ctx, st)
	for _, e := range entries {
		k.Rules = append(k.Rules, keptRule{Store: e.store, Level: e.level, Row: e.row})
	}
	for _, al := range linked.entries {
		k.Linked = append(k.Linked, keptAllow{RowID: al.RowID.String(), Field: al.Field, RuleID: al.RuleID, MatchHash: al.MatchHash})
	}
	writeHookSecrets(path, k)
	return sc, linked, true, nil
}

// hookSecretsStillHold reports whether the kept rules and allows hold over
// the changes d names: only row files of other tables changed, in the
// clones and in the branch layers the read went through (a move of a
// layer it never read changes nothing; devco:D-1126). It brings k's layer
// refs up to date when they hold.
func hookSecretsStillHold(ctx context.Context, k *hookSecretsKept, d snapDelta) bool {
	moves, refs, why := layerMoves(keptLayers{k.Layered, k.LayerRefsKept, k.LayerRefs}, d.RefsMoved)
	if why != "" {
		return false
	}
	ruleOrAllow := func(p string) bool {
		_, rel, ok := rowfs.LayoutStore.SplitRowPath(p)
		if !ok {
			// a store or folder file: which rules attach may have changed,
			// unless no read reads it (a purge record, a starter file;
			// devco:D-1154, storefileuse.go)
			use, _ := storeFileUseOf(p)
			return use != storeFileInert
		}
		table, _, _ := rowfs.ParseRowPath(rel)
		return table == schema.TableSecretRules || table == schema.TableSecretAllows
	}
	for _, paths := range d.Paths {
		if slices.ContainsFunc(paths, ruleOrAllow) {
			return false
		}
	}
	for _, m := range moves {
		paths, _, ok := leakLayerFiles(ctx, m)
		if !ok || slices.ContainsFunc(paths, ruleOrAllow) {
			return false
		}
	}
	k.LayerRefs = refs
	return true
}

// scanner is the hook scanner over the kept rules: the same build as
// HookScanner's (the rule rows resolved for a shared commit, the repo's
// .gitleaks.toml read now).
func (k hookSecretsKept) scanner(ctx context.Context) (scan.Scanner, error) {
	entries := make([]ruleEntry, 0, len(k.Rules))
	for _, r := range k.Rules {
		entries = append(entries, ruleEntry{store: r.Store, level: r.Level, row: r.Row})
	}
	s := &liveScanner{repoDir: k.RepoTop, fixed: entries, hasFixed: true}
	if err := s.refresh(ctx, false); err != nil {
		return nil, err
	}
	return s, nil
}

// linked is the kept linked allows; an entry whose id no longer parses
// is left out (fewer allows, never more).
func (k hookSecretsKept) linked() linkedAllowSet {
	out := linkedAllowSet{home: k.LinkedHome}
	for _, al := range k.Linked {
		var id ids.AnyID // a file entry has none (allowOfRow)
		if al.RowID != "" {
			parsed, err := ids.ParseAny(al.RowID)
			if err != nil {
				continue
			}
			id = parsed
		}
		out.entries = append(out.entries, scan.Allow{RowID: id, Field: al.Field, RuleID: al.RuleID, MatchHash: al.MatchHash})
	}
	return out
}

// readHookSecrets reads the file kept at path for scope.
func readHookSecrets(path, scope string) (hookSecretsKept, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return hookSecretsKept{}, false
	}
	var k hookSecretsKept
	if err := gob.NewDecoder(bytes.NewReader(b)).Decode(&k); err != nil || k.Format != hookSecretsFormat || k.Scope != scope {
		return hookSecretsKept{}, false
	}
	return k, true
}

// writeHookSecrets keeps k at path (best effort, like writeLeakRowsFile).
func writeHookSecrets(path string, k hookSecretsKept) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(k); err != nil {
		return
	}
	if writeFileAtomic(path, buf.Bytes(), 0o600) == nil { // best effort: the next call reads the stores again
		pruneLeakRowsFiles(filepath.Dir(path), leakRowsKeep)
	}
}
