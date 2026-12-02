package wire

// handedit_guard_test.go — bug hunt H-322 (devco:D-1059): after a hand
// mixed `git reset` onto the remote's commit in a store clone, the next
// lore command took every row that commit had added (other members' rows)
// for a hand delete, moved it to the trash and pushed the deletes.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/model/ids"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// guardCreatedBy finds a row file's created_by value.
var guardCreatedBy = regexp.MustCompile(`"created_by":\s*"act_[0-9a-f]+"`)

// TestHandDeletesAreNeverTakenFromAResetOrOthers: in a store clone, the
// leftovers of a hand reset are put back and nothing is deleted; a missing
// file of a row someone else wrote, and more than handDeleteLimit missing
// files at once, are refused with nothing committed; one missing file of
// the person's own row is still lore's delete.
func TestHandDeletesAreNeverTakenFromAResetOrOthers(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	hosts := histGitWorld(t)
	bareStore(t, hosts, "acme/kb")
	repo := gitRepo(t)
	a := openWith(t, repo, Options{})
	withProject(t, a)
	if _, err := run(t, a, opsstores.OpInit, `{"name":"kb","url":"https://`+histHost+`/acme/kb"}`, true); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	home := a.opts.Home
	a = openWith(t, repo, Options{Home: home})
	histAddMemory(t, a, "kb", "alice's own note")
	st, err := a.state(background())
	if err != nil {
		t.Fatal(err)
	}
	gb := gitOf(st.byName["kb"])
	if gb == nil || !gb.CloneMode() {
		t.Fatal("store kb is not a git clone")
	}
	clone := gb.Dir()
	head := func() string { return strings.TrimSpace(gitIn(t, clone, nil, "rev-parse", "HEAD")) }
	status := func() string { return strings.TrimSpace(gitIn(t, clone, nil, "status", "--porcelain")) }
	// pickUp is the pick-up of a fresh lore command, with every line it says
	pickUp := func() string {
		t.Helper()
		var said []string
		b := openWith(t, repo, Options{Home: home, Notice: func(m string) { said = append(said, m) }})
		if _, err := b.state(background()); err != nil { // the open runs the pick-up
			t.Fatal(err)
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(said, "\n")
	}
	own := firstRowFile(t, clone, schema.TableMemories)
	raw := string(mustRead(t, own))
	ownID := strings.TrimSuffix(filepath.Base(own), ".json")
	if !guardCreatedBy.MatchString(raw) {
		t.Fatalf("the row file names no created_by:\n%s", raw)
	}
	// bob's rows, as a teammate's pushed commit brings them: same shape,
	// their own ids, written by another actor
	bobRow := func(id string) string {
		body := guardCreatedBy.ReplaceAllString(strings.ReplaceAll(raw, ownID, id), `"created_by": "act_0e45506e64357c94a87e70ef1c6bb0d7"`)
		p := filepath.Join(filepath.Dir(own), id+".json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	before := head()
	bob1 := bobRow("mem_0e45506e64357c94a87e70ef1c6bb0a1")
	bob2 := bobRow("mem_0e45506e64357c94a87e70ef1c6bb0a2")
	gitIn(t, clone, nil, "add", "-A")
	gitIn(t, clone, nil, "-c", "user.name=bob", "-c", "user.email=bob@example.com", "commit", "-q", "--no-verify", "-m", "lore: memory add (2 rows)")
	theirs := head()

	// 1. the reset shape: back on the old commit, then a mixed reset onto
	// the commit with bob's rows; the working tree lacks both files
	gitIn(t, clone, nil, "reset", "-q", "--hard", before)
	gitIn(t, clone, nil, "reset", "-q", theirs)
	said := pickUp()
	if !strings.Contains(said, "HEAD was moved by hand") || !strings.Contains(said, "2 restored") || strings.Contains(said, "deleted") && !strings.Contains(said, "no row deleted") {
		t.Fatalf("after a hand reset the pick-up said:\n%s", said)
	}
	if strings.Contains(said, "moved to the trash") || head() != theirs || status() != "" {
		t.Fatalf("a hand reset's leftovers were taken as hand deletes (head %s, want %s; status %q):\n%s", head(), theirs, status(), said)
	}
	for _, p := range []string{bob1, bob2} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("a teammate's row file is not back after the reset: %v", err)
		}
	}

	// 2. a missing file of a row someone else wrote: refused, nothing committed
	if err := os.Remove(bob1); err != nil {
		t.Fatal(err)
	}
	said = pickUp()
	if !strings.Contains(said, "hand delete refused: 1 row file is missing") || !strings.Contains(said, "written by someone else") || !strings.Contains(said, "lore memory delete --id mem_0e45506e64357c94a87e70ef1c6bb0a1") {
		t.Fatalf("a hand delete of another person's row said:\n%s", said)
	}
	if head() != theirs {
		t.Fatalf("a hand delete of another person's row was committed:\n%s", gitIn(t, clone, nil, "log", "--oneline", "-3"))
	}
	// the printed repair brings the file back
	rel, err := filepath.Rel(clone, bob1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "git -C " + clone + " checkout -- " + filepath.ToSlash(rel); !strings.Contains(said, want) {
		t.Fatalf("the refusal does not print %q:\n%s", want, said)
	}
	gitIn(t, clone, nil, "checkout", "--", filepath.ToSlash(rel))
	if said = pickUp(); said != "" || status() != "" {
		t.Fatalf("after the printed repair the pick-up said %q (status %q)", said, status())
	}

	// 3. more of the person's own files missing than the limit: refused
	a = openWith(t, repo, Options{Home: home})
	for i := 0; i <= handDeleteLimit; i++ {
		histAddMemory(t, a, "kb", "bulk note "+string(rune('a'+i)))
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	full := head()
	rep, err := gb.HandChanges(background())
	if err != nil || len(rep.Rows) != 0 {
		t.Fatalf("the clone is not clean before the bulk delete: %+v %v", rep.Rows, err)
	}
	var mine []string
	entries, err := os.ReadDir(filepath.Dir(own))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		p := filepath.Join(filepath.Dir(own), e.Name())
		if p != bob1 && p != bob2 && p != own {
			mine = append(mine, p)
		}
	}
	if len(mine) != handDeleteLimit+1 {
		t.Fatalf("want %d own rows beside the first, got %v", handDeleteLimit+1, mine)
	}
	for _, p := range mine {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	said = pickUp()
	if !strings.Contains(said, "hand delete refused: 4 row files are missing") || !strings.Contains(said, "more than 3 at once") || head() != full {
		t.Fatalf("a bulk hand delete (head %s, want %s) said:\n%s", head(), full, said)
	}
	gitIn(t, clone, nil, "checkout", "--", ".")

	// 4. one missing file of the person's own row: lore's delete, as documented
	if err := os.Remove(own); err != nil {
		t.Fatal(err)
	}
	said = pickUp()
	if !strings.Contains(said, "deleted memories "+ownID+" (moved to the trash; lore trash restore --id "+ownID+" brings it back)") || head() == full {
		t.Fatalf("a hand delete of the person's own row said:\n%s", said)
	}
}

// TestHandDeleteRefusalNamesCountFilesAndBothWays: the refusal's wording
// for one foreign row, a bulk of own rows, and a long list.
func TestHandDeleteRefusalNamesCountFilesAndBothWays(t *testing.T) {
	t.Parallel()
	mk := func(n int) []gitbackend.HandChange {
		var out []gitbackend.HandChange
		for i := range n {
			id := "mem_0e45506e64357c94a87e70ef1c6bb0b" + string(rune('0'+i))
			out = append(out, gitbackend.HandChange{Path: "org/memories/" + id + ".json", Abs: "/clone/org/memories/" + id + ".json", Table: "memories", ID: mustAnyID(t, id), Kind: gitbackend.HandDeleted})
		}
		return out
	}
	one := handDeleteRefusal("/clone", mk(1), 1)
	for _, want := range []string{"1 row file is missing from store clone /clone (written by someone else)", "no row was deleted, moved to the trash or pushed", "next: bring the file back: git -C /clone checkout -- org/memories/mem_0e45506e64357c94a87e70ef1c6bb0b0.json", "lore memory delete --id mem_0e45506e64357c94a87e70ef1c6bb0b0"} {
		if !strings.Contains(one, want) {
			t.Errorf("one foreign row: no %q in:\n%s", want, one)
		}
	}
	many := handDeleteRefusal("/clone", mk(7), 2)
	for _, want := range []string{"7 row files are missing", "more than 3 at once, 2 of them written by someone else", "… and 2 more (git -C /clone ls-files --deleted lists them)", "git -C /clone checkout -- . (that also drops"} {
		if !strings.Contains(many, want) {
			t.Errorf("seven rows: no %q in:\n%s", want, many)
		}
	}
}

// mustAnyID parses a row id.
func mustAnyID(t *testing.T, s string) ids.AnyID {
	t.Helper()
	id, err := ids.ParseAny(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
