package wire

// leak_refusal.go — the repo's last leak refusal (#226), for `lore leaks
// allow --from-refusal`: every passage a refused commit, push or repo
// write listed, approved in one command with one reason.
//
//	leakCheckDocsAllowed refuses ─▶ <git-common-dir>/lore/leak-refusal.json
//	  (ids and hashes only; replaced by the next refusal)
//	lore leaks allow --from-refusal ─▶ LastLeakRefusal ─▶ one allow per
//	  passage ─▶ ForgetLeakRefusal
//
// Best effort on the write side: a refusal that cannot be saved still
// refuses, and its printed per-finding lines still work.

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/errs"
)

// leakRefusalFile is the file under <git-common-dir>/lore/.
const leakRefusalFile = "leak-refusal.json"

// leakRefusalMode keeps it private to the person (it names internal ids).
const leakRefusalMode = 0o600

// leakRefusalPath is the refusal file of the repo this App runs in; ""
// outside a git repo.
func (a *App) leakRefusalPath(ctx context.Context) string {
	top := whereRepoTop(ctx, a.opts.RepoDir)
	if top == "" {
		return ""
	}
	common, err := gitRun{dir: top, args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}}.output(ctx)
	if err != nil || strings.TrimSpace(string(common)) == "" {
		return ""
	}
	return filepath.Join(strings.TrimSpace(string(common)), "lore", leakRefusalFile)
}

// noteLeakRefusal saves the allowable findings of a refusal of where
// (best effort). A refusal with nothing allowable removes the one kept
// before (#261): --from-refusal approves what the LAST refusal listed,
// never an older refusal's passages the person no longer sees.
func (a *App) noteLeakRefusal(ctx context.Context, where string, fs []leakcheck.Finding) {
	r := leakcheck.NewRefusal(where, fs, where == LeakWhereCommit || where == LeakWherePush, time.Now().UTC())
	if len(r.Passages) == 0 {
		_ = a.ForgetLeakRefusal(ctx) // best effort, as the save is
		return
	}
	file := a.leakRefusalPath(ctx)
	if file == "" {
		return
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil || os.MkdirAll(filepath.Dir(file), 0o750) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), leakRefusalFile+".*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Chmod(tmp.Name(), leakRefusalMode) != nil || os.Rename(tmp.Name(), file) != nil {
		_ = os.Remove(tmp.Name())
	}
}

// LastLeakRefusal implements opssettings.RefusalKeeper: the repo's last
// leak refusal; ok false when none is kept.
func (a *App) LastLeakRefusal(ctx context.Context) (leakcheck.Refusal, bool, error) {
	file := a.leakRefusalPath(ctx)
	if file == "" {
		return leakcheck.Refusal{}, false, nil
	}
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return leakcheck.Refusal{}, false, nil
	}
	if err != nil {
		return leakcheck.Refusal{}, false, errs.FileIO("read the last leak refusal", file, err)
	}
	var r leakcheck.Refusal
	if err = json.Unmarshal(b, &r); err != nil {
		return leakcheck.Refusal{}, false, errs.Wrap(errs.InvalidInput, "the last leak refusal "+file+" is damaged; run the refused command again", err)
	}
	return r, len(r.Passages) > 0, nil
}

// ForgetLeakRefusal implements opssettings.RefusalKeeper: the refusal is
// approved, so a second --from-refusal finds none instead of repeating it.
func (a *App) ForgetLeakRefusal(ctx context.Context) error {
	file := a.leakRefusalPath(ctx)
	if file == "" {
		return nil
	}
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errs.FileIO("remove the approved leak refusal", file, err)
	}
	return nil
}
