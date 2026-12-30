package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// heldRules is an org with must rules of the admin's in web/, each changed
// by someone who may not: removed, made a tombstone, trashed, edited and
// moved to org/ by hand, plus one nobody touched.
type heldRules struct {
	o                                                   orgTeam
	removed, tombstoned, trashed, edited, moved, spared ids.AnyID
}

func webRule(id ids.AnyID) string { return "web/rules/" + id.String() + ".json" }

func newHeldRules(t *testing.T) heldRules {
	t.Helper()
	h := heldRules{o: newOrgTeam(t)}
	files := map[string]string{}
	for _, id := range []*ids.AnyID{&h.removed, &h.tombstoned, &h.trashed, &h.edited, &h.moved, &h.spared} {
		*id = prefixedID(t, ids.PrefixRule)
		files[webRule(*id)] = ruleAt(*id, h.o.boss.actor, "2026-01-05T00:00:00.000Z", "must", "review every migration")
	}
	h.o.h.commit(h.o.boss.email, files)
	stamp := `"_v":2,"_hlc":"2026-01-06T00:00:00.000Z/0000/` + h.o.max.actor.String() + `"`
	h.o.h.commit("eve@elsewhere.test", map[string]string{
		webRule(h.removed):        "",
		webRule(h.tombstoned):     `{"_table":"rules",` + stamp + `,"id":"` + h.tombstoned.String() + `","_deleted":true}` + "\n",
		webRule(h.trashed):        strings.Replace(files[webRule(h.trashed)], `"body"`, `"deleted_at":"2026-01-06T00:00:00Z","body"`, 1),
		webRule(h.edited):         strings.Replace(files[webRule(h.edited)], "review every migration", "review nothing", 1),
		webRule(h.moved):          "",
		orgPath("rules", h.moved): files[webRule(h.moved)],
	})
	return h
}

// TestHeldByIDNamesWhatReadsServe (devco:D-1185): for an id with a held
// change, HeldByID says in which folder reads still serve the row and
// whether its file is gone, so a lookup by id finds what a list shows.
func TestHeldByIDNamesWhatReadsServe(t *testing.T) {
	t.Parallel()
	h := newHeldRules(t)
	b := orgFolderClone(t, h.o.h.remote)
	type at struct {
		folder       string
		served, gone bool
	}
	for _, c := range []struct {
		name string
		id   ids.AnyID
		want []at
	}{
		{"removed", h.removed, []at{{"web", true, true}}},
		{"tombstone", h.tombstoned, []at{{"web", true, true}}},
		{"trashed", h.trashed, []at{{"web", true, true}}},
		{"edited", h.edited, []at{{"web", true, false}}},
		{"moved", h.moved, []at{{"org", false, false}, {"web", true, true}}},
		{"untouched", h.spared, nil},
	} {
		got, err := b.HeldByID(context.Background(), c.id)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: %d held changes, want %d: %+v", c.name, len(got), len(c.want), got)
			continue
		}
		for i, w := range c.want {
			if (at{got[i].Folder, got[i].Served, got[i].Gone}) != w {
				t.Errorf("%s: held in %s served %v gone %v, want %+v", c.name, got[i].Folder, got[i].Served, got[i].Gone, w)
			}
			if got[i].Removal() != (got[i].PutBack != "") {
				t.Errorf("%s: put back %q with removal %v", c.name, got[i].PutBack, got[i].Removal())
			}
		}
		if b.MayHold(c.id) != (len(c.want) > 0) {
			t.Errorf("%s: MayHold = %v", c.name, b.MayHold(c.id))
		}
	}
}

