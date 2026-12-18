package lorehome

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
)

// TestRefuseRealHome (devco:D-1140, bug hunt H-402): with
// LORE_REFUSE_REAL_HOME=1 a run whose HOME is the account's own home, or
// whose lore home or XDG folder lies in it outside the run's own HOME, is
// E_INVALID_INPUT naming the variable; a run with a home of its own, an
// unset or other value, and an unknown account home run as before.
// Break-verified: with RefuseRealHome returning nil the refused cases fail.
func TestRefuseRealHome(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	acct := filepath.Join(root, "home", "pat") // the account's passwd home
	own := filepath.Join(root, "work", "h1")   // a harness's own HOME
	tmp := filepath.Join(root, "tmp")
	env := func(vars map[string]string, home string) Env {
		return Env{
			Lookup: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
			UserHome: func() (string, error) {
				if home == "" {
					return "", errors.New("no home")
				}
				return home, nil
			},
			TempDir: func() string { return tmp },
		}
	}
	on := func(extra ...string) map[string]string {
		m := map[string]string{EnvRefuseRealHome: RefuseOn}
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}
	cases := []struct {
		name    string
		vars    map[string]string
		home    string
		account string
		refuse  string // "" = runs; else a word the refusal names
	}{
		{"flag unset, real home", map[string]string{}, acct, acct, ""},
		{"flag 0, real home", map[string]string{EnvRefuseRealHome: "0"}, acct, acct, ""},
		{"real HOME", on(), acct, acct, "HOME is"},
		{"real HOME through a trailing slash", on(), acct + "/", acct, "HOME is"},
		{"real HOME, LORE_HOME moved out", on(EnvName, filepath.Join(own, ".lore")), acct, acct, "HOME is"},
		{"own HOME, LORE_HOME the real one", on(EnvName, filepath.Join(acct, ".lore")), own, acct, "the lore home"},
		{"own HOME, LORE_HOME a preview home in the real home", on(EnvName, filepath.Join(acct, ".lore-dev")), own, acct, "the lore home"},
		{"own HOME, XDG config in the real home", on("XDG_CONFIG_HOME", filepath.Join(acct, ".config")), own, acct, "XDG_CONFIG_HOME"},
		{"own HOME", on(), own, acct, ""},
		{"own HOME inside the account home", on(), filepath.Join(acct, "scratch", "h2"), acct, ""},
		{"own HOME, XDG inside it", on("XDG_CONFIG_HOME", filepath.Join(own, ".config")), own, acct, ""},
		{"own HOME, XDG in a temp folder inside the account home", on("XDG_CONFIG_HOME", filepath.Join(tmp, "x")), own, root, ""},
		{"account home inside the temp folder, LORE_HOME in it", on(EnvName, filepath.Join(tmp, "pat", ".lore")), own, filepath.Join(tmp, "pat"), "the lore home"},
		{"account home inside the temp folder, HOME is it", on(), filepath.Join(tmp, "pat"), filepath.Join(tmp, "pat"), "HOME is"},
		{"no HOME: the temp fallback", on(), "", acct, ""},
		{"account home unknown", on(), acct, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := env(c.vars, c.home).RefuseRealHome(c.account)
			if c.refuse == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if errs.CodeOf(err) != errs.InvalidInput {
				t.Fatalf("got %v, want E_INVALID_INPUT", err)
			}
			msg := err.Error()
			for _, want := range []string{EnvRefuseRealHome + "=1", c.refuse, c.account} {
				if !strings.Contains(msg, want) {
					t.Errorf("%q does not name %q", msg, want)
				}
			}
			var e *errs.Error
			if !errors.As(err, &e) {
				t.Fatalf("%T is not an *errs.Error", err)
			}
			if h := e.Hint; !strings.Contains(h, "HOME=") || !strings.Contains(h, "unset "+EnvRefuseRealHome) {
				t.Errorf("hint %q names no own HOME or the variable", h)
			}
		})
	}
}
