package gitcommit

import "testing"

// TestIsGuessedAddressD1170: the addresses git or an older lore made up
// from the OS user and the host name are guessed; a chosen one never is.
func TestIsGuessedAddressD1170(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		email, host string
		guessed     bool
	}{
		{"alice@devbox", "devbox", true},
		{"alice@devbox", "devbox.corp.example", true},
		{"alice@devbox.corp.example", "devbox.corp.example", true},
		{"Alice@DEVBOX", "devbox", true},
		{"alice@laptop.local", "", true},
		{"alice@laptop.(none)", "other", true},
		{"alice@build.localdomain", "other", true},
		{"alice@localhost", "", true},
		{"alice@example.com", "devbox", false},
		{"alice@corp.example", "devbox.corp.example", false},
		{"alice@devbox.example", "devbox", false},
		{"", "devbox", false},
		{"devbox", "devbox", false},
		{"alice@", "devbox", false},
	} {
		if got := isGuessedAddressOn(c.email, c.host); got != c.guessed {
			t.Errorf("isGuessedAddressOn(%q, %q) = %v, want %v", c.email, c.host, got, c.guessed)
		}
	}
}
