//go:build journeys && !windows

package journeys

// leakcheck_bigcommits_test.go — bug hunt H-380 (devco:D-1116, lore
// 0.1.97): on a laptop the first `lore check leaks --commit-msg` with an
// empty leak index took 50 s right after the upgrade and 40.8 s on a
// second cold run (0.1.96: 15.7 s). The team store's history holds big
// commits: batches of thousands of rows a member committed at once (the
// re-signed history of an agent's writes), whose rows name a writer that
// is not the commit's author. H-378's authorship rule asked, for every
// file of such a commit and every writer it names, whether the author owns
// that writer, and each answer scanned every change of the commit again:
// a batch of n rows cost n² path splits, ~25 s of the replay. The replay
// now indexes each commit's new actor rows once and the roster's actors
// once per roster state, and a check whose leak index is empty reads the
// saved replay instead of making it again.
//
// The earlier real-shape journeys (leakcheck_realshape_test.go) had only
// one-row commits by the admin, whose files the authorship rule never
// asks about, so they could not see it.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

const (
	// jBigBatches is how many batch commits of jBigBatchRows rows a
	// member's history holds on top of the real shape's one-row commits:
	// ~10,300 notes in all, as the real store holds ~9,700 rows.
	jBigBatches   = 2
	jBigBatchRows = 2500
	// jBigBudget is H-380's budget for a check with an empty leak index,
	// with a saved replay or right after an upgrade dropped it.
	jBigBudget = 3 * time.Second
)

// jBigWriterRe finds the actor id a seed row names as its writer.
var jBigWriterRe = regexp.MustCompile(`"updated_by":\s*"(act_[0-9a-f]+)"`)

