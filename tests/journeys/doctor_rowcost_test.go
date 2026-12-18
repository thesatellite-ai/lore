//go:build journeys && !windows

package journeys

// doctor_rowcost_test.go — lore doctor's cost follows what changed, not
// the size of the store (devco:D-1123, bug hunt H-385). Its author_actor
// check read every row file of every store clone on every run (one git
// grep over all rows and a recursive ls-tree of every path): ~25 s and
// ~730 MB in git at 1.25M rows. Now it keeps its counts per clone and a
// run after a commit reads only the rows that commit changed.
//
// The shape is a 20,000-row folder imported by hand in one commit, not a
// generated 100k-commit history: the cost this journey guards is per row
// (what a run reads), so it asserts what git reads after a small commit
// (no grep of the store, no listing of every path) and that the finding
// stays exact. The 100k and 1M timings are the storegrowth bench's
// (TestBenchDoctor, tests/bench/storegrowth).

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// wholeStoreReads are the git commands that read every row of a store
// clone: a grep of its files, or a recursive listing of every path (the
// actors folders are listed with ls-tree -d first, then only themselves).
func wholeStoreReads(calls []string) []string {
	var out []string
	for _, c := range calls {
		f := strings.Fields(c)
		grep, lsTree, dirsOnly, recursive := false, false, false, false
		for _, a := range f {
			switch a {
			case "grep":
				grep = true
			case "ls-tree":
				lsTree = true
			case "-d":
				dirsOnly = true
			case "-r":
				recursive = true
			}
		}
		if grep || (lsTree && recursive && !dirsOnly) {
			out = append(out, c)
		}
	}
	return out
}

func TestJourneyDoctorReadsOnlyChangedRows(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ana := w.Persona("Ana Reyes", "ana@acme.example")
	lap := ana.Laptop()
	personal := w.Remote("github.com/ana-reyes/notes")
	app := lap.Clone(w.Remote("github.com/acme-co/app"), "app")
	const rows = 20000
	var seed, seedFile, writer, ghost string
	var store *teamharness.Clone
	idOf := func(i int) string { return fmt.Sprintf("%s%012x", seed[:len(seed)-12], 0x300000+i) } // same prefix and version bits, new tail
	writeRow := func(id, body, by string) {
		doc, err := os.ReadFile(seedFile)
		if err != nil {
			t.Fatal(err)
		}
		out := strings.Replace(strings.ReplaceAll(string(doc), seed, id), "seed event orbit", body, 1)
		if by != "" {
			out = regexp.MustCompile(`"updated_by": *"act_[0-9a-f]+"`).ReplaceAllString(out, `"updated_by": "`+by+`"`)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(seedFile), id+".json"), []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// every git call of the run: the store clone's git runs are labelled
	// apart from the laptop's own, and this world has one person
	doctor := func(step string) (teamharness.Result, []string) {
		before := len(w.GitCalls(""))
		r := lap.LoreIn(app, "doctor")
		if r.Code != 0 && r.Code != 1 { // 1: a warning
			t.Fatalf("%s: lore doctor exit %d:\n%s", step, r.Code, r.Out())
		}
		return r, w.GitCalls("")[before:]
	}

	w.Step("day1/an-import-of-20000-rows-by-hand", func() {
		lap.LoreIn(app, "init", "--non-interactive", "--name=app").OK(t)
		lap.LoreIn(app, "store", "init", "--name", "me", "--url", personal.SSHURL(), "--yes").OK(t)
		out := lap.LoreIn(app, "memory", "add", "--to", "me/feeds", "--create", "--body", "seed event orbit", "--yes").OK(t)
		seed = regexp.MustCompile(`mem_[0-9a-f]{32}`).FindString(out.Out())
		if seed == "" {
			t.Fatalf("no memory id in: %s", out.Out())
		}
		seedFile = strings.TrimSpace(lap.LoreIn(app, "path", "--id", seed).OK(t).Stdout)
		store = &teamharness.Clone{A: lap.Actor, Dir: filepath.Dir(filepath.Dir(filepath.Dir(seedFile)))}
		doc, err := os.ReadFile(seedFile)
		if err != nil {
			t.Fatal(err)
		}
		writer = regexp.MustCompile(`"updated_by": *"(act_[0-9a-f]+)"`).FindStringSubmatch(string(doc))[1]
		ghost = writer[:len(writer)-12] + "00000000beef" // an actor no folder of the store holds
		for i := range rows {
			writeRow(idOf(i), fmt.Sprintf("imported event %d orbit", i), "")
		}
		store.Git("add", "-A")
		store.Git("commit", "-q", "-m", "import feed events")
	})

	// the world's invariants ran lore doctor after the import (it read the
	// store once); another run at the same HEAD reads no row
	w.Step("day1/a-second-doctor-at-the-same-head-reads-no-row", func() {
		r, calls := doctor("second doctor")
		if strings.Contains(r.Out(), "author_actor") {
			t.Fatalf("a store whose rows all name a held writer has an author_actor finding:\n%s", r.Out())
		}
		if whole := wholeStoreReads(calls); len(whole) > 0 {
			t.Fatalf("doctor read every row of the unchanged %d-row store again (devco:D-1123):\n  %s", rows, strings.Join(whole, "\n  "))
		}
	})

	w.Step("day2/after-a-commit-of-two-rows-doctor-reads-only-those", func() {
		writeRow(idOf(7), "imported event 7 nebula", "")
		writeRow(idOf(rows), "a row by a writer the store does not hold", ghost)
		store.Git("add", "-A")
		store.Git("commit", "-q", "-m", "two rows by hand")
		r, calls := doctor("doctor after a commit")
		if whole := wholeStoreReads(calls); len(whole) > 0 {
			t.Fatalf("doctor read every row of the %d-row store again after a commit of two (devco:D-1123):\n  %s", rows, strings.Join(whole, "\n  "))
		}
		if !strings.Contains(r.Out(), "author_actor") || !strings.Contains(r.Out(), "1 row(s) name") || !strings.Contains(r.Out(), ghost) {
			t.Fatalf("doctor does not name the one row whose writer the store does not hold (%s):\n%s", ghost, r.Out())
		}
	})

	w.Step("day3/the-row-fixed-by-hand-leaves-the-finding", func() {
		writeRow(idOf(rows), "a row by a writer the store does not hold", writer)
		store.Git("commit", "-q", "-am", "the writer fixed by hand")
		r, calls := doctor("doctor after the fix")
		if whole := wholeStoreReads(calls); len(whole) > 0 {
			t.Fatalf("doctor read every row of the store again after a commit of one:\n  %s", strings.Join(whole, "\n  "))
		}
		if strings.Contains(r.Out(), ghost) {
			t.Fatalf("doctor still names %s after its row was fixed:\n%s", ghost, r.Out())
		}
	})
}
