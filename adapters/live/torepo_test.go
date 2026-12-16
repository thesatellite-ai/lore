package live

import (
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/logic/canonjson"
)

// TestToRepoMarkRoundTripsAndMerges (devco:D-1097): the to_repo mark a
// linked repo's new row carries survives encode/decode and an edit, and a
// merge keeps it only while every side has it (a side an older lore
// rewrote without it keeps the row off the branch).
func TestToRepoMarkRoundTripsAndMerges(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f := NewVersion(nil, canonjson.Object{idKey: canonjson.String("cmt_1")}, now, "act_1")
	f.Block.ToRepo = true
	b, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeFile(b)
	if err != nil || !back.Block.ToRepo {
		t.Fatalf("decoded to_repo = %v (%v), want true: %s", back.Block.ToRepo, err, b)
	}
	if edit := NewVersion(&back, canonjson.Object{idKey: canonjson.String("cmt_1")}, now.Add(time.Minute), "act_1"); !edit.Block.ToRepo {
		t.Fatal("an edit dropped to_repo")
	}
	marked := side{present: true, file: back, block: back.Block}
	plain := marked
	plain.block.ToRepo = false
	if !combineBlocks(marked, side{}).ToRepo || !combineBlocks(marked, marked).ToRepo {
		t.Fatal("a merge of marked sides lost to_repo")
	}
	if combineBlocks(marked, plain).ToRepo || combineBlocks(plain, marked).ToRepo {
		t.Fatal("a merge with an unmarked side kept to_repo")
	}
}
