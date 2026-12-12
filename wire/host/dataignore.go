package host

// dataignore.go — lore's row files must reach git (OWNERQ-9 / G-DECIDE-9,
// v0.1.17 sync_wire.go ensureDataNotIgnored): when a repo's own ignore
// rules hide a file under .lore/data (`*.json`, `_*`, `snapshots/`), the
// git wiring appends a re-include block to the project's .gitignore and
// checks again; an edit that re-included nothing (the whole .lore/ folder
// is excluded) is undone, so .gitignore only changes when it helps.
// `lore sync` then fails closed with E_SYNC_DATA_IGNORED (exit 23, nothing
// pushed) while any row file stays ignored: teammates would silently miss
// those rows.
//
// One rule decides (dataignore.IgnoredRowFiles, devco:D-1081, D-1083):
// only lore files that exist under this repo's own .lore/data count, and
// every list names those real files. A repo whose rows do not live there
// (no data folder, or linked to a store: every write with no --to goes to
// the store) has nothing git could leave out, so an ignored .lore/ there
// blocks no sync, whatever it still holds (init's _meta.json, bookkeeping
// rows, tombstones, entity_tags links left by moves): the commit hook
// already treated it as private to this machine, and `lore sync` refused,
// naming those files, and pushed not even the linked store (issue #271).
//
//	probes (_meta.json, _purged.json, <table>/<id>.json per synced table)
//	  ─▶ git check-ignore -v ─▶ none: done
//	  ─▶ some: re-include block in .gitignore ─▶ check again ─▶ nothing
//	     re-included: restore .gitignore ─▶ what is still ignored, with
//	     the rule responsible
//
// The probes, the check-ignore call and the OS clutter list live in
// adapters/dataignore, shared with `lore doctor`'s [sync] section.

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/dataignore"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/wire"
)

// dataRel is the committed data folder, relative to the project root.
const dataRel = dataignore.DataRel

// dataIgnoreMarker names lore's re-include block in .gitignore (the
// v0.1.17 block marker, so both binaries keep one block).
const dataIgnoreMarker = gitBlockMarker

// dataUnignoreLines re-include lore's data folder. A negation cannot
// re-include a file whose parent folder is excluded (`.lore/`): that case
// is reported instead.
func dataUnignoreLines() []string {
	out := []string{"!" + dataRel + "/", "!" + dataRel + "/**"}
	for _, p := range dataignore.OSJunkPatterns { // OS clutter stays ignored (the later rule wins)
		out = append(out, dataRel+"/**/"+p)
	}
	// a dead writer's tmp file stays ignored too (wire.DataTmpLine)
	return append(out, wire.DataTmpLine)
}

// maxIgnoredShown caps the ignored paths an error lists (a whole excluded
// folder hides every table; the first few name the rule).
const maxIgnoredShown = 5

// ignoredData maps each lore file kind git ignores in root (its probe
// path) to the rule responsible ("<source>:<line>:<pattern>"): what the
// re-include step tries to fix, a kind with no file yet included. A root
// whose rows do not live in its data folder (none, or linked: the one
// rule, dataignore.IgnoredRowFiles) has no kind to fix, so its .gitignore
// is never rewritten (devco:D-1081, D-1083).
func ignoredData(ctx context.Context, root string, linked dataignore.LinkedFunc) (map[string]string, error) {
	if !wire.HoldsLoreData(root) {
		return nil, nil
	}
	hit, err := dataignore.Ignored(ctx, root, nil)
	if err != nil || len(hit) == 0 || dataignore.IsLinked(ctx, linked) {
		return nil, err
	}
	return hit, nil
}

// ignoredRowFiles is what git leaves out of root right now: real lore
// files only, each as "path (ignored by rule)", sorted (the one rule,
// dataignore.IgnoredRowFiles).
func ignoredRowFiles(ctx context.Context, root string, linked dataignore.LinkedFunc) ([]string, error) {
	hit, err := dataignore.IgnoredRowFiles(ctx, root, dataRel, linked)
	if err != nil {
		return nil, err
	}
	still := make([]string, 0, len(hit))
	for p, rule := range hit {
		still = append(still, p+" (ignored by "+rule+")")
	}
	sort.Strings(still)
	return still, nil
}