func TestJourneyLeakCheckBigCommitsStayFast(t *testing.T) {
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
	within := func(what string, took time.Duration) {
		t.Helper()
		if bar := testtime.SpeedBar(jBigBudget); took > bar {
			t.Errorf("%s took %s on a store of %d commits with %d batch commits of %d rows, want under %s", what, took, jShapeCommits, jBigBatches, jBigBatchRows, bar)
		}
	}
	// replays lists the saved replay files of the store clone with their
	// change times: a full replay writes them, a reuse leaves them be
	replays := func() map[string]time.Time {
		t.Helper()
		out := map[string]time.Time{}
		for _, glob := range []string{filepath.Join(store.Dir, ".git", "lore-authority.gob*"), lap.LorePath("cache", "authority", "*")} {
			ms, _ := filepath.Glob(glob)
			for _, m := range ms {
				if st, err := os.Stat(m); err == nil {
					out[m] = st.ModTime()
				}
			}
		}
		return out
	}
	dropLeakIndex := func() {
		t.Helper()
		if err := os.RemoveAll(lap.LorePath("cache", "leakindex")); err != nil {
			t.Fatal(err)
		}
	}
	// upgrade drops what an upgrade drops: the leak index and every saved
	// replay (their key names the lore binary)
	upgrade := func() {
		t.Helper()
		dropLeakIndex()
		for p := range replays() {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
	}

	w.Step("day1/an-org-store-with-22-folders-a-member-and-a-linked-client-repo", func() {
		lap.LoreIn(shop, "store", "init", "--name", jShapeOrg, "--url", notes.SSHURL(), "--yes").OK(t)
		lap.LoreIn(shop, "org", "create", "--org", jShapeOrg, "--store", notes.SSHURL(), "--own", "github.com/acme-co/*",
			"--key", "human:ada@acme.example", "--name", "Ada Lund", "--yes").OK(t)
		for i := 1; i <= jShapeFolders; i++ {
			f := fmt.Sprintf("client%02d", i)
			lap.LoreIn(shop, "store", "folder", "add", jShapeOrg, f).OK(t)
			out := lap.LoreIn(shop, "memory", "add", "--to", jShapeOrg+"/"+f, "--body", "seed note of folder "+f+" about the quarterly plan", "--yes").OK(t)
			id := idRe.FindString(out.Out())
			if id == "" {
				t.Fatalf("no memory id in: %s", out.Out())
			}
			seeds[f] = strings.TrimSpace(lap.LoreIn(shop, "path", "--id", id).OK(t).Stdout)
		}
		lap.LoreIn(shop, "store", "folder", "add", jShapeOrg, "shop").OK(t)
		lap.LoreIn(shop, "org", "link", "--org", jShapeOrg, "--project", "shop", "--yes").OK(t)
		lap.LoreIn(shop, "member", "add", "--email", "bob@acme.example", "--name", "Bob Berg", "--handle", "bob", "--role", "member", "--yes").OK(t)
		store = &teamharness.Clone{A: lap.Actor, Dir: filepath.Dir(filepath.Dir(filepath.Dir(seeds["client01"])))}
	})

	w.Step("day2/years-of-history-with-big-batch-commits-arrive", func() {
		jShapeHistory(t, store.Dir, seeds)
		jBigBatchHistory(t, store.Dir, seeds)
		store.Git("reset", "-q", "--hard", "main")
		store.Git("push", "-q", "origin", "main", "+refs/lore/layer/*:refs/lore/layer/*", "+refs/lore/layer-trash/*:refs/lore/layer-trash/*")
		start := time.Now()
		lap.LoreIn(shop, "sync").OK(t) // the first command on the new history replays it whole
		t.Logf("H-380 the first sync over %d commits and %d batch commits of %d rows (a full replay): %s", jShapeCommits, jBigBatches, jBigBatchRows, time.Since(start))
		r, _ := check("Warm the caches of this repo")
		r.OK(t)
	})

	w.Step("day3/a-cold-check-with-a-saved-replay-replays-nothing", func() {
		dropLeakIndex()
		was := replays()
		if len(was) == 0 {
			t.Fatal("the store clone keeps no saved replay after a sync")
		}
		r, cold := check("Fix the checkout page with an empty leak index")
		r.OK(t)
		within("the first lore check leaks --commit-msg with an empty leak index (a saved replay)", cold)
		for p, at := range replays() {
			if !at.Equal(was[p]) {
				t.Errorf("a check with an empty leak index wrote the saved replay %s again (it replayed the history)", filepath.Base(p))
			}
		}
		t.Logf("H-380 cold check, saved replay: %s", cold)
	})

	w.Step("day3/the-first-check-after-an-upgrade-stays-within-3s", func() {
		upgrade()
		r, first := check("Fix the checkout page after the upgrade")
		r.OK(t)
		within("the first lore check leaks --commit-msg after an upgrade (no saved replay, an empty leak index)", first)
		was := replays()
		if len(was) == 0 {
			t.Fatal("the first check after an upgrade kept no replay: the next one replays the history again")
		}
		dropLeakIndex()
		r, second := check("Fix the checkout page, a second cold check")
		r.OK(t)
		within("a second lore check leaks --commit-msg with an empty leak index", second)
		for p, at := range replays() {
			if !at.Equal(was[p]) {
				t.Errorf("the second cold check wrote the saved replay %s again (it replayed the history)", filepath.Base(p))
			}
		}
		t.Logf("H-380 after an upgrade: first check %s, second cold check %s", first, second)
	})

	w.Step("day3/git-reading-and-an-alias-stay-within-3s", func() {
		upgrade()
		lap.SetEnv(jShapeGitFastEnv, "0")
		r, gitReading := check("Fix the checkout page after the upgrade, git reading")
		lap.SetEnv(jShapeGitFastEnv, "")
		r.OK(t)
		within("the first lore check leaks --commit-msg after an upgrade, git reading", gitReading)

		cfg := lap.LorePath("config.yaml")
		was, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		via := filepath.Dir(notes.Dir) + "/"
		jWrite(t, cfg, string(was)+"access:\n  - url: git@github.com:acme-co/\n    via: "+via+"\n")
		lap.LoreIn(shop, "sync").OK(t)
		upgrade()
		r, routed := check("Fix the checkout page after the upgrade, the store reached through an alias")
		r.OK(t)
		within("the first lore check leaks --commit-msg after an upgrade, the store reached through an alias", routed)
		jWrite(t, cfg, string(was))
		t.Logf("H-380 after an upgrade: git reading %s, through an alias %s", gitReading, routed)
	})
}

// jBigBatchHistory adds, with one git fast-import on top of main in the
// store clone at dir, jBigBatches commits by the member Bob, each of
// jBigBatchRows new notes spread over the folders, whose rows name a
// writer that is not on the roster (a person's own earlier identity, as a
// re-signed agent history leaves them): every file of such a commit is
// asked whether its author owns its writer.
func jBigBatchHistory(t *testing.T, dir string, seeds map[string]string) {
	t.Helper()
	folders := make([]string, 0, len(seeds))
	for i := 1; i <= jShapeFolders; i++ {
		folders = append(folders, fmt.Sprintf("client%02d", i))
	}
	tpl := map[string]string{}
	writer := ""
	for _, f := range folders {
		b, err := os.ReadFile(seeds[f])
		if err != nil {
			t.Fatal(err)
		}
		tpl[f] = string(b)
		if m := jBigWriterRe.FindStringSubmatch(tpl[f]); m != nil {
			writer = m[1]
		}
	}
	if writer == "" {
		t.Fatalf("no writer in the seed row:\n%s", tpl[folders[0]])
	}
	stranger := writer[:len(writer)-8] + "5eedf00d" // an actor id no roster row has
	cmd := exec.Command("git", "-C", dir, "fast-import", "--quiet", "--done")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	at := time.Now().Add(-time.Hour).Unix()
	for c := range jBigBatches {
		subject := fmt.Sprintf("lore: import %d notes", jBigBatchRows)
		fmt.Fprintf(&b, "commit refs/heads/main\nauthor Bob Berg <bob@acme.example> %d +0000\ncommitter Bob Berg <bob@acme.example> %d +0000\ndata %d\n%s\n", at, at, len(subject), subject)
		if c == 0 {
			b.WriteString("from refs/heads/main^0\n")
		}
		for i := range jBigBatchRows {
			n := 2000000 + c*jBigBatchRows + i
			f := folders[n%len(folders)]
			seedFile := filepath.Base(seeds[f])
			seed := strings.TrimSuffix(seedFile, ".json")
			id := fmt.Sprintf("%s%012x", seed[:len(seed)-12], n)
			body := jShapeRow(tpl[f], seedFile, id, "seed note of folder "+f+" about the quarterly plan", fmt.Sprintf("batch note %d of folder %s from the old notebook", n, f))
			body = strings.ReplaceAll(body, writer, stranger)
			fmt.Fprintf(&b, "M 100644 inline %s/memories/%s.json\ndata %d\n%s\n", f, id, len(body), body)
		}
		at += 60
	}
	b.WriteString("done\n")
	if _, err := in.Write([]byte(b.String())); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("git fast-import: %v: %s", err, stderr.String())
	}
}
