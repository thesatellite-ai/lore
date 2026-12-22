//go:build stories && !windows

package stories

// O_personal_localrepo_leak_test.go — devco:D-1180 (bug hunt H-441): a
// person's own notes repo with no git remote, its lore project in a
// subfolder. Its rows were written in the repo, rendered and committed, then
// moved to the person's own store. From then on every commit was refused:
// for a comment and a markdown file that quote the moved rows, and as "this
// move", because a moved row leaves a deleted row file with its id. The
// refusal was not kept, so `lore leaks allow --from-refusal` found none,
// and neither --explain nor --json named a match hash.
//
// Now a commit that cannot leave the machine is let through, the push that
// takes it out is refused, that refusal can be approved whole or finding by
// finding, and lore's own render is never a second finding for a row the
// repo already holds.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// oLeakJSON is the part of a refused check's --json a script reads.
type oLeakJSON struct {
	Error struct {
		Code    string `json:"code"`
		Details struct {
			Leaks []struct {
				File      string  `json:"file"`
				Line      int     `json:"line"`
				Rule      string  `json:"rule"`
				RowID     string  `json:"row_id"`
				Store     string  `json:"store"`
				MatchHash *uint32 `json:"match_hash"`
				Phrase    string  `json:"phrase"`
				Allow     string  `json:"allow"`
			} `json:"leaks"`
		} `json:"details"`
	} `json:"error"`
}

func oLeaksOf(t *testing.T, r teamharness.Result) oLeakJSON {
	t.Helper()
	var out oLeakJSON
	if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil {
		t.Fatalf("--json is no JSON object: %v\n%s", err, r)
	}
	if out.Error.Code != "E_LEAK_BLOCKED" || len(out.Error.Details.Leaks) == 0 {
		t.Fatalf("--json lists no finding: %s", r)
	}
	return out
}

