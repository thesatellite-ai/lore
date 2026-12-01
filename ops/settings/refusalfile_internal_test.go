package settings

import "testing"

// TestRefusalFileKeepsTheRepoTopPath (H-310, #231, devco:D-1047): `lore
// leaks allow --from-refusal` stores the file exactly as the refusal names
// it (relative to the repo top, the key the commit check compares with),
// never re-read from the working directory, which in a lore project in a
// subfolder named another file; a path a hand edit made absolute or
// escaping is refused.
func TestRefusalFileKeepsTheRepoTopPath(t *testing.T) {
	for in, want := range map[string]string{
		"docs/prompts.md":   "docs/prompts.md",
		"./docs/prompts.md": "docs/prompts.md",
		"docs//a/../b.md":   "docs/b.md",
	} {
		if got, err := refusalFile(in); err != nil || got != want {
			t.Errorf("refusalFile(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"/etc/passwd", "../outside.md", "a/../../b", ".", ""} {
		if got, err := refusalFile(bad); err == nil {
			t.Errorf("refusalFile(%q) = %q, want a refusal", bad, got)
		}
	}
}
