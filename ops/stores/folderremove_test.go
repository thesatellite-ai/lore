package stores

import (
	"errors"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
)

// TestFolderRemoveWords: the refusal names the counts and every next
// step; the question and the result name the push mode, and a purge's
// result says how to get the rows back.
func TestFolderRemoveWords(t *testing.T) {
	c := FolderContents{Store: "acme", Folder: "client_a", ProjectID: "prj_1", Rows: 3, Trashed: 1, Links: 2, Push: "batch"}
	var e *errs.Error
	if err := notEmptyErr(c); !errors.As(err, &e) || e.Code != errs.Refused || !strings.Contains(e.Message, "4 rows (1 in the trash) and 2 repo links") {
		t.Fatalf("refusal: %v", err)
	}
	for _, want := range []string{"lore move", "lore org unlink --org <org>", "--project client_a", "--purge"} {
		if !strings.Contains(e.Hint, want) {
			t.Errorf("hint %q lacks %q", e.Hint, want)
		}
	}
	if q := removeQuestion(c); !strings.Contains(q, "trash") || !strings.Contains(q, "next batch push") {
		t.Errorf("question %q", q)
	}
	empty := FolderContents{Store: "acme", Folder: "x", ProjectID: "prj_2", Push: "now"}
	if !empty.Empty() || !strings.Contains(removeQuestion(empty), "pushed at once") {
		t.Errorf("empty question %q", removeQuestion(empty))
	}
	if links := (FolderContents{Links: 1}); links.Empty() || !strings.Contains(notEmptyErr(links).Error(), "1 repo link") {
		t.Errorf("a folder with only a link must be refused naming it: %v", notEmptyErr(links))
	}
	// devco:D-1160 (hunt H-421): a folder `lore move --from` emptied holds
	// only bookkeeping rows; it is empty (no --purge), the question names
	// them, and the refusal of a folder with notes prints a move that
	// takes them all and a purge that runs as printed (with --confirm)
	left := FolderContents{Store: "me", Folder: "feeds", ProjectID: "prj_3", Push: "manual"}
	left.AddLeftover("secret_allows")
	left.AddLeftover("projects")
	left.AddLeftover("secret_allows")
	if !left.Empty() {
		t.Fatalf("bookkeeping rows alone must not need --purge: %+v", left)
	}
	if q := removeQuestion(left); !strings.Contains(q, "holds no note, only 3 bookkeeping rows (projects 1, secret_allows 2)") || !strings.Contains(q, "git history keeps them") {
		t.Errorf("leftover question %q", q)
	}
	if text := RemovedOut(left).Text(); !strings.Contains(text, "with its 3 bookkeeping rows") || strings.Contains(text, "trash") {
		t.Errorf("leftover result %q", text)
	}
	mixed := FolderContents{Store: "acme", Folder: "client_a", Rows: 2, Links: 1}
	mixed.AddLeftover("projects")
	if msg := notEmptyErr(mixed).Error(); !strings.Contains(msg, "holds 2 rows, 1 repo link and 1 bookkeeping row (projects 1);") {
		t.Errorf("refusal of notes, a link and the project row: %q", msg)
	}
	if hint := notEmptyErr(c).(*errs.Error).Hint; !strings.Contains(hint, "lore move --from acme/client_a --to <store>") || !strings.Contains(hint, "--purge --confirm`") {
		t.Errorf("hint %q: the move takes every note and the purge runs as printed", hint)
	}
	out := RemovedOut(c)
	out.Batch, out.Note = "bat_1", "committed here"
	text := out.Text()
	for _, want := range []string{"removed folder client_a (prj_1) from acme", "4 rows", "lore trash restore --id bat_1", "lore store folder add --store acme --folder client_a", "committed here"} {
		if !strings.Contains(text, want) {
			t.Errorf("text %q lacks %q", text, want)
		}
	}
	if !strings.Contains(RemovedOut(empty).Text(), "removed folder x") || strings.Contains(RemovedOut(empty).Text(), "trash") {
		t.Errorf("empty text %q", RemovedOut(empty).Text())
	}
}
