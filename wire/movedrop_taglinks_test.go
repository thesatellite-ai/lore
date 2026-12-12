package wire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine/attach"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
)

// tagLinkFile writes a v0.1.17 entity_tags link file (as a migrated repo
// keeps it, `_v: 2`) tagging the memory id with tag, and returns its path.
func tagLinkFile(t *testing.T, repo, link, memory, tag string) string {
	t.Helper()
	p := filepath.Join(repo, ".lore", "data", "entity_tags", link+".json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	doc := `{"_table": "entity_tags", "_v": 2, "created_at": "2026-11-01T09:00:00.000000000Z", "entity_id": "` + memory +
		`", "entity_table": "memories", "id": "` + link + `", "tag_id": "` + tag + `", "updated_at": "2026-11-01T09:00:00.000000000Z"}` + "\n"
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestMoveOutOfLinkedRepoTakesTagLinks (devco:D-1083, issue #271
// reopened): a repo that kept rows before it was linked to a store held,
// after every row moved, 92 v0.1.17 entity_tags links of the moved rows in
// .lore/data; with .lore/ ignored they blocked `lore sync`. Now a move out
// of a linked repo takes a row's tag links with it (their tags travel in
// the row's tag_ids, folded by the migration), keeps the links of rows
// that stay, and once the repo keeps no rows of its own says so, naming
// the rest as bookkeeping. A link an older move left behind (its row is
// long gone) stays on disk: lore never deletes it unasked, and it blocks
// nothing (dataignore.IgnoredRowFiles).
// Break-verified: without movedTagLinks the moved memory's link file stays
// and W_TAG_LINKS_MOVED is missing; without repoBookkeepingOnly no
// W_REPO_NO_ROWS line.
func TestMoveOutOfLinkedRepoTakesTagLinks(t *testing.T) {
	t.Parallel()
	url := folderStoreAt(t, orgStoreID, rowfs.VisibilityInternal)
	repo := gitRepo(t)
	a := openWith(t, repo, Options{
		OrgStores: func(context.Context) ([]attach.Store, error) {
			return []attach.Store{{Name: "team", URL: url, Folder: "sync"}}, nil
		},
		RepoLinkTarget: func(context.Context) string { return "team/sync" },
	})
	withProject(t, a)
	first := idOf(t, mustRun(t, a, opsmemory.OpAdd, `{"body":"the cache warms at boot","to":"repo"}`))
	second := idOf(t, mustRun(t, a, opsmemory.OpAdd, `{"body":"the queue drains at night","to":"repo"}`))
	const tag = "tag_019a00000000700080000000000000a1"
	firstLink := tagLinkFile(t, repo, "etg_019a00000000700080000000000000b1", first, tag)
	secondLink := tagLinkFile(t, repo, "etg_019a00000000700080000000000000b2", second, tag)
	orphan := tagLinkFile(t, repo, "etg_019a00000000700080000000000000b3", "mem_019a00000000700080000000000000c1", tag)

	out, err := run(t, a, opsmemory.OpMove, `{"id":"`+first+`","to":"team"}`, true)
	if err != nil {
		t.Fatalf("move first: %v", err)
	}
	if _, serr := os.Stat(firstLink); serr == nil {
		t.Fatalf("the moved memory's tag link stayed in .lore/data")
	}
	if _, serr := os.Stat(secondLink); serr != nil {
		t.Fatalf("the tag link of a memory that stays was removed: %v", serr)
	}
	if !strings.Contains(out, string(WarnTagLinksMoved)) || strings.Contains(out, string(WarnRepoNoRows)) {
		t.Fatalf("first move: want %s and no %s while a memory stays:\n%s", WarnTagLinksMoved, WarnRepoNoRows, out)
	}
	moved := MovedOut(background(), repo)
	if _, ok := moved[".lore/data/entity_tags/etg_019a00000000700080000000000000b1.json"]; !ok {
		t.Fatalf("the link's removal is not recorded as moved out (the pre-commit would refuse it): %v", moved)
	}

	out, err = run(t, a, opsmemory.OpMove, `{"id":"`+second+`","to":"team"}`, true)
	if err != nil {
		t.Fatalf("move second: %v", err)
	}
	if !strings.Contains(out, string(WarnRepoNoRows)) || !strings.Contains(out, "this repo keeps no rows of its own now: they live in team") {
		t.Fatalf("last move: want %s naming the store folder:\n%s", WarnRepoNoRows, out)
	}
	if _, serr := os.Stat(orphan); serr != nil {
		t.Fatalf("a link an older move left behind was deleted unasked: %v", serr)
	}
}
