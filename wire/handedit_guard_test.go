package wire

// handedit_guard_test.go — bug hunt H-322 (devco:D-1059): after a hand
// mixed `git reset` onto the remote's commit in a store clone, the next
// lore command took every row that commit had added (other members' rows)
// for a hand delete, moved it to the trash and pushed the deletes.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/op"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// guardCreatedBy finds a row file's created_by value.
var guardCreatedBy = regexp.MustCompile(`"created_by":\s*"act_[0-9a-f]+"`)

// TestHandDeletesAreNeverTakenFromAResetOrOthers: in a store clone, the
// leftovers of a hand reset are put back and nothing is deleted; a missing
// file of a row someone else wrote, and more than handChangeLimit missing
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
	pickUpWith := func(ctx context.Context) string {
		t.Helper()
		var said []string
		b := openWith(t, repo, Options{Home: home, Notice: func(m string) { said = append(said, m) }})
		if _, err := b.state(ctx); err != nil { // the open runs the pick-up
			t.Fatal(err)
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(said, "\n")
	}
	pickUp := func() string { t.Helper(); return pickUpWith(background()) }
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
	if !strings.Contains(said, "hand changes held: 1 row file was changed by hand") || !strings.Contains(said, "(0 edited, 1 deleted; written by someone else)") || !strings.Contains(said, "deleted memories mem_0e45506e64357c94a87e70ef1c6bb0a1: "+bob1) {
		t.Fatalf("a hand delete of another person's row said:\n%s", said)
	}
	if head() != theirs {
		t.Fatalf("a hand delete of another person's row was committed:\n%s", gitIn(t, clone, nil, "log", "--oneline", "-3"))
	}
	// the printed drop command brings the file back
	if !strings.Contains(said, "or drop it, each row file put back as the last commit holds it: "+HandDropCommand) {
		t.Fatalf("the held line does not print %q:\n%s", HandDropCommand, said)
	}
	if said = pickUpWith(WithHandAsk(background(), false, true)); !strings.Contains(said, "dropped 1 change made by hand") || status() != "" {
		t.Fatalf("the drop said %q (status %q)", said, status())
	}
	if said = pickUp(); said != "" || status() != "" {
		t.Fatalf("after the printed drop the pick-up said %q (status %q)", said, status())
	}

	// 3. more of the person's own files missing than the limit: refused
	a = openWith(t, repo, Options{Home: home})
	for i := 0; i <= handChangeLimit; i++ {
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
	if len(mine) != handChangeLimit+1 {
		t.Fatalf("want %d own rows beside the first, got %v", handChangeLimit+1, mine)
	}
	for _, p := range mine {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	said = pickUp()
	if !strings.Contains(said, "hand changes held: 4 row files were changed by hand") || !strings.Contains(said, "(0 edited, 4 deleted; more than 3 at once)") || head() != full {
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

// TestHandHeldLineNamesCountFilesAndBothWays: the held line's wording for
// one foreign row, and a long list of edits and deletes.
func TestHandHeldLineNamesCountFilesAndBothWays(t *testing.T) {
	t.Parallel()
	mk := func(n int, kind gitbackend.HandKind) []handHeldChange {
		var out []handHeldChange
		for i := range n {
			id := "mem_0e45506e64357c94a87e70ef1c6bb0b" + string(rune('0'+i))
			h := handHeldChange{c: gitbackend.HandChange{Path: "org/memories/" + id + ".json", Abs: "/clone/org/memories/" + id + ".json", Table: "memories", ID: mustAnyID(t, id), Kind: kind}}
			if kind != gitbackend.HandDeleted {
				h.fields = []string{"body"}
			}
			out = append(out, h)
		}
		return out
	}
	one := handHeldLine("/clone", mk(1, gitbackend.HandModified), 1)
	for _, want := range []string{"hand changes held: 1 row file was changed by hand in store clone /clone (1 edited, 0 deleted; written by someone else)", "no row was edited, deleted, moved to the trash or pushed", "edited memories mem_0e45506e64357c94a87e70ef1c6bb0b0 (body): /clone/org/memories/mem_0e45506e64357c94a87e70ef1c6bb0b0.json", "next: accept it, each through lore's own edit and delete rules for that row: lore sync --accept-hand", "or drop it, each row file put back as the last commit holds it: lore sync --drop-hand"} {
		if !strings.Contains(one, want) {
			t.Errorf("one foreign row: no %q in:\n%s", want, one)
		}
	}
	many := handHeldLine("/clone", append(mk(5, gitbackend.HandModified), mk(2, gitbackend.HandDeleted)...), 2)
	for _, want := range []string{"7 row files were changed by hand", "(5 edited, 2 deleted; more than 3 at once, 2 of them written by someone else)", "… and 2 more (git -C /clone status --short lists them; lore sync --json carries every one in details.hand_held)", "next: accept them", "or drop them"} {
		if !strings.Contains(many, want) {
			t.Errorf("seven rows: no %q in:\n%s", want, many)
		}
	}
}

// TestHandEditsInBulkOrOfOthersAreHeld (bug hunt H-325, devco:D-1062):
// old contents written over row files by hand (`git checkout <old commit>
// -- .`) were adopted as hand edits and pushed. More than handChangeLimit
// rows edited or deleted by hand at once, or one someone else wrote, are
// held: nothing committed, the files left; --drop-hand puts them back,
// --accept-hand adopts them, and a few own edits are taken as before.
func TestHandEditsInBulkOrOfOthersAreHeld(t *testing.T) {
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
	for i := 0; i <= handChangeLimit; i++ {
		histAddMemory(t, a, "kb", "note number "+string(rune('0'+i)))
	}
	st, err := a.state(background())
	if err != nil {
		t.Fatal(err)
	}
	gb := gitOf(st.byName["kb"])
	if gb == nil || !gb.CloneMode() {
		t.Fatal("store kb is not a git clone")
	}
	clone := gb.Dir()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	head := func() string { return strings.TrimSpace(gitIn(t, clone, nil, "rev-parse", "HEAD")) }
	status := func() string { return strings.TrimSpace(gitIn(t, clone, nil, "status", "--porcelain")) }
	pickUpWith := func(ctx context.Context) string {
		t.Helper()
		var said []string
		b := openWith(t, repo, Options{Home: home, Notice: func(m string) { said = append(said, m) }})
		if _, err := b.state(ctx); err != nil { // the open runs the pick-up
			t.Fatal(err)
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(said, "\n")
	}
	// syncWith runs sync.run as `lore sync` does (the host puts the ask on
	// the command's context): its error and what it said
	syncWith := func(ctx context.Context) (string, error) {
		t.Helper()
		var said []string
		b := openWith(t, repo, Options{Home: home, Sync: coreStub{}, Notice: func(m string) { said = append(said, m) },
			RepoIsClient: func(context.Context) (bool, error) { return false, nil }})
		e, ok := b.Registry().Lookup(opssync.OpRun)
		if !ok {
			t.Fatal("no op sync.run")
		}
		_, err := b.Run(ctx, e, op.JSONDecoder{Body: []byte(`{}`)}, op.Caller{})
		if cerr := b.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		return strings.Join(said, "\n"), err
	}
	dir := filepath.Dir(firstRowFile(t, clone, schema.TableMemories))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var mine []string
	for _, e := range entries {
		mine = append(mine, filepath.Join(dir, e.Name()))
	}
	if len(mine) != handChangeLimit+1 {
		t.Fatalf("want %d own rows, got %v", handChangeLimit+1, mine)
	}
	// rewrite is a hand edit of a row file: its body text replaced
	rewrite := func(p, to string) {
		t.Helper()
		raw := string(mustRead(t, p))
		out := regexp.MustCompile(`note number \d[^"]*`).ReplaceAllString(raw, to)
		if out == raw {
			t.Fatalf("no body to edit in %s:\n%s", p, raw)
		}
		if err := os.WriteFile(p, []byte(out), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// a teammate's row, as their pushed commit brings it
	raw := string(mustRead(t, mine[0]))
	ownID := strings.TrimSuffix(filepath.Base(mine[0]), ".json")
	const bobID = "mem_0e45506e64357c94a87e70ef1c6bb0a1"
	bob := filepath.Join(dir, bobID+".json")
	if err := os.WriteFile(bob, []byte(guardCreatedBy.ReplaceAllString(strings.ReplaceAll(raw, ownID, bobID), `"created_by": "act_0e45506e64357c94a87e70ef1c6bb0d7"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, clone, nil, "add", "-A")
	gitIn(t, clone, nil, "-c", "user.name=bob", "-c", "user.email=bob@example.com", "commit", "-q", "--no-verify", "-m", "lore: memory add")
	full := head()

	// 1. one hand edit of a row someone else wrote: held, nothing committed
	rewrite(bob, "note number 9 as it was last month")
	said := pickUpWith(background())
	if !strings.Contains(said, "hand changes held: 1 row file was changed by hand") || !strings.Contains(said, "(1 edited, 0 deleted; written by someone else)") || !strings.Contains(said, HandAcceptCommand) || !strings.Contains(said, HandDropCommand) || strings.Contains(said, "picked up") {
		t.Fatalf("a hand edit of another person's row said:\n%s", said)
	}
	if head() != full || status() == "" {
		t.Fatalf("a held hand edit was committed or put back (head %s, want %s; status %q)", head(), full, status())
	}
	// the drop puts the file back
	if said = pickUpWith(WithHandAsk(background(), false, true)); !strings.Contains(said, "dropped 1 change made by hand") || head() != full || status() != "" {
		t.Fatalf("the drop (head %s, want %s; status %q) said:\n%s", head(), full, status(), said)
	}

	// 2. old contents over more own rows than the limit: held, all listed
	// for --json, nothing committed
	for _, p := range mine {
		rewrite(p, "note number 9 as it was last month")
	}
	ask := WithHandAsk(background(), false, false)
	said = pickUpWith(ask)
	if !strings.Contains(said, "hand changes held: 4 row files were changed by hand") || !strings.Contains(said, "(4 edited, 0 deleted; more than 3 at once)") || strings.Contains(said, "picked up") || head() != full {
		t.Fatalf("a bulk hand edit (head %s, want %s) said:\n%s", head(), full, said)
	}
	held := HandHeld(ask)
	if len(held) != len(mine) {
		t.Fatalf("the run's held list has %d entries, want %d: %+v", len(held), len(mine), held)
	}
	for _, h := range held {
		if h.Clone != clone || h.Change != opssync.HandEdited || !h.Own || len(h.Fields) != 1 || h.Fields[0] != "body" || h.Table != string(schema.TableMemories) {
			t.Fatalf("a held entry reads %+v", h)
		}
	}
	// 2b. devco:D-1067 (owner decision 15): the sync that holds them exits
	// E_REFUSED like a held push, every held file in the --json error's
	// details.hand_held; the held line is said once, the files stay
	said, serr := syncWith(WithHandAsk(background(), false, false))
	if errs.CodeOf(serr) != errs.Refused {
		t.Fatalf("a sync that held 4 hand changes returned %v, want E_REFUSED (exit 23)\n%s", serr, said)
	}
	env := errs.EnvelopeOf(serr)
	if env.Error.Exit != 23 || env.Error.Details == nil || len(env.Error.Details.HandHeld) != len(mine) {
		t.Fatalf("the held sync's envelope: %+v", env.Error)
	}
	wantIDs := map[string]bool{}
	for _, p := range mine {
		wantIDs[strings.TrimSuffix(filepath.Base(p), ".json")] = true
	}
	for _, h := range env.Error.Details.HandHeld {
		if !wantIDs[h.ID] || h.Clone != clone || h.Change != opssync.HandEdited || !h.Own {
			t.Fatalf("a held entry of the error reads %+v (want one of %v)", h, wantIDs)
		}
	}
	envJSON, jerr := json.Marshal(env)
	if jerr != nil || !strings.Contains(string(envJSON), `"details":{"hand_held":[`) {
		t.Fatalf("the --json error carries no details.hand_held: %s (%v)", envJSON, jerr)
	}
	if strings.Count(said, "hand changes held: 4 row files were changed by hand") != 1 || !strings.Contains(serr.Error(), "held 4 row files changed by hand in store clone "+clone) || head() != full || status() == "" {
		t.Fatalf("the held sync (head %s, want %s; status %q) said:\n%s\nerror: %v", head(), full, status(), said, serr)
	}
	// 3. the accept adopts them through the engine: one commit, clean
	// clone, and a sync that holds nothing exits 0
	if said, serr = syncWith(WithHandAsk(background(), true, false)); serr != nil || !strings.Contains(said, "picked up 4 rows edited by hand") || head() == full || status() != "" {
		t.Fatalf("the accept (head %s; status %q; error %v) said:\n%s", head(), status(), serr, said)
	}
	adopted := head()
	if said, serr = syncWith(WithHandAsk(background(), false, false)); serr != nil || strings.Contains(said, "held") {
		t.Fatalf("a clean sync returned %v and said:\n%s", serr, said)
	}

	// 4. edits and deletes are counted together: 2 + 2 own rows are held
	rewrite(mine[0], "note number 8 again")
	rewrite(mine[1], "note number 8 again")
	for _, p := range mine[2:] {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if said = pickUpWith(background()); !strings.Contains(said, "(2 edited, 2 deleted; more than 3 at once)") || head() != adopted {
		t.Fatalf("2 hand edits and 2 hand deletes (head %s, want %s) said:\n%s", head(), adopted, said)
	}
	gitIn(t, clone, nil, "checkout", "--", filepath.ToSlash(mustRel(clone, mine[3])))

	// 5. up to the limit of the person's own rows: taken as documented
	if said = pickUpWith(background()); !strings.Contains(said, "picked up 3 rows edited by hand") || strings.Contains(said, "held") || head() == adopted || status() != "" {
		t.Fatalf("2 hand edits and 1 hand delete of own rows (status %q) said:\n%s", status(), said)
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

// TestHandHeldErrorCarriesEveryHeldFile: the error of a sync that held hand
// changes (owner decision 15, devco:D-1067): E_REFUSED with the list in
// details, a sync's own lore error keeps its code and gains the list, and
// nothing held changes nothing.
func TestHandHeldErrorCarriesEveryHeldFile(t *testing.T) {
	held := []opssync.HandHeld{
		{Clone: "/b", Path: "org/memories/mem_2.json", Table: "memories", ID: "mem_2", Change: opssync.HandDeleted},
		{Clone: "/a", Path: "org/memories/mem_1.json", Table: "memories", ID: "mem_1", Change: opssync.HandEdited, Fields: []string{"body"}, Own: true},
	}
	if handHeldError(nil, nil) != nil {
		t.Fatal("nothing held is no error")
	}
	other := errs.New(errs.StoreUnreachable, "sync: 1 store(s) answer that there is no repository")
	if got := handHeldError(other, nil); got != other {
		t.Fatalf("nothing held changed the error: %v", got)
	}
	err := handHeldError(nil, held)
	env := errs.EnvelopeOf(err).Error
	if env.Code != errs.Refused || env.Exit != 23 || env.Details == nil || len(env.Details.HandHeld) != 2 || env.Details.HandHeld[1].ID != "mem_1" {
		t.Fatalf("the held error: %+v", env)
	}
	if !strings.Contains(env.Message, "held 2 row files changed by hand in store clones /a and /b") || !strings.Contains(env.Hint, HandAcceptCommand) || !strings.Contains(env.Hint, HandDropCommand) || !strings.Contains(env.Hint, "details.hand_held") {
		t.Fatalf("the held error's text: %q / %q", env.Message, env.Hint)
	}
	if env.Next == nil || len(env.Next.AddArgsOneOf) != 2 || env.Next.AddArgsOneOf[0][0] != "--accept-hand" || env.Next.AddArgsOneOf[1][0] != "--drop-hand" {
		t.Fatalf("the held error's next: %+v", env.Next)
	}
	if one := errs.EnvelopeOf(handHeldError(nil, held[1:])).Error.Message; !strings.Contains(one, "held 1 row file changed by hand in store clone /a;") {
		t.Fatalf("one held file: %q", one)
	}
	both := errs.EnvelopeOf(handHeldError(other, held)).Error
	if both.Code != errs.StoreUnreachable || both.Details == nil || len(both.Details.HandHeld) != 2 {
		t.Fatalf("a failed sync that also held hand changes: %+v", both)
	}
}