// TestFindInFoldersSeesAHeldRemoval (devco:D-1185): a pointer at a row
// whose removal is held is one at a row of that folder (F15 refuses it),
// never at no row; a row really gone is in no folder.
func TestFindInFoldersSeesAHeldRemoval(t *testing.T) {
	t.Parallel()
	h := newHeldRules(t)
	h.o.h.commit(h.o.boss.email, map[string]string{webRule(h.spared): ""}) // the admin's own removal
	b := orgFolderClone(t, h.o.h.remote)
	for _, c := range []struct {
		id    ids.AnyID
		want  string
		found bool
	}{{h.removed, "web", true}, {h.spared, "", false}} {
		folder, found, err := b.FindInFolders(context.Background(), "rules", c.id)
		if err != nil || folder != c.want || found != c.found {
			t.Errorf("FindInFolders = %q, %v, %v; want %q, %v", folder, found, err, c.want, c.found)
		}
	}
}

// TestWriteOfAHeldRemovalNamesTheHold (devco:D-1185): a write of a row
// whose removal is held is refused naming the hold in a process that read
// the row through the saved row view only, where it answered a bare "row
// changed since it was read"; the commands it prints put the file back and
// end the hold, for a removal in a plain commit and one in a merge.
func TestWriteOfAHeldRemovalNamesTheHold(t *testing.T) {
	t.Parallel()
	for _, merge := range []bool{false, true} {
		o := newOrgTeam(t)
		id := prefixedID(t, ids.PrefixRule)
		o.h.commit(o.boss.email, map[string]string{orgPath("rules", id): ruleAt(id, o.boss.actor, "2026-01-05T00:00:00.000Z", "must", "review every migration")})
		if merge {
			gitT(t, o.h.dir, "switch", "--quiet", "-c", "side", "HEAD~1")
			o.h.commitLocal(o.max.email, map[string]string{"side.txt": "x"})
			gitT(t, o.h.dir, "switch", "--quiet", testBranch)
			gitT(t, o.h.dir, "-c", "user.name=x", "-c", "user.email="+o.max.email, "merge", "--quiet", "--no-ff", "--no-commit", "side")
		}
		o.h.commit(o.max.email, map[string]string{orgPath("rules", id): ""})
		b := orgFolderClone(t, o.h.remote)
		ctx := context.Background()
		cur, err := b.Get(ctx, "rules", id)
		if err != nil {
			t.Fatalf("merge %v: the accepted version is not served: %v", merge, err)
		}
		authorityCache.Lock()
		delete(authorityCache.byWork, b.work) // a process that read the saved row view only
		authorityCache.Unlock()
		next := cur
		next.HLC.Wall = cur.HLC.Wall.AddDate(0, 1, 0)
		r, err := next.Decode()
		if err != nil {
			t.Fatal(err)
		}
		r.HLC = next.HLC
		if next, err = store.FromRow(row.Row{Table: r.Table, ID: r.ID, HLC: r.HLC, Fields: r.Fields}); err != nil {
			t.Fatal(err)
		}
		err = b.Write(ctx, []store.Change{{Row: next, Expect: cur.HLC}})
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.PolicyDenied || !strings.Contains(err.Error(), "held back in this store") {
			t.Fatalf("merge %v: write of a held removal = %v; want E_POLICY_DENIED naming the hold", merge, err)
		}
		_, cmd, ok := strings.Cut(e.Hint, "to put the file back: `")
		cmd, _, _ = strings.Cut(cmd, " && lore sync`")
		if !ok || cmd == "" {
			t.Fatalf("merge %v: no commands in the hint %q", merge, e.Hint)
		}
		for _, c := range strings.Split(cmd, " && ") {
			args := strings.Fields(c)
			gitT(t, b.work, append([]string{"-c", "user.name=Boss", "-c", "user.email=" + o.boss.email}, args[3:]...)...) // after "git -C <dir>"
		}
		if why := heldReason(t, b, id); why != "" {
			t.Errorf("merge %v: still held after the printed commands: %s", merge, why)
		}
		if _, err := os.Stat(filepath.Join(b.work, orgPath("rules", id))); err != nil {
			t.Errorf("merge %v: the file is not back: %v", merge, err)
		}
	}
}
