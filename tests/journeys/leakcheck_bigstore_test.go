//go:build journeys && !windows

package journeys

// leakcheck_bigstore_test.go — devco:D-1105 (hunt H-369): a teammate who
// joined an org store of ~10,000 notes in ~20 folders waited minutes for
// each `lore check leaks` in a client repo, the pre-commit and the
// commit-msg hook alike, even for a one-line message: every call listed
// every table of every attached store folder, and each list read that
// table of every other folder again to hide the leftovers of moves
// (stores x tables x stores reads), then rebuilt the index of every note's
// text. The index is now built once per version of the stores and kept in
// the lore home's cache. This journey keeps it fast and right:
//
//   - with ~10,000 notes in 22 folders, a cold `lore check leaks
//     --commit-msg` (the index built) stays within its bar and a warm one
//     (and the pre-commit check) within 2 s;
//   - a note written after the index was kept, and a row file edited by
//     hand in the store clone and not committed, still block a message
//     that quotes them: the kept index follows every change of the store;
//   - a message that quotes nothing passes.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

const (
	jBigOrg     = "acme"
	jBigFolders = 21 // + the client's own folder: 22 attached folders
	jBigRows    = 10000
	// jBigWarm and jBigCold are the speed bars of one check (H-369's
	// budget is 2 s): lore 0.1.93 took ~3 s warm here on the gate server
	// and minutes on a laptop; with the index kept a warm check takes
	// ~0.3 s and a cold one ~1.5 s, so the warm bar is 1 s: a check that
	// builds the index each time again fails it.
	jBigWarm = 1 * time.Second
	jBigCold = 10 * time.Second
)

