//go:build journeys && !windows

package journeys

// dryrun_keptanswers_test.go — bug hunt H-407 (devco:D-1144): a dry run
// writes nothing, the answers lore keeps across commands included. With
// the store clone's files settled (older than the 2 s a kept git status
// waits for), `lore trash purge --confirm --dry-run` wrote the kept git
// status (cache/authority/<clone>.gob.status), and every dry run wrote the
// git config answer (cache/gitfast/config-*), the memo of whether .lore is
// ignored (cache/repo/<repo>.db.lore-dir-ignored) and a read notice mark
// (state/read-notices/*). The test fakes the settle clock by setting every
// file an hour back, so the kept answer is due on every run, not only on
// a slow machine. Break-verified: the build before the fix fails the
// dry-run step naming all four files.

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// jDkFiles maps every file under dir to the sha256 of its content,
// leaving out the SQLite read caches and their stamps (a read refreshes
// them, dry or not) and the store lock.
func jDkFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n := d.Name()
		if n == "lock" || strings.HasSuffix(n, ".stamp") || strings.Contains(n, ".db") && !strings.HasSuffix(n, ".lore-dir-ignored") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(b)
		rel, _ := filepath.Rel(dir, p)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// jDkAge sets every file and folder under each dir an hour back: nobody
// touched anything since the last command.
func jDkAge(t *testing.T, dirs ...string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.Type()&fs.ModeSymlink != 0 {
				return err
			}
			return os.Chtimes(p, old, old)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestJourneyDryRunWritesNoKeptAnswer(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	sam := w.Persona(soloName, soloEmail)
	lap := sam.Laptop()
	notes := w.Remote("github.com/sam-dev/notes")
	app := jPlainRepo(t, lap, w.Remote("github.com/sam-dev/app"), filepath.Join(lap.Home, "work", "app"))
	home := filepath.Join(lap.Home, ".lore")
	var id string

	w.Step("day1/a-note-in-the-trash", func() {
		lap.LoreIn(app, "init").OK(t)
		lap.LoreIn(app, "store", "init", "--name", "notes", "--url", notes.SSHURL()).OK(t)
		r := lap.LoreIn(app, "memory", "add", "--body", "timestamps are UTC", "--to", "notes", "--json").OK(t)
		m := regexp.MustCompile(`"id": "(mem_[0-9a-f]+)"`).FindStringSubmatch(r.Stdout)
		if m == nil {
			t.Fatalf("memory add printed no id:\n%s", r.Stdout)
		}
		id = m[1]
		lap.LoreIn(app, "memory", "delete", id, "--yes").OK(t)
	})

	w.Step("day1/an-hour-later-the-dry-runs-write-nothing", func() {
		jDkAge(t, home, app.Dir)
		lap.LoreIn(app, "trash", "list").OK(t) // a plain read: git refreshes the clone's index
		jDkAge(t, home, app.Dir)
		for _, args := range [][]string{
			{"trash", "purge", id, "--confirm", "--dry-run"},
			{"trash", "purge", id, "--confirm", "--dry-run", "--json"},
		} {
			before := jDkFiles(t, home)
			lap.LoreIn(app, args...).OK(t)
			after := jDkFiles(t, home)
			var diff []string
			for p, h := range after {
				if before[p] != h {
					diff = append(diff, p)
				}
			}
			sort.Strings(diff)
			if len(diff) > 0 {
				t.Fatalf("lore %s wrote under the lore home: %v", strings.Join(args, " "), diff)
			}
		}
	})
}
