package wire

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// asideApp is an App in a plain folder whose setup has one org store with
// the folders org and web, so every write naming one opens it alone
// (openStoreOnlyOn).
func asideApp(t *testing.T) *App {
	t.Helper()
	url := folderStoreAt(t, orgStoreID, rowfs.VisibilityInternal)
	hook := func(context.Context) ([]attach.Store, error) {
		return []attach.Store{{Name: rosterStore, URL: url, Folder: "org"}, {Name: "acme/web", URL: url, Folder: "web"}}, nil
	}
	a, err := New(Options{RepoDir: t.TempDir(), Home: t.TempDir(), FlagActor: testEmail, OrgStores: hook, Wall: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	})
	return a
}

// asideAdd is the memory.add line into folder to.
func asideAdd(t *testing.T, a *App, to, text string) (op.Entry, op.Decoder) {
	t.Helper()
	e, ok := a.Registry().Lookup("memory.add")
	if !ok {
		t.Fatal("no memory.add")
	}
	return e, op.JSONDecoder{Body: []byte(`{"to":"` + to + `","body":"` + text + `"}`)}
}

// TestStagedLinesKeepTheirStoresOpenD1182 (bug hunt H-443, issue #90): the
// lines of one batch, each naming its store outside a repo, are written
// together. Before, line 2's open closed the store line 1's rows wait for
// and line 2's own policy read failed "git: closed". Lines naming one place
// share one open, and no open outlives the run.
func TestStagedLinesKeepTheirStoresOpenD1182(t *testing.T) {
	t.Parallel()
	a := asideApp(t)
	end := a.beginRun() // the batch's own run
	sctx := engine.Staging(engine.WithConfirmed(background()))
	opens := map[*state]bool{}
	for i, to := range []string{string(rosterStore), "acme/web", string(rosterStore), "acme/web", string(rosterStore)} {
		e, d := asideAdd(t, a, to, "shelf "+strconv.Itoa(i)+" holds widgets")
		if _, err := a.RunLine(sctx, e, d); err != nil {
			t.Fatalf("line %d to %s: %v", i+1, to, err)
		}
		opens[a.st] = true
	}
	if len(opens) != 2 {
		t.Errorf("5 lines to 2 places used %d opens, want one per place", len(opens))
	}
	if written, _, err := engine.CommitEach(sctx); err != nil || len(written) != 2 {
		t.Fatalf("CommitEach wrote %v, %v; want both folders", written, err)
	}
	// the same first writes as single commands: where they leave actor rows
	ref := asideApp(t)
	actors := map[store.Source]int{}
	for _, to := range []store.Source{rosterStore, "acme/web"} {
		e, d := asideAdd(t, ref, string(to), "a single note")
		if _, err := ref.Run(background(), e, d, op.Caller{Yes: true}); err != nil {
			t.Fatal(err)
		}
		rows, err := ref.st.eng.List(background(), to, schema.TableActors)
		if err != nil {
			t.Fatal(err)
		}
		actors[to] = len(rows)
	}
	if actors[rosterStore] == 0 {
		t.Fatal("a single add into the org folder left no actor row: the comparison proves nothing")
	}
	for st := range opens {
		for _, name := range []store.Source{rosterStore, "acme/web"} {
			if st.here != name {
				continue
			}
			want := map[store.Source]int{rosterStore: 3, "acme/web": 2}[name]
			if rows, err := st.eng.List(background(), name, schema.TableMemories); err != nil || len(rows) != want {
				t.Errorf("%s holds %d memories (%v), want %d", name, len(rows), err, want)
			}
			if rows, err := st.eng.List(background(), name, schema.TableActors); err != nil || len(rows) != actors[name] {
				t.Errorf("%s holds %d actor rows (%v), the single commands leave %d", name, len(rows), err, actors[name])
			}
		}
	}
	end()
	if len(a.aside) != 0 {
		t.Errorf("%d states stay open after the run", len(a.aside))
	}
	for st := range opens {
		_, err := st.eng.List(background(), st.here, schema.TableMemories)
		if st != a.st && !errors.Is(err, store.ErrClosed) {
			t.Errorf("the state of %s was set aside and never closed (%v)", st.here, err)
		}
		if st == a.st && err != nil {
			t.Errorf("the App's own state was closed with the ones set aside: %v", err)
		}
	}
}

// TestConcurrentWritesToOtherFoldersD1182: a serving App (lore api) runs
// requests at the same time; one that opens another folder must not close
// the store under the others.
func TestConcurrentWritesToOtherFoldersD1182(t *testing.T) {
	t.Parallel()
	a := asideApp(t)
	end := a.beginRun() // a request still running
	defer end()
	first, d := asideAdd(t, a, string(rosterStore), "the first request")
	if _, err := a.Run(background(), first, d, op.Caller{Yes: true}); err != nil {
		t.Fatal(err)
	}
	held := a.st
	var wg sync.WaitGroup
	for i := range 4 {
		e, d := asideAdd(t, a, []string{"acme/web", string(rosterStore)}[i%2], "request "+strconv.Itoa(i))
		wg.Go(func() {
			if _, err := a.Run(background(), e, d, op.Caller{Yes: true}); errors.Is(err, store.ErrClosed) {
				t.Errorf("request %d ran on a closed store: %v", i, err)
			}
		})
	}
	wg.Wait()
	if _, err := held.eng.List(background(), rosterStore, schema.TableMemories); err != nil {
		t.Errorf("the store of the running request was closed under it: %v", err)
	}
}
