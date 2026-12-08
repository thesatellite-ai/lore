package wire

import (
	"reflect"
	"testing"
)

// TestParseAddedFilesReplacedText (#268, devco:D-1080): a -U0 hunk's
// removed lines are the text its added lines replaced; a hunk that only
// adds replaced nothing; content lines that look like headers ("+++ …",
// "--- …") stay content; a merge's added line carries each parent's
// replaced text. Break-verified: with endHunk recording nothing every
// replaced text is "".
func TestParseAddedFilesReplacedText(t *testing.T) {
	patch := "diff --git a/docs/a.md b/docs/a.md\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/docs/a.md\n" +
		"+++ b/docs/a.md\n" +
		"@@ -3 +3 @@\n" +
		"-| one | two | old end |\n" +
		"+| one | two | new end |\n" +
		"@@ -7,2 +7,3 @@\n" +
		"--- a/x\n" +
		"-second old\n" +
		"+++ b/y\n" +
		"+second new\n" +
		"+third new\n" +
		"@@ -20,0 +22 @@\n" +
		"+appended\n"
	fs := parseAddedFiles(patch)
	if len(fs) != 1 || fs[0].path != "docs/a.md" {
		t.Fatalf("files = %+v, want docs/a.md only (a content line is no header)", fs)
	}
	want := map[int]string{3: "| one | two | old end |", 7: "-- a/x\nsecond old", 8: "-- a/x\nsecond old", 9: "-- a/x\nsecond old", 22: ""}
	if !reflect.DeepEqual(fs[0].was, want) {
		t.Fatalf("was = %#v, want %#v", fs[0].was, want)
	}
	if !reflect.DeepEqual(fs[0].lines, map[int]bool{3: true, 7: true, 8: true, 9: true, 22: true}) {
		t.Fatalf("lines = %v", fs[0].lines)
	}

	const merge = "3333333333333333333333333333333333333333"
	side := func(old string) string {
		return "diff --git a/f b/f\nindex 1111111..4444444 100644\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-" + old + "\n+new line\n"
	}
	ch := PushChanges(merge+"\n"+side("first parent line")+merge+"\n"+side("second parent line"), map[string]int{merge: 2})
	if got := ch.Was["4444444"][1]; !reflect.DeepEqual(got, []string{"first parent line", "second parent line"}) {
		t.Fatalf("merge replaced text = %q, want each parent's", got)
	}
	if !ch.Added["4444444"][1] {
		t.Fatalf("merge added = %v, want line 1", ch.Added)
	}
}