func TestStoryOPersonalLocalRepoLeak(t *testing.T) {
	s := New(t, "O")
	m := s.Person("Alice Example", "alice@example.test")
	me := s.Remote("github.com/alice-example/me")
	origin := s.Remote("github.com/alice-example/journal")
	seed := s.Seed(s.Remote("github.com/alice-example/seed"), func(dir string) { PlainRepo(t, dir) })
	h := m.Clone(seed, "journal")
	h.Git("remote", "remove", "origin")
	h.WriteFile("journal/README.md", "# journal\n")
	p := h.In("journal") // the lore project, below the git root
	const (
		receipts = "Keep every receipt of the garden project in one folder and sort them by the month they were paid"
		shed     = "The spare key of the shed is with the neighbour who lives two doors down on the left side"
		bikes    = "Pump the tyres of both bikes on the first Sunday of the month before anyone rides to the lake"
	)
	idOf := func(prefix string, r teamharness.Result) string {
		id := regexp.MustCompile(prefix + `_[0-9a-f]{32}`).FindString(r.OK(t).Out())
		if id == "" {
			t.Fatalf("no %s id: %s", prefix, r)
		}
		return id
	}
	commit := func(msg string) teamharness.Result { h.Git("add", "-A"); return h.TryGit("commit", "-q", "-m", msg) }
	passes := func(what string, r teamharness.Result) {
		t.Helper()
		if r.Code != 0 {
			t.Fatalf("%s was refused: %s", what, r)
		}
	}
	m.LoreIn(p, "init", "--name", "journal", "--yes").OK(t)
	m.LoreIn(p, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
	mem := idOf("mem", m.LoreIn(p, "memory", "add", "--body", receipts, "--to", "repo", "--yes"))
	rul := idOf("rul", m.LoreIn(p, "rule", "add", "--body", shed, "--to", "repo", "--yes"))
	keep := idOf("rul", m.LoreIn(p, "rule", "add", "--body", bikes, "--to", "repo", "--yes"))
	m.LoreIn(p, "comment", "add", "--on-table", "rules", "--on-id", keep, "--body", "see also: "+receipts, "--to", "repo", "--yes").OK(t)
	m.LoreIn(p, "render").OK(t)

	s.Step("D-1180/rows-written-in-the-repo-are-rendered-and-committed", func() {
		passes("the first commit", commit("notes"))
		if b, _ := h.ReadFile("journal/.lore/LORE.md"); !strings.Contains(b, shed) {
			t.Fatalf("LORE.md does not show the rule: %s", b)
		}
	})

	s.Step("D-1180/after-the-move-to-the-persons-own-store-commits-still-pass", func() {
		m.LoreIn(p, "row", "move", "--id", mem, "--to", "me", "--yes").OK(t)
		m.LoreIn(p, "row", "move", "--id", rul, "--to", "me", "--yes").OK(t)
		// a second note in the own store that repeats a rule the repo keeps
		m.LoreIn(p, "memory", "add", "--body", bikes, "--to", "me", "--yes").OK(t)
		m.LoreIn(p, "render").OK(t)
		for _, f := range []string{"journal/.lore/LORE.md", "journal/.lore/LORE.full.md"} {
			if b, _ := h.ReadFile(f); strings.Contains(b, shed) || !strings.Contains(b, bikes) {
				t.Fatalf("%s must hold the repo's rule and not the moved one:\n%s", f, b)
			}
		}
		m.LoreIn(p, "decision", "add", "--title", "shed key", "--body", "Left as it was: "+shed, "--to", "repo", "--yes").OK(t)
		// a live row waits for a remote and lore sync sends it with no push
		// hook between, so it is checked when it is written, as before
		m.LoreIn(p, "comment", "add", "--on-table", "rules", "--on-id", keep, "--body", "again: "+shed, "--to", "repo", "--yes").
			Fails(t, 19, "this live write would share", "lore sync sends this row by itself once the repo has a remote")
		h.WriteFile("summaries/week1.md", "# week 1\n\n"+shed+"\n\n"+receipts+"\n")
		h.Git("add", "-A")
		m.LoreIn(p, "check", "leaks", "--explain").OK(t).Says(t, "a personal repo (no org) with no git remote", "a push is checked")
		passes("a commit quoting the person's own store in a repo with no remote", commit("after the move"))
	})

	var push teamharness.Result
	s.Step("D-1180/a-remote-added-later-the-push-is-refused-with-every-finding", func() {
		h.Git("remote", "add", "origin", origin.SSHURL())
		push = h.TryGit("push", "-q", "origin", "HEAD:main")
		if push.Code == 0 || origin.Has("refs/heads/main") {
			t.Fatalf("the push that takes the notes off the machine passed: %s", push)
		}
		push.Says(t, "blocked, this push would share internal content with this repo (a personal repo, no org):", "summaries/week1.md:3", "summaries/week1.md:5",
			"why: the notes are in your personal store, and a push sends the commits off this machine", "lore leaks allow --from-refusal").
			// neither the deleted row files nor lore's own render is a finding
			Never(t, "this move", "Nothing written", "LORE.md", "LORE.full.md")
	})

	s.Step("D-1180/the-refusal-of-the-push-hook-is-approved-whole", func() {
		for i := 0; push.Code != 0; i++ {
			if i == 4 {
				t.Fatalf("still refused after %d approvals: %s", i, push)
			}
			m.LoreIn(p, "leaks", "allow", "--from-refusal", "--reason", "my own notes, my own repo", "--yes").OK(t).Says(t, "the last push refusal listed")
			push = h.TryGit("push", "-q", "origin", "HEAD:main")
		}
	})

	s.Step("D-1180/with-a-remote-a-commit-is-checked-and-json-and-explain-name-each-finding", func() {
		const fence = "The left fence post is rotten below the ground and has to be replaced before the winter storms"
		idOf("mem", m.LoreIn(p, "memory", "add", "--body", fence, "--to", "me", "--yes"))
		h.WriteFile("summaries/week2.md", "# week 2\n\n"+fence+"\n")
		r := commit("week 2")
		if r.Code == 0 {
			t.Fatalf("a commit that can be pushed passed: %s", r)
		}
		r.Says(t, "summaries/week2.md:3", "why: the notes are in your personal store, and this repo has a git remote")
		js := oLeaksOf(t, m.LoreIn(p, "check", "leaks", "--json"))
		f := js.Error.Details.Leaks[0]
		if len(js.Error.Details.Leaks) != 1 || f.File != "summaries/week2.md" || f.Line != 3 || f.Rule != "text" || f.Store != "me" || f.MatchHash == nil || f.Phrase != "" {
			t.Fatalf("the finding is not described whole: %+v", js.Error.Details.Leaks)
		}
		hash := strconv.FormatUint(uint64(*f.MatchHash), 10)
		if !strings.Contains(f.Allow, "--match-hash "+hash) {
			t.Fatalf("allow line %q does not name hash %s", f.Allow, hash)
		}
		m.LoreIn(p, "check", "leaks", "--explain").Fails(t, 19, "[text rule]", "store me", "match hash "+hash, `matched: "the left fence post is rotten`)
		m.LoreIn(p, "leaks", "allow", "--note", f.RowID, "--file", f.File, "--match-hash", hash, "--reason", "my own repo", "--yes").OK(t)
		passes("the commit the match hash approved", commit("week 2"))
	})

	s.Step("D-1180/the-render-of-a-rule-the-repo-holds-is-no-second-finding", func() {
		// the own store repeats a rule the repo has held all along
		m.LoreIn(p, "rule", "add", "--body", "Water the lemon tree twice a week in summer and only once a fortnight when it is cold", "--to", "repo", "--yes").OK(t)
		passes("a new rule of the repo", commit("lemon rule"))
		m.LoreIn(p, "memory", "add", "--body", "Water the lemon tree twice a week in summer and only once a fortnight when it is cold", "--to", "me", "--yes").OK(t)
		m.LoreIn(p, "rule", "add", "--body", "Turn the compost", "--to", "repo", "--yes").OK(t)
		m.LoreIn(p, "render").OK(t)
		// the row is where it is decided: one finding, and approving it is
		// enough for the render that prints it
		r := commit("render")
		if r.Code == 0 {
			t.Fatalf("a row not pushed yet that repeats a note of the own store passed: %s", r)
		}
		r.Says(t, "journal/.lore/data/rules/", "matches internal note").Never(t, "LORE.md:", "LORE.full.md")
		m.LoreIn(p, "leaks", "allow", "--from-refusal", "--reason", "my own rule", "--yes").OK(t).Says(t, "allowed 1 passage(s)")
		passes("lore's own render of the approved rule", commit("render"))
		// a line of LORE.md no row of the repo holds is still a finding
		const own = "The door code of the summer house changes every spring and only the family knows the new one"
		m.LoreIn(p, "memory", "add", "--body", own, "--to", "me", "--yes").OK(t)
		b, _ := h.ReadFile("journal/.lore/LORE.full.md")
		h.WriteFile("journal/.lore/LORE.full.md", b+"\n"+own+"\n")
		h.Git("add", "-A")
		m.LoreIn(p, "check", "leaks").Fails(t, 19, "LORE.full.md", "matches internal note")
		h.WriteFile("journal/.lore/LORE.full.md", b)
		h.Git("add", "-A")
	})
}

// TestStoryOPersonalLocalRepoLeakMany: the size of the reported repo: 200
// moved notes quoted in the repo's own files. The commit reads no store, so
// it stays inside the hook's time whatever the store holds.
func TestStoryOPersonalLocalRepoLeakMany(t *testing.T) {
	s := New(t, "O")
	m := s.Person("Alice Example", "alice@example.test")
	me := s.Remote("github.com/alice-example/me")
	h := m.Clone(s.Seed(s.Remote("github.com/alice-example/seed"), func(dir string) { PlainRepo(t, dir) }), "journal")
	h.Git("remote", "remove", "origin")
	m.LoreIn(h, "init", "--name", "journal", "--yes").OK(t)
	m.LoreIn(h, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
	var quotes strings.Builder
	const n = 200
	for i := range n {
		body := fmt.Sprintf("Box %d in the attic holds the winter clothes that somebody packed on day %d of the long move", i, i)
		quotes.WriteString("- " + body + "\n")
	}
	for i, l := range strings.Split(strings.TrimSpace(quotes.String()), "\n") {
		if i%10 == 0 { // every tenth is a note of the own store; the file quotes them all
			m.LoreIn(h, "memory", "add", "--body", strings.TrimPrefix(l, "- "), "--to", "me", "--yes").OK(t)
		}
	}
	h.WriteFile("attic.md", quotes.String())
	h.Git("add", "-A")
	start := time.Now()
	if r := h.TryGit("commit", "-q", "-m", "attic"); r.Code != 0 {
		t.Fatalf("the commit was refused: %s", r)
	}
	if took := time.Since(start); took > testtime.SpeedBar(20*time.Second) {
		t.Fatalf("the commit took %s", took)
	}
}