// loreDirIgnoreRule is the rule that makes git ignore the .lore folder of
// the project at root, as "<source>:<line>:<pattern>" (".gitignore:1:.lore/"),
// or "" when none does or git could not say (devco D-513: the private
// project's notice names it).
func loreDirIgnoreRule(ctx context.Context, root string) string {
	hit, err := dataignore.Ignored(ctx, root, []string{loreDirRel})
	if err != nil {
		return ""
	}
	return hit[loreDirRel]
}

// loreDirRel is the project's .lore folder as git check-ignore names it.
const loreDirRel = ".lore"

// restoreGitignore puts root's .gitignore back as it was before the block
// was added (existed false: it did not exist), inside root only.
func restoreGitignore(root string, original []byte, existed bool) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	if existed {
		err = r.WriteFile(gitignoreName, original, gitignoreMode)
	} else {
		err = r.Remove(gitignoreName)
	}
	return errors.Join(err, r.Close())
}

// EnsureDataNotIgnored is the re-include step (see the file comment): it
// returns whether .gitignore changed and the real lore files that stay
// ignored, each as "path (ignored by rule)", sorted. linked reports
// whether the repo is linked to a store (nil: not linked).
func EnsureDataNotIgnored(ctx context.Context, root string, linked dataignore.LinkedFunc) (bool, []string, error) {
	ignored, err := ignoredData(ctx, root, linked)
	if err != nil {
		return false, nil, err
	}
	if len(ignored) == 0 {
		still, serr := ignoredRowFiles(ctx, root, linked) // a rule no probe matches (a name pattern)
		return false, still, serr
	}
	gi := filepath.Join(root, gitignoreName)
	original, rerr := os.ReadFile(filepath.Clean(gi))
	existed := rerr == nil
	if rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		return false, nil, errs.Wrap(errs.Internal, "read "+gitignoreName, rerr)
	}
	before := len(ignored)
	if berr := ensureFileBlock(gi, dataIgnoreMarker, dataUnignoreLines()); berr != nil {
		return false, nil, berr
	}
	now, _ := os.ReadFile(filepath.Clean(gi))
	changed := !bytes.Equal(now, original)
	if ignored, err = ignoredData(ctx, root, linked); err != nil {
		return changed, nil, err
	}
	if changed && len(ignored) >= before {
		if err = restoreGitignore(root, original, existed); err != nil {
			return true, nil, errs.Wrap(errs.Internal, "restore "+gitignoreName, err)
		}
		changed = false
	}
	still, err := ignoredRowFiles(ctx, root, linked)
	return changed, still, err
}

// stillIgnoredData is the real lore files git leaves out of root: after
// the re-include step when fix is set, else as the rules stand. None in a
// root whose rows do not live in its data folder (devco:D-1081, D-1083).
func stillIgnoredData(ctx context.Context, root string, fix bool, linked dataignore.LinkedFunc) ([]string, error) {
	if fix {
		_, still, err := EnsureDataNotIgnored(ctx, root, linked)
		return still, err
	}
	return ignoredRowFiles(ctx, root, linked)
}

// dataIgnoredError is `lore sync`'s refusal while row files stay ignored.
func dataIgnoredError(still []string) error {
	shown := still
	more := ""
	if len(still) > maxIgnoredShown {
		shown = still[:maxIgnoredShown]
		more = "\n  and " + strconv.Itoa(len(still)-maxIgnoredShown) + " more"
	}
	return errs.New(errs.SyncDataIgnored, "git ignores lore data, so teammates would not receive it; nothing was pushed:\n  "+strings.Join(shown, "\n  ")+more).
		WithHint("change that rule so " + dataRel + "/ is not excluded (a negation cannot re-include files inside an ignored folder), then run `lore sync` again")
}
