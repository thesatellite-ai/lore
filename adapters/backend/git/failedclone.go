package git

// failedclone.go — a first clone that fails leaves nothing behind
// (devco:D-1104, bug hunt H-368).
//
//	OpenClone ─▶ store lock held ─▶ no .git/HEAD yet: this open makes the clone
//	          ─▶ setup (git init, first fetch, checkout) fails
//	          ─▶ dropFailedClone: the folder holds only the .git this open
//	             made and no fetched history ─▶ removed, and its owner
//	             folder too when that is left empty
//
// Why: a store that cannot be reached (an unknown host, a repository that
// does not exist, no access) used to leave <home>/stores/<owner>/<repo>
// with an empty .git. The folder looked like a clone to people (`ls
// ~/.lore/stores`), and to lore itself: a store a repo's stores.yaml names
// on a host outside the org counts as trusted once "attached on this
// machine before" (wire storetrust.go), so one failed attempt made every
// later command open, fetch and maintain it. Removing the folder under the
// store lock keeps a second process from cloning into it half-way; a
// process that waited for that lock makes the clone again from nothing.

import (
	"io/fs"
	"os"
	"path/filepath"
)

// refsHeadsDir and refsRemotesDir are where a clone keeps its branches and
// the remote's (loose refs; packed ones are in packed-refs).
const (
	refsHeadsDir   = "refs/heads"
	refsRemotesDir = "refs/remotes"
	packedRefsFile = "packed-refs"
)

// CloneFetched reports whether the store clone at dir holds any history: a
// branch of its own or a fetched branch of the remote, loose or packed. A
// folder that a failed first clone left (git init, then the fetch failed)
// holds none. wire's trust rule asks it: only a clone that ever fetched
// was "attached on this machine before".
func CloneFetched(dir string) bool {
	gd := filepath.Join(dir, gitDirName)
	if st, err := os.Stat(filepath.Join(gd, packedRefsFile)); err == nil && st.Size() > 0 {
		return true
	}
	for _, rel := range []string{refsHeadsDir, refsRemotesDir} {
		if hasRefFile(filepath.Join(gd, filepath.FromSlash(rel))) {
			return true
		}
	}
	return false
}

// hasRefFile reports whether any regular file sits below root.
func hasRefFile(root string) bool {
	found := false
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a missing or unreadable folder holds no ref
		}
		if d.Type().IsRegular() {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// dropFailedClone removes dir when a first clone into it failed: only when
// it holds nothing but its .git folder and that has no history, so a
// person's files or a clone that did fetch are never touched. The owner
// folder above it (stores/<owner>) goes too when nothing else is in it;
// the stores folder itself stays. Best effort: a folder that cannot be
// removed is what the failure left before this fix.
func dropFailedClone(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != gitDirName || !entries[0].IsDir() || CloneFetched(dir) {
		return
	}
	if os.RemoveAll(dir) != nil {
		return
	}
	if parent := filepath.Dir(dir); filepath.Base(parent) != StoresDir {
		_ = os.Remove(parent) // fails, as it should, when the folder holds another clone
	}
}
