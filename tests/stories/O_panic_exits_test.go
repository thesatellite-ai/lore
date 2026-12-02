//go:build stories && !windows

package stories

// O_panic_exits_test.go — devco:D-1060 (bug hunt H-323) on the
// owner-shaped machine (story O): a command that panicked while it held
// the app's lock hung for ever without a word (its deferred Close waited
// on that lock, and the first SIGTERM only cancels), so a CI job sat 30
// minutes on one `lore store list`. A panic now ends the command at once
// with E_INTERNAL (the envelope with --json), the stack on stderr and
// exit 1; the next command runs as usual. The panic that showed it came
// from the fast cache's trim when several lore processes trimmed one
// folder: a cache folder past its limit is trimmed by the next command.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestStoryOPanicExits(t *testing.T) {
	s := New(t, "O")
	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})

	s.Step("D-1060/a-panic-under-the-lock-exits-with-an-error", func() {
		defer ada.SetEnv("LORE_TEST_PANIC", "")
		for _, mode := range []string{"locked", "plain"} {
			ada.SetEnv("LORE_TEST_PANIC", mode) // a test build panics once the app is built (locked: holding its lock)
			// ada.Actor.Lore, not ada.Lore: these two answers hold a Go
			// stack on purpose, which the readable-output invariant
			// refuses in every answer it records (so it keeps catching
			// a real panic anywhere else).
			start := time.Now()
			r := ada.Actor.Lore(ada.Home, "store", "list")
			if took := time.Since(start); took > 30*time.Second {
				t.Errorf("[O D-1060] %s: the command took %v, want a prompt exit", mode, took)
			}
			if r.Code != 1 || r.Stdout != "" || !strings.Contains(r.Stderr, "ERROR: [E_INTERNAL] lore stopped on an internal fault: a panic the test asked for") || !strings.Contains(r.Stderr, "goroutine ") {
				t.Errorf("[O D-1060] %s: want exit 1, the E_INTERNAL line and the stack on stderr, nothing on stdout; got:\n%s", mode, r)
			}
			j := ada.Actor.Lore(ada.Home, "store", "list", "--json")
			var env struct {
				Error struct {
					Code string `json:"code"`
					Exit int    `json:"exit"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(j.Stdout), &env); err != nil || env.Error.Code != "E_INTERNAL" || env.Error.Exit != 1 || j.Code != 1 {
				t.Errorf("[O D-1060] %s --json: want one error envelope E_INTERNAL exit 1 on stdout (%v); got:\n%s", mode, err, j)
			}
		}
		ada.SetEnv("LORE_TEST_PANIC", "")
		ada.Lore(ada.Home, "store", "list").OK(t)
	})

	s.Step("D-1060/a-cache-folder-past-its-limit-is-trimmed", func() {
		const limit = 256 // adapters/gitfast persistKeep
		cache := filepath.Join(ada.Home, ".lore", "cache", "gitfast")
		if err := os.MkdirAll(cache, 0o700); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-24 * time.Hour)
		for i := range limit + 40 {
			p := filepath.Join(cache, "kept-answer-"+strconv.Itoa(i))
			if err := os.WriteFile(p, []byte("0"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
		fresh := filepath.Join(ada.Home, "somewhere-new") // a folder lore has kept no git answers for: this run writes one
		if err := os.MkdirAll(fresh, 0o755); err != nil {
			t.Fatal(err)
		}
		ada.Lore(fresh, "store", "list").OK(t)
		left, err := os.ReadDir(cache)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) > limit {
			t.Errorf("[O D-1060] %d files in %s after a command wrote there, want at most %d", len(left), cache, limit)
		}
	})
}
