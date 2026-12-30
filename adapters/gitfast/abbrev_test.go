package gitfast

import (
	"context"
	"os/exec"
	"testing"
)

// TestAbbreviatedIDsAreAskedOfGit (devco:D-1185): a name that is no ref
// but may be an abbreviated id is left to git, never answered "no such
// revision"; a name that can be no id is still answered in process.
func TestAbbreviatedIDsAreAskedOfGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	work, _, _ := fixture(t)
	short := gitT(t, work, "rev-parse", "--short=7", "HEAD")
	for _, rev := range []string{short, short + "^1", short + "^{commit}", short + ":top.txt", "v9-3-g" + short} {
		args := []string{"rev-parse", "--verify", "--quiet", rev}
		if out, code := realGit(t, work, args, nil); code != 0 || len(out) == 0 {
			t.Fatalf("git does not resolve %s: exit %d", rev, code)
		}
		if rep, ok := New().Answer(context.Background(), work, args, nil, nil); ok {
			t.Errorf("%s answered in process: exit %d %q", rev, rep.Code, rep.Out)
		}
	}
	for _, rev := range []string{"nope", "abc", "feature-gone"} {
		rep, ok := New().Answer(context.Background(), work, []string{"rev-parse", "--verify", "--quiet", rev}, nil, nil)
		if !ok || rep.Code != 1 {
			t.Errorf("%s: answered %v exit %d; want no such revision without a git process", rev, ok, rep.Code)
		}
	}
}
