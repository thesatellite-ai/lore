package wire

// ask_client_test.go — bug hunt H-339 (devco D-1076): in a client repo
// `lore ask` read through the `lore sql` lens, which leaves the internal
// stores out unless --internal (CFG4). A client repo's linked folder is
// internal, so ask answered "(no answer)" for a note `lore search` found
// there. Its searched: line named the bare store, never the folder read.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/op"
	opsask "github.com/thesatellite-ai/lore/ops/ask"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
)

// TestAskReadsClientRepoInternalStoresH339: in a client repo ask answers
// from an internal store attached at a folder, as search does, and an
// empty answer's searched: line names that store by the folder it reads.
func TestAskReadsClientRepoInternalStoresH339(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	writeStoresYAML(t, repo, "stores:\n"+
		"  - name: agency\n    url: "+folderStoreAt(t, folderStore, rowfs.VisibilityShareable)+"\n"+
		"  - name: golang\n    url: "+folderStoreAt(t, secondStore, rowfs.VisibilityInternal)+"\n    folder: widgets\n")
	a := openWith(t, repo, Options{RepoIsClient: func(context.Context) (bool, error) { return true, nil }})
	withProject(t, a)
	body := "all app connections go through pgbouncer in transaction mode"
	if _, err := run(t, a, opsmemory.OpAdd, `{"body":"`+body+`","to":"golang","create":true}`, true); err != nil {
		t.Fatalf("memory add --to golang: %v", err)
	}
	ask := func(q string) (string, map[string]json.RawMessage) {
		t.Helper()
		e, ok := a.Registry().Lookup(opsask.OpRun)
		if !ok {
			t.Fatalf("no op %s", opsask.OpRun)
		}
		res, err := a.Run(background(), e, op.JSONDecoder{Body: []byte(`{"query":"` + q + `"}`)}, op.Caller{})
		if err != nil {
			t.Fatalf("ask %q: %v", q, err)
		}
		text, _ := res.Text()
		raw, err := res.JSON()
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatalf("ask %q --json: %v: %s", q, err, raw)
		}
		return text, top
	}
	if text, _ := ask("pgbouncer"); !strings.Contains(text, "pgbouncer in transaction mode") || !strings.Contains(text, "golang/widgets") {
		t.Fatalf("ask in a client repo left out the internal store's row:\n%s", text)
	}
	text, top := ask("zzqqnothinghere")
	if !strings.Contains(text, "searched: repo, agency, golang/widgets (") {
		t.Fatalf("searched: line does not name the folder it read:\n%s", text)
	}
	var s struct {
		Stores []string `json:"stores"`
	}
	if err := json.Unmarshal(top[SearchedField], &s); err != nil || !strings.Contains(strings.Join(s.Stores, ","), "golang/widgets") {
		t.Fatalf("--json searched.stores = %s (%v), want golang/widgets", top[SearchedField], err)
	}
}
