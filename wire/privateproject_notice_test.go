package wire

import (
	"strings"
	"testing"
)

// TestPrivateProjectNoticeLinkedRepo (devco:D-1081, issue #271): the
// private-project line a commit hook prints said "nothing reaches
// teammates" in a repo linked to a store, whose rows live in the store
// and reach teammates through `lore sync`. It now says so for a repo with
// no data folder of its own, and keeps the old ending where the rows do
// sit in the ignored .lore/data. Break-verified: dropping the holdsData
// branch fails the linked case.
func TestPrivateProjectNoticeLinkedRepo(t *testing.T) {
	linked := PrivateProjectNotice("/w/app", ".gitignore:1:/.lore/", false)
	if strings.Contains(linked, "nothing reaches teammates") || !strings.Contains(linked, "they live in its linked store, which `lore sync` still sends to teammates") {
		t.Fatalf("linked repo line:\n%s", linked)
	}
	own := PrivateProjectNotice("/w/app", ".gitignore:1:/.lore/", true)
	if !strings.Contains(own, "nothing reaches teammates (to share them, remove that rule)") || !strings.Contains(own, "(ignored by .gitignore:1:/.lore/)") {
		t.Fatalf("own rows line:\n%s", own)
	}
}
