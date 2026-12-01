package app

import (
	"strings"
	"testing"
)

// TestAskYesOnlyOnYes (devco:D-1046): only "y" or "yes" pushes a client
// repo's landing to its default branch; anything else, EOF included, is no.
func TestAskYesOnlyOnYes(t *testing.T) {
	for in, want := range map[string]bool{"y\n": true, "YES\n": true, " yes \n": true, "n\n": false, "\n": false, "": false, "sure\n": false} {
		var w strings.Builder
		if got := askYes(&w, strings.NewReader(in), "push? [y/N]: "); got != want {
			t.Errorf("answer %q: got %v, want %v", in, got, want)
		}
		if w.String() != "push? [y/N]: " {
			t.Errorf("question printed as %q", w.String())
		}
	}
}
