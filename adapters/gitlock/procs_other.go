//go:build !linux

package gitlock

// gitsAlive cannot list processes with their folders here: known is false,
// so only a lock much older than any git add or commit counts as left
// behind (gitLockStaleBlind).
func gitsAlive(string) (gitProcess, bool) { return gitProcess{}, false }

// ancestor cannot walk the parents here; gitsAlive names no holder, so it
// is never asked.
func ancestor(int) bool { return false }
