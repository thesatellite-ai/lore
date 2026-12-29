package wire

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// worktreeOrgsConfig is a config whose member setup covers only the
// folders under scratch; its org's own: patterns do not list the repo.
func worktreeOrgsConfig(t *testing.T, home, scratch string) {
	t.Helper()
	cfg := "orgs:\n  - name: acme\n    own: [github.com/acme/*]\n    identity: {key: 'human:alice@acme.example', name: Alice}\nsetups:\n  - name: work\n    kind: member\n    org: acme\n    folders: ['" + filepath.ToSlash(scratch) + "/**']\n"
	if err := os.WriteFile(filepath.Join(home, ConfigFile), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

// markWorld is a clone holding lore data: main outside every setup, and
// names worktrees under the scratch folder the acme setup covers.
type markWorld struct {
	t                   *testing.T
	home, main, scratch string
}

func newMarkWorld(t *testing.T) *markWorld {
	t.Helper()
	root := realPath(t.TempDir())
	w := &markWorld{t: t, home: filepath.Join(root, "home"), main: filepath.Join(root, "app"), scratch: filepath.Join(root, "scratch")}
	for _, d := range []string{w.home, w.main, w.scratch} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitInitIn(t, w.main)
	gitT(t, w.main, "config", "user.name", "Alice")
	gitT(t, w.main, "config", "user.email", "alice@acme.example")
	gitT(t, w.main, "remote", "add", "origin", "git@github.com:widgets/app.git")
	if err := os.MkdirAll(filepath.Join(w.main, ".lore", "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.main, ".lore", "data", "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gitT(t, w.main, "add", "-A")
	gitT(t, w.main, "commit", "-q", "-m", "init")
	worktreeOrgsConfig(t, w.home, w.scratch)
	return w
}

// worktree adds a linked worktree at dir.
func (w *markWorld) worktree(dir string) string {
	w.t.Helper()
	gitT(w.t, w.main, "worktree", "add", "-q", "--detach", dir)
	return dir
}

// check runs the mark step of a leak check in dir and returns the mark and
// the named worktrees after it.
func (w *markWorld) check(dir string) (mark string, named []string) {
	w.t.Helper()
	ctx := background()
	markClientRepo(ctx, dir, StandaloneOrgResolution(w.home, dir))
	out, _ := gitRun{dir: w.main, args: []string{"config", "--local", "--get", ClientRepoGitKey}}.output(ctx)
	return strings.TrimSpace(string(out)), clientWorktrees(ctx, w.main)
}

func (w *markWorld) want(dir, mark string, named ...string) {
	w.t.Helper()
	got, names := w.check(dir)
	if got != mark || !slices.Equal(names, named) {
		w.t.Fatalf("after a check in %s: mark %q named %q, want %q %q", dir, got, names, mark, named)
	}
}

// TestClientMarkHoldsAcrossWorktrees (public issue #96): the mark a client
// worktree set stays while that worktree lives, whichever checkout commits.
func TestClientMarkHoldsAcrossWorktrees(t *testing.T) {
	t.Parallel()
	t.Run("the issue's order", func(t *testing.T) {
		t.Parallel()
		w := newMarkWorld(t)
		w.want(w.main, "")
		wt := w.worktree(filepath.Join(w.scratch, "wt"))
		for range 2 {
			w.want(wt, "true", wt)
			w.want(w.main, "true", wt)
		}
		gitT(t, w.main, "worktree", "remove", "--force", wt)
		w.want(w.main, "")
	})
	t.Run("a deleted worktree folder holds nothing", func(t *testing.T) {
		t.Parallel()
		w := newMarkWorld(t)
		wt := w.worktree(filepath.Join(w.scratch, "wt"))
		w.want(wt, "true", wt)
		if err := os.RemoveAll(wt); err != nil {
			t.Fatal(err)
		}
		w.want(w.main, "")
	})
	t.Run("two client worktrees, let go one by one", func(t *testing.T) {
		t.Parallel()
		w := newMarkWorld(t)
		// a dot and a plus: the name is dropped literally, not as a pattern
		one, two := w.worktree(filepath.Join(w.scratch, "a.b+c")), w.worktree(filepath.Join(w.scratch, "axb+c"))
		w.want(one, "true", one)
		w.want(two, "true", one, two)
		worktreeOrgsConfig(t, w.home, filepath.Join(w.scratch, "elsewhere"))
		w.want(one, "true", two)
		w.want(two, "")
	})
	t.Run("the main checkout was the client before any worktree", func(t *testing.T) {
		t.Parallel()
		w := newMarkWorld(t)
		worktreeOrgsConfig(t, w.home, w.main)
		w.want(w.main, "true") // one checkout: nothing named
		wt := w.worktree(filepath.Join(w.scratch, "wt"))
		w.want(wt, "true", w.main)
		w.want(w.main, "true", w.main)
		w.want(wt, "true", w.main)
	})
	t.Run("an unattributed mark goes once every checkout answered", func(t *testing.T) {
		t.Parallel()
		w := newMarkWorld(t)
		wt := w.worktree(filepath.Join(filepath.Dir(w.main), "app-wt"))
		gitT(t, w.main, "config", ClientRepoGitKey, clientRepoMarkOn)
		w.want(w.main, "true", wt)
		w.want(wt, "")
	})
}

// TestOneCheckout: only a clone whose .git folder lists no linked worktree
// is answered without git.
func TestOneCheckout(t *testing.T) {
	t.Parallel()
	w := newMarkWorld(t)
	if !oneCheckout(w.main) {
		t.Fatal("a plain clone is one checkout")
	}
	wt := w.worktree(filepath.Join(w.scratch, "wt"))
	if oneCheckout(w.main) || oneCheckout(wt) {
		t.Fatal("a clone with a linked worktree is not one checkout, from either side")
	}
	gitT(t, w.main, "worktree", "remove", "--force", wt)
	if !oneCheckout(w.main) {
		t.Fatal("the last linked worktree is gone: one checkout again")
	}
}

// TestDoctorWorktreeOrgs (public issue #96): doctor names the worktrees of
// one clone that resolve to different orgs, from any of them, and is silent
// when they agree or the clone has one checkout.
func TestDoctorWorktreeOrgs(t *testing.T) {
	t.Parallel()
	w := newMarkWorld(t)
	find := func(dir string) []DoctorFinding {
		t.Helper()
		got, err := openWith(t, dir, Options{Home: w.home}).DoctorWorktreeOrgs(background())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := find(w.main); len(got) != 0 {
		t.Fatalf("one checkout: %+v", got)
	}
	same := w.worktree(filepath.Join(filepath.Dir(w.main), "app-wt"))
	if got := find(same); len(got) != 0 {
		t.Fatalf("worktrees that agree: %+v", got)
	}
	wt := w.worktree(filepath.Join(w.scratch, "wt"))
	for _, dir := range []string{w.main, wt} {
		got := find(dir)
		if len(got) != 1 || got[0].Level != DoctorWarning || !strings.Contains(got[0].Message, w.main+" (no org)") || !strings.Contains(got[0].Message, wt+" (acme)") {
			t.Fatalf("doctor in %s: %+v", dir, got)
		}
	}
}
