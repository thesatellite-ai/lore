package git

// rosterlookup.go — the roster of a client store opened on its own
// (devco:D-1188). A command that attaches a client store beside its org's
// store links the two (SetRosterSource). Many open the client store alone:
// `lore sync` opens each store of a setup by itself, `lore store push` and
// the commands outside a repo open one by its url. They look the roster up
// here, so every command gives a client store's commits one verdict.

import (
	"context"
	"os"
	"path/filepath"
	"sync"
)

// RosterClone is this machine's clone of the store at raw, which holds an
// org's folder orgFolder, as a roster source for SetRosterLookup: its
// replay is read, nothing is fetched, locked or cloned, and there is
// nothing to close. nil when the store has no clone here yet. home is the
// lore home the clone lives in.
func RosterClone(ctx context.Context, home, raw, branch, orgFolder string) *Backend {
	dir, own, err := CloneDirOf(home, raw, branch)
	if err != nil || orgFolder == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, gitDirName)); err != nil {
		return nil
	}
	b, _ := cloneReader(ctx, dir)
	if b == nil {
		return nil
	}
	b.marker.OrgFolder = orgFolder
	if b.authorityPath() == "" {
		// the file its own open would keep the replay in: one made here is
		// saved there, so the next command does not make it again
		b.authorityAt = authorityFileFor(dir, home, own)
	}
	return b
}

// SetRosterLookup is SetRosterSource with the org's clone found by find
// when a check first needs it (nil: no org's roster is known here, and the
// store is read as one without an org). A later SetRosterSource wins. It
// does nothing for a store that holds an org folder itself.
func (b *Backend) SetRosterLookup(find func(ctx context.Context) *Backend) {
	if find == nil || b.mode != modeClone || b.marker.OrgFolder != "" {
		return
	}
	var once sync.Once
	var org *Backend
	lookup := func(ctx context.Context) *Backend {
		once.Do(func() {
			if org = find(ctx); org != nil && filepath.Clean(org.work) == filepath.Clean(b.work) {
				org = nil
			}
		})
		return org
	}
	b.rosterMu.Lock()
	defer b.rosterMu.Unlock()
	b.rosterAt = func(ctx context.Context) (string, error) {
		if o := lookup(ctx); o != nil {
			return o.head(ctx)
		}
		return "", nil
	}
	b.rosterFrom = func(ctx context.Context) (*rosterState, string, error) {
		if o := lookup(ctx); o != nil {
			return rosterOf(ctx, o)
		}
		return nil, "", nil
	}
}

// rosterOf is the trusted roster of the org store org at its HEAD.
func rosterOf(ctx context.Context, org *Backend) (*rosterState, string, error) {
	h, err := org.head(ctx)
	if err != nil || h == "" {
		return nil, "", err
	}
	a, err := org.authorityOf(ctx, h)
	if err != nil || a == nil {
		return nil, h, err
	}
	return a.state, h, nil
}
