package identity

import (
	"os"
	"path/filepath"
	"testing"
)

// TestConfiguredNeverGuessesD1166: Configured answers only an identity
// set in lore's config, never git's, the OS user's or the machine's.
func TestConfiguredNeverGuessesD1166(t *testing.T) {
	home := t.TempDir()
	if r, ok := Configured(Inputs{Home: home, Getenv: func(string) string { return "alice" }, Dir: t.TempDir()}); ok {
		t.Fatalf("nothing configured: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(home, SaltFile)); err == nil {
		t.Fatal("Configured wrote a salt file")
	}
	in := Inputs{Home: home, Config: Config{Identity: Entry{Key: "human:alice@example.com", Name: "Alice Example"}}}
	r, ok := Configured(in)
	if !ok || r.Step != StepTop || r.StableKey != "human:alice@example.com" {
		t.Fatalf("top-level: %+v %v", r, ok)
	}
	in.Org = &Org{Name: "acme", Identity: Entry{Key: "human:alice@acme.example", Name: "Alice"}}
	if r, ok := Configured(in); !ok || r.Step != StepOrg || r.Org != "acme" {
		t.Fatalf("org entry: %+v %v", r, ok)
	}
	in.Org = &Org{Name: "acme"}
	if r, ok := Configured(in); ok {
		t.Fatalf("org entry with no key: %+v", r)
	}
	for _, s := range []Step{StepOSUser, StepMachine, StepSalt, StepEphemeral} {
		if !s.Guessed() {
			t.Fatalf("%s is guessed", s)
		}
	}
	for _, s := range []Step{StepFlag, StepEnv, StepOrg, StepSetup, StepTop, StepLegacy, StepGit} {
		if s.Guessed() {
			t.Fatalf("%s is not guessed", s)
		}
	}
}
