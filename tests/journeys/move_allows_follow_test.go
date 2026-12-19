//go:build journeys && !windows

package journeys

// move_allows_follow_test.go — Pat keeps a note whose key-shaped test
// value was answered with --not-a-secret (lore writes secret_allows rows
// beside the note), plus a comment on it, then moves the note on: a whole
// folder with --from (alpha -> beta), then the note alone with --id
// (beta -> gamma), then syncs (devco:D-1161, hunt H-422). The allows used
// to stay in alpha, approving a row alpha no longer held, while beta and
// gamma had none, and the comment stayed behind on a single move. Now the
// rows that exist for the note follow it, with their ids, and the move
// says so.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneyMoveTakesTheNotesAllows(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	m := w.Persona("Pat Example", "pat@example.test").Laptop()
	notes := w.Remote("github.com/pat/notes")
	const dir = "work"
	if err := os.MkdirAll(filepath.Join(m.Home, dir), 0o755); err != nil {
		t.Fatal(err)
	}
	// a key-shaped test value, put together here so no scanner flags this file
	key := "sk_live_" + strings.ToUpper("4f9a2c7e1b8d3a6f"+"5c0e9b2d7a4f1c8e")
	var memID string

	w.Step("day1/approved-note-and-a-comment-in-alpha", func() {
		m.Lore(dir, "store", "init", "--name", "me", "--url", notes.SSHURL(), "--yes").OK(t)
		for _, f := range []string{"alpha", "beta", "gamma"} {
			m.Lore(dir, "store", "folder", "add", "--store", "me", "--folder", f).OK(t)
		}
		var mem struct {
			ID string `json:"id"`
		}
		tlJSON(t, m.Lore(dir, "memory", "add", "--to", "me/alpha", "--body", "staging webhook key is "+key,
			"--not-a-secret", "--reason", "a made-up fixture", "--yes", "--json").OK(t), &mem)
		memID = mem.ID
		if memID == "" {
			t.Fatal("no memory id")
		}
		m.Lore(dir, "comment", "add", "--to", "me/alpha", "--on-id", memID, "--body", "rotated by the vendor monthly").OK(t)
		m.Lore(dir, "secrets", "allow", "list", "--store", "me/alpha").OK(t).Says(t, memID, "a made-up fixture")
	})

	w.Step("day1/folder-move-takes-the-allows", func() {
		m.Lore(dir, "move", "--from", "me/alpha", "--to", "me/beta", "--yes").OK(t).
			Says(t, "✓ moved 2 row(s) from me/alpha to me/beta", "secret allow", "moved with it to me/beta (same ids)")
		m.Lore(dir, "secrets", "allow", "list", "--store", "me/beta").OK(t).Says(t, memID, "a made-up fixture")
		m.Lore(dir, "secrets", "allow", "list", "--store", "me/alpha").OK(t).Says(t, "(no allow entries)").Never(t, memID)
	})

	w.Step("day2/single-move-takes-allows-and-comment", func() {
		m.Lore(dir, "move", "--id", memID, "--to", "me/gamma", "--yes").OK(t).
			Says(t, "secret allow", "1 comment moved with it to me/gamma (same ids)")
		m.Lore(dir, "secrets", "allow", "list", "--store", "me/gamma").OK(t).Says(t, memID)
		m.Lore(dir, "secrets", "allow", "list", "--store", "me/beta").OK(t).Says(t, "(no allow entries)").Never(t, memID)
		m.Lore(dir, "comment", "list", "--on-id", memID, "--store", "me/gamma").OK(t).Says(t, "rotated by the vendor monthly")
		// the note still passes the secret check where it is now: an edit
		// that keeps the approved value asks nothing
		m.Lore(dir, "memory", "edit", "--id", memID, "--body", "staging webhook key is "+key+" (test fixture)").OK(t).
			Never(t, "E_SECRET", "--not-a-secret", "secret detected")
		m.Lore(dir, "sync").OK(t).Never(t, "secret", "E_")
	})
}