func TestJourneyLeakCheckBigStoreStaysFast(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ada := w.Persona("Ada Lund", "ada@acme.example")
	lap := ada.Laptop()
	notes := w.Remote("github.com/acme-co/notes")
	shop := lap.Clone(w.Remote("github.com/globex/shop"), "shop")
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	idRe := regexp.MustCompile(`mem_[0-9a-f]{32}`)
	var store *teamharness.Clone
	seeds := map[string]string{} // folder -> its seed row file

	check := func(text string) (teamharness.Result, time.Duration) {
		t.Helper()
		jWrite(t, msg, text+"\n")
		start := time.Now()
		r := lap.LoreIn(shop, "check", "leaks", "--commit-msg", msg)
		return r, time.Since(start)
	}

	w.Step("day1/an-org-store-with-22-folders-and-a-linked-client-repo", func() {
		lap.LoreIn(shop, "store", "init", "--name", jBigOrg, "--url", notes.SSHURL(), "--yes").OK(t)
		lap.LoreIn(shop, "org", "create", "--org", jBigOrg, "--store", notes.SSHURL(), "--own", "github.com/acme-co/*",
			"--key", "human:ada@acme.example", "--name", "Ada Lund", "--yes").OK(t)
		for i := 1; i <= jBigFolders; i++ {
			f := fmt.Sprintf("client%02d", i)
			lap.LoreIn(shop, "store", "folder", "add", jBigOrg, f).OK(t)
			out := lap.LoreIn(shop, "memory", "add", "--to", jBigOrg+"/"+f, "--body", "seed note of folder "+f+" about the quarterly plan", "--yes").OK(t)
			id := idRe.FindString(out.Out())
			if id == "" {
				t.Fatalf("no memory id in: %s", out.Out())
			}
			seeds[f] = strings.TrimSpace(lap.LoreIn(shop, "path", "--id", id).OK(t).Stdout)
		}
		lap.LoreIn(shop, "store", "folder", "add", jBigOrg, "shop").OK(t)
		lap.LoreIn(shop, "org", "link", "--org", jBigOrg, "--project", "shop", "--yes").OK(t)
		store = &teamharness.Clone{A: lap.Actor, Dir: filepath.Dir(filepath.Dir(filepath.Dir(seeds["client01"])))}
	})

	w.Step("day2/an-import-commits-10000-notes-by-hand", func() {
		per := jBigRows / jBigFolders
		for f, seedFile := range seeds {
			doc, err := os.ReadFile(seedFile)
			if err != nil {
				t.Fatal(err)
			}
			seed := strings.TrimSuffix(filepath.Base(seedFile), ".json")
			body := "seed note of folder " + f + " about the quarterly plan"
			for i := range per {
				id := fmt.Sprintf("%s%012x", seed[:len(seed)-12], 0x100000+i) // same prefix and version bits, new tail
				text := fmt.Sprintf("imported note %d of %s: the nightly billing worker retries the export queue before the staging deploy of region %d", i, f, i)
				row := strings.ReplaceAll(strings.Replace(string(doc), body, text, 1), seed, id)
				if err := os.WriteFile(filepath.Join(filepath.Dir(seedFile), id+".json"), []byte(row), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		store.Git("add", "-A")
		store.Git("commit", "-q", "-m", "import notes")
	})

	w.Step("day3/cold-and-warm-checks-stay-within-their-bars", func() {
		r, _ := check("Warm the caches of this repo")
		r.OK(t) // the first command also builds the store caches
		if err := os.RemoveAll(filepath.Join(lap.Home, ".lore", "cache", "leakindex")); err != nil {
			t.Fatal(err)
		}
		var cold time.Duration
		r, cold = check("Fix the checkout page")
		r.OK(t)
		if bar := testtime.SpeedBar(jBigCold); cold > bar {
			t.Errorf("a cold lore check leaks --commit-msg over %d notes took %s, want under %s", jBigRows, cold, bar)
		}
		r, warm := check("Fix the checkout page again")
		r.OK(t)
		if bar := testtime.SpeedBar(jBigWarm); warm > bar {
			t.Errorf("a warm lore check leaks --commit-msg over %d notes took %s, want under %s", jBigRows, warm, bar)
		}
		jWrite(t, filepath.Join(shop.Dir, "main.go"), "package main\n\nfunc main() {}\n")
		shop.Git("add", "main.go")
		start := time.Now()
		lap.LoreIn(shop, "check", "leaks").OK(t)
		if took, bar := time.Since(start), testtime.SpeedBar(jBigWarm); took > bar {
			t.Errorf("a warm lore check leaks (pre-commit) over %d notes took %s, want under %s", jBigRows, took, bar)
		}
		t.Logf("lore check leaks --commit-msg over %d notes in %d folders: cold %s, warm %s", jBigRows, jBigFolders+1, cold, warm)
	})

	w.Step("day4/the-kept-index-follows-every-change-of-the-store", func() {
		// an imported note is caught (the index holds the hand commit)
		r, _ := check("Copy: imported note 17 of client05: the nightly billing worker retries the export queue before the staging deploy")
		r.Refused(t, "E_LEAK_BLOCKED")

		// a note written after the index was kept
		fresh := "the vendor invoices for the harbor warehouse are always paid one week late on purpose"
		lap.LoreIn(shop, "memory", "add", "--to", jBigOrg+"/client03", "--body", fresh, "--yes").OK(t)
		r, _ = check("Note: " + fresh)
		r.Refused(t, "E_LEAK_BLOCKED")

		// a row file edited by hand in the store clone, not committed
		doc, err := os.ReadFile(seeds["client09"])
		if err != nil {
			t.Fatal(err)
		}
		edited := "the backup keys for the lighthouse cluster live in the second drawer of the night desk"
		jWrite(t, seeds["client09"], strings.Replace(string(doc), "seed note of folder client09 about the quarterly plan", edited, 1))
		r, _ = check("FYI " + edited)
		r.Refused(t, "E_LEAK_BLOCKED")

		r, _ = check("Fix the checkout page once more")
		r.OK(t)
	})
}
