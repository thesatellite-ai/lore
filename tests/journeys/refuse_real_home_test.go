//go:build journeys && !windows

package journeys

// refuse_real_home_test.go — devco:D-1140 (bug hunt H-402): a test, bench
// or world script sets LORE_REFUSE_REAL_HOME=1, so a lore run it forgot to
// give a home of its own stops before touching the account's real home.
//
//	a script whose env file was missing runs lore with HOME = the account
//	  home ─▶ exit 20 naming LORE_REFUSE_REAL_HOME, the account home gains
//	  no .lore and the repo no row files
//	─▶ the same run with LORE_HOME pointed into the account home ─▶ refused
//	─▶ the script gives the run its own HOME ─▶ init works there
//	─▶ a person (variable unset) in the account home ─▶ works as before
//
// The account home is a sandbox folder named through the test build's
// LORE_TEST_ACCOUNT_HOME; the real home is never used.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneyRefuseRealHome(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	acct := filepath.Join(root, "home", "nia") // the account's home in the user database
	own := filepath.Join(root, "bench", "home")
	repo := filepath.Join(root, "work", "site")
	for _, d := range []string{acct, own, repo} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	runIn := func(home string, extra ...string) (string, int) {
		t.Helper()
		c := exec.Command(loreBin, "init", "--non-interactive", "--name=site")
		c.Dir = repo
		c.Env = append([]string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LORE_HUMAN=1", "NO_COLOR=1",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Nia Field", "GIT_AUTHOR_EMAIL=nia@field.example",
			"GIT_COMMITTER_NAME=Nia Field", "GIT_COMMITTER_EMAIL=nia@field.example",
			"LORE_TEST_ACCOUNT_HOME=" + acct,
		}, extra...)
		out, err := c.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	untouched := func(step string) {
		t.Helper()
		for _, p := range []string{filepath.Join(acct, ".lore"), filepath.Join(repo, ".lore")} {
			if _, err := os.Stat(p); err == nil {
				t.Fatalf("%s: %s was made", step, p)
			}
		}
	}

	// 1. the forgotten HOME: refused before anything is written
	out, code := runIn(acct, "LORE_REFUSE_REAL_HOME=1")
	if code != 20 || !strings.Contains(out, "LORE_REFUSE_REAL_HOME=1 is set and HOME is this account's own home") || !strings.Contains(out, `HOME="$(mktemp -d)"`) {
		t.Fatalf("real HOME under the flag: exit %d\n%s", code, out)
	}
	untouched("real HOME")

	// 2. an own HOME but a LORE_HOME left pointing into the account home
	out, code = runIn(own, "LORE_REFUSE_REAL_HOME=1", "LORE_HOME="+filepath.Join(acct, ".lore"))
	if code != 20 || !strings.Contains(out, "the lore home") {
		t.Fatalf("LORE_HOME in the account home: exit %d\n%s", code, out)
	}
	untouched("LORE_HOME in the account home")

	// 3. the script gives the run its own HOME: lore works there
	if out, code = runIn(own, "LORE_REFUSE_REAL_HOME=1"); code != 0 {
		t.Fatalf("own HOME: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(acct, ".lore")); err == nil {
		t.Fatal("own HOME: the account home gained a .lore")
	}
	if err := os.RemoveAll(filepath.Join(repo, ".lore")); err != nil {
		t.Fatal(err)
	}

	// 4. a person: the variable unset changes nothing
	if out, code = runIn(acct); code != 0 {
		t.Fatalf("a person's own run: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(acct, ".lore")); err != nil {
		t.Fatalf("a person's own run made no lore home: %v", err)
	}
}
