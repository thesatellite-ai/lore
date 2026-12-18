package renderhost

// refresh_stamp.go — the post-checkout, post-merge and post-rewrite hooks
// re-render .lore/LORE.md only when git changed what they own
// (devco:D-1127, bug hunt H-389).
//
// Why: `lore sync hook refresh` re-rendered the project in full after
// every checkout, merge and rewrite once a LORE.md existed, whatever git
// had changed: on a store of 19 folders that was 204-231 git processes
// and ~4 s of CPU on a laptop where git reads (LORE_GIT_FAST=0, or a
// repository layout lore's own reader declines), for a branch switch that
// touched no lore file. The hooks exist because git just changed the rows
// (refreshHook); git changes only the client repo: the project's .lore
// files in the work tree and the repo's live refs (a pull fetches the
// tracking copy). Stores, the person's settings and lore itself are
// changed by lore commands, which render or say so themselves.
//
//	a render that writes .lore/LORE.md (lore render, a hook's refresh)
//	  ─▶ ~/.lore/state/refresh/<sha256(project)[:16]> (wire.RefreshStampDir) = key of
//	       every file under <project>/.lore but the render's own outputs
//	         (path, size, mtime, mode)
//	       the repo's live refs (refs/lore/live and its tracking copy, from
//	         the ref files)
//	       the bytes of LORE.md and LORE.full.md as written
//	the next refresh hook: key unchanged ─▶ nothing to do (no git, no store)
//	                       key changed, unreadable or absent ─▶ render as before
//
// The key reads only files: no git process, no store open. A file changed
// in the same clock tick as the stamp cannot be told apart, so no stamp is
// kept while any input is that new (refreshTooNew).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/wire"
)

// refreshLiveRefs are the code repo's live refs: a pull that brings live
// rows moves the tracking copy without touching a work tree file.
var refreshLiveRefs = []string{"refs/lore/live", "refs/lore-remote/origin/live"}

// refreshRacy and refreshRacyCoarse are how close to now the newest
// input's modification time may be for the stamp to be kept: within it, a
// later change of the same size in the same clock tick would look
// unchanged. A file system that keeps whole seconds (its times have no
// fraction) gets the wide bound; others stamp files with a clock of a few
// milliseconds.
const (
	refreshRacy       = 50 * time.Millisecond
	refreshRacyCoarse = 2 * time.Second
)

// refreshTooNew reports whether newest is too close to now to keep a stamp.
func refreshTooNew(newest time.Time) bool {
	if newest.Nanosecond() == 0 {
		return time.Since(newest) < refreshRacyCoarse
	}
	return time.Since(newest) < refreshRacy
}

// refreshStampPath is root's stamp file under home ("" without a home).
func refreshStampPath(home, root string) string {
	if home == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	// with the other per-repo state, not in the cache an upgrade or a cache
	// wipe empties: an empty cache is no reason to render again
	return filepath.Join(home, filepath.FromSlash(wire.RefreshStampDir), hex.EncodeToString(sum[:8]))
}

// refreshKey is the key of what the refresh hook owns for the project at
// root (see the file comment); ok is false when it cannot be read for sure
// (no .lore folder, a repository whose ref files lore cannot read, a file
// that cannot be listed), and newest is the latest modification time of
// the inputs.
func refreshKey(root string) (key string, newest time.Time, ok bool) {
	loreDir := filepath.Join(root, ".lore")
	outputs := map[string]bool{
		filepath.Join(loreDir, filepath.FromSlash(strings.TrimPrefix(LoreMDRel, ".lore/"))): true,
		filepath.Join(loreDir, fullFileName):                                                true,
	}
	var lines []string
	err := filepath.WalkDir(loreDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == loreDir || outputs[p] {
			return nil
		}
		if filepath.Dir(p) == loreDir && refreshRuntime(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(loreDir, p)
		if d.IsDir() {
			// a folder by name only: its time moves whenever lore makes and
			// removes a temporary file in it; the files below say what changed
			lines = append(lines, "d "+filepath.ToSlash(rel))
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
		lines = append(lines, fmt.Sprintf("f %s %d %d %o", filepath.ToSlash(rel), fi.Size(), fi.ModTime().UnixNano(), fi.Mode()))
		return nil
	})
	if err != nil {
		return "", time.Time{}, false
	}
	sort.Strings(lines)
	top, found := refreshRepoTop(root)
	if !found {
		return "", time.Time{}, false
	}
	for _, ref := range refreshLiveRefs {
		oid, rok := gitbackend.RefFromFiles(top, ref)
		if !rok {
			return "", time.Time{}, false // a layout the ref files cannot answer for: render as before
		}
		lines = append(lines, "r "+ref+" "+oid)
	}
	for _, out := range []string{LoreMDRel, ".lore/" + fullFileName} {
		b, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(out))) // #nosec G304 -- the project's own render files
		switch {
		case rerr == nil:
			lines = append(lines, "o "+out+" "+sha256Hex(b))
		case os.IsNotExist(rerr):
			lines = append(lines, "o "+out+" -")
		default:
			return "", time.Time{}, false
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:]), newest, true
}

// sameFile reports whether a and b name one existing file, however each
// is spelt (relative, through a link).
func sameFile(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

// refreshRuntime reports whether name, directly in a project's .lore
// folder, is one of the files lore itself rewrites on every command and
// renders nothing from: the store lock and its waiting line, the lock's
// journal folder (state/), a settings file's write lock.
func refreshRuntime(name string) bool {
	return name == "lock" || name == "state" || strings.HasSuffix(name, ".queue") || strings.HasSuffix(name, ".lock")
}

// refreshRepoTop is the git top holding root: the nearest folder at or
// above it with a .git entry.
func refreshRepoTop(root string) (string, bool) {
	dir := filepath.Clean(root)
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// keepRefreshStamp records, after a render wrote the project's LORE.md at
// root, the key the next refresh hook compares with. Best effort: a stamp
// not kept only means the next hook renders, as it did before.
func (h *Host) keepRefreshStamp(root string) {
	path := refreshStampPath(h.loreHome(), root)
	if path == "" {
		return
	}
	key, newest, ok := refreshKey(root)
	if !ok || refreshTooNew(newest) {
		_ = os.Remove(path) // nothing sure to compare with: the next hook renders
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	_ = atomicWriteFile(path, []byte(key+"\n"), 0o600)
}

// RefreshCurrent reports whether nothing the refresh hook owns changed for
// the project at root since a render last wrote its LORE.md (the stamp
// keepRefreshStamp kept): the hook then has nothing to do. False whenever
// it cannot tell.
func (h *Host) RefreshCurrent(root string) bool {
	if h == nil {
		return false
	}
	path := refreshStampPath(h.loreHome(), root)
	if path == "" {
		return false
	}
	kept, err := os.ReadFile(path) // #nosec G304 -- lore's own state file
	if err != nil {
		return false
	}
	key, _, ok := refreshKey(root)
	return ok && strings.TrimSpace(string(kept)) == key
}
