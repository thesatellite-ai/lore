package wire

// storesnap_now.go — the stores' snapshot read now, for an answer kept
// outside wire (the private render's kept files, renderhost
// render_private_kept.go; devco:D-1148, bug hunt H-409).
//
// Why: after every `lore sync` the private render listed every row of
// the internal stores' tables from the row files (1.2 s of a 1.8 s sync
// on the measured shape A) to write the same files again. The snapshot
// the leak index keeps (storesnap.go) tells, from files and one `git
// status` per store clone, whether anything a store gives changed; a
// render that keeps it next to its files can skip the rows when it did
// not.

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"sort"
)

// Trace is the LORE_TRACE=1 line printer of a step outside wire (counts
// and timings only, never row content); a no-op when tracing is off.
func Trace(w io.Writer) func(string) { return leakTrace(w) }

// StoresKeyNow is a key of everything the attached stores give a read:
// the setup (configStamp: the lore home's files, the repo's git config,
// .lore files and row files, the LORE_* variables a read depends on), the
// repo's .gitleaks.toml (the output scanner's allows), and every store
// clone's snapshot (HEAD, each changed or untracked path with its size
// and time, the layer refs) with the code branch's view of the layers.
// Everything is read now, never from the App's memo: a sync that ran on
// this App moved the clones after the memo was taken. ok is false when it
// cannot be told from files and git status alone (a store that is not a
// git clone, a clone git cannot read): the caller reads the rows.
func (a *App) StoresKeyNow(ctx context.Context) (string, bool) {
	dirs, _, cacheable := a.leakCloneDirs(ctx)
	if !cacheable {
		return "", false
	}
	s := storeSnap{Config: a.configStamp()}
	seen := map[string]bool{}
	for _, d := range dirs {
		if seen[d] {
			continue
		}
		seen[d] = true
		c, ok := readCloneSnap(ctx, d)
		if !ok {
			return "", false
		}
		s.Clones = append(s.Clones, c)
	}
	sort.Slice(s.Clones, func(i, j int) bool { return s.Clones[i].Dir < s.Clones[j].Dir })
	s.View = a.snapView(ctx)
	b, err := json.Marshal(s)
	if err != nil {
		return "", false
	}
	gitleaks := ""
	if top := gitTopOf(a.projectDir()); top != "" {
		gitleaks = fileStamp(filepath.Join(top, repoGitleaksFile))
	}
	return hashHex(string(b) + "\ngitleaks " + gitleaks), true
}
