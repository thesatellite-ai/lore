package wire

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/logic/branchlayer"
)

// TestBranchViewKeepsASwitchThatReadsNoLayer (devco:D-1115, hunt H-379):
// the kept leak index and secret rules hashed .git/HEAD, so every git
// checkout built them again in full. A switch between branches that both
// read the shared notes alone keeps them; one that reads a branch layer,
// or one whose layer refs moved since the view was read while a layer
// may be read, builds them again.
func TestBranchViewKeepsASwitchThatReadsNoLayer(t *testing.T) {
	isolate := branchlayer.Settings{Layers: true, DefaultMode: branchlayer.Isolated, MainLike: []string{"release/*"}}
	clones := func(refs string) []cloneSnap { return []cloneSnap{{Dir: "/clone", Refs: refs}} }
	view := func(from string, layered ...string) branchView {
		return branchView{Wrapped: true, Settings: isolate, Default: "main", Branch: from, LayerBranches: layered, LayerRefs: map[string]string{"/clone": "r1"}}
	}
	// feat/stacked holds feat/x's commits: it stacks on feat/x's layer
	parents := func(b string) string {
		if b == "feat/stacked" {
			return "feat/x"
		}
		return ""
	}
	for _, tc := range []struct {
		name     string
		view     branchView
		to       string
		refsNow  string
		wantKept bool
	}{
		{"no layer wrapper: every branch reads the same", branchView{Branch: "main"}, "feat/a", "r1", true},
		{"same branch, layer refs moved", view("feat/x", "feat/x"), "feat/x", "r2", true},
		{"default to a main-like branch", view("main", "feat/x"), "release/2", "r2", true},
		{"layers off by policy", branchView{Wrapped: true, Default: "main", Branch: "main", LayerBranches: []string{"feat/x"}, LayerRefs: map[string]string{"/clone": "r1"}}, "feat/a", "r2", true},
		{"to an isolated branch with no layer and no parent", view("main", "feat/x"), "feat/a", "r1", true},
		{"between two isolated branches with no layer", view("feat/a", "feat/x"), "feat/b", "r1", true},
		{"to a detached HEAD", view("main", "feat/x"), "", "r1", true},
		{"to the branch of an open layer", view("main", "feat/x"), "feat/x", "r1", false},
		{"from a branch with its own layer", view("feat/x", "feat/x"), "feat/b", "r1", false},
		{"to a branch that stacks on a layer", view("main", "feat/x"), "feat/stacked", "r1", false},
		{"layer refs moved since: a layer may exist now", view("main"), "feat/a", "r2", false},
		{"policy unreadable: every switch", branchView{Wrapped: true, PolicyErr: true, Default: "main", Branch: "main", LayerRefs: map[string]string{"/clone": "r1"}}, "feat/a", "r1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, kept := tc.view.after(tc.to, clones(tc.refsNow), parents)
			if kept != tc.wantKept {
				t.Fatalf("after(%q) kept = %v, want %v", tc.to, kept, tc.wantKept)
			}
			if kept && got.Branch != tc.to {
				t.Errorf("the view kept for %q names branch %q", tc.to, got.Branch)
			}
		})
	}
}

// TestBranchViewParentsAsTheLayerPicksThem: a branch with no layer of its
// own stacks on the layer of a branch whose code tip it holds and the
// default branch lacks (layerBackend.parentBranch); the gate's answer
// follows the code repo.
func TestBranchViewParentsAsTheLayerPicksThem(t *testing.T) {
	top := t.TempDir()
	env := []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	commit := func(msg string) { gitIn(t, top, env, "commit", "-q", "--allow-empty", "-m", msg) }
	gitIn(t, top, env, "init", "-q", "-b", "main")
	commit("base")
	gitIn(t, top, env, "checkout", "-q", "-b", "feat/x")
	commit("x work")
	gitIn(t, top, env, "checkout", "-q", "-b", "feat/stacked")
	commit("stacked work")
	gitIn(t, top, env, "checkout", "-q", "-b", "feat/plain", "main")
	commit("plain work")
	gitIn(t, top, env, "branch", "feat/fresh", "main")
	gitIn(t, top, env, "branch", "feat/layered-at-main", "main")
	gitIn(t, top, env, "pack-refs", "--all") // packed and loose refs both read
	gitIn(t, top, env, "branch", "-f", "feat/loose", "feat/stacked")
	v := branchView{Wrapped: true, Settings: branchlayer.DefaultSettings(), Default: "main", LayerBranches: []string{"feat/x", "feat/layered-at-main"}}
	refs := codeRefsAt(top)
	for branch, want := range map[string]string{
		"feat/stacked": "feat/x",
		"feat/loose":   "feat/x",
		"feat/plain":   "",
		"feat/fresh":   "",
		"feat/gone":    "? feat/gone",
	} {
		if got := v.parents(background(), top, branch, refs); got != want {
			t.Errorf("parents(%s) = %q, want %q", branch, got, want)
		}
	}
	if got := v.parents(background(), top, "feat/stacked", nil); got != "? feat/stacked" {
		t.Errorf("with refs unreadable, parents = %q, want unsure", got)
	}
}

// TestConfigStampIgnoresTheBranchAndRunOnlyEnv (devco:D-1115): the stamp
// every kept hook answer is checked against changed with the checked-out
// branch and with any LORE_* variable, so a git checkout or a variable
// lore never reads (or one that only changes how a command runs) built
// the leak index in full on the next commit. What decides which stores
// attach still changes it.
func TestConfigStampIgnoresTheBranchAndRunOnlyEnv(t *testing.T) {
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "refs", "remotes", "origin"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(gitDir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("HEAD", "ref: refs/heads/main\n")
	write("config", "[core]\n")
	a := &App{opts: Options{Home: t.TempDir(), RepoDir: repo, Version: "test"}}
	for _, name := range []string{"LORE_GIT_FAST", "LORE_SESSION", "LORE_SOMETHING_ELSE", "LORE_ORG"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	plain := a.configStamp()
	write("HEAD", "ref: refs/heads/feat/checkout\n")
	if a.configStamp() != plain {
		t.Errorf("a git checkout changed the config stamp: every kept hook answer was built again")
	}
	write("HEAD", "0123456789abcdef0123456789abcdef01234567\n")
	if a.configStamp() != plain {
		t.Errorf("a detached HEAD changed the config stamp")
	}
	for _, kv := range [][2]string{{"LORE_GIT_FAST", "0"}, {"LORE_SESSION", "s1"}, {"LORE_SOMETHING_ELSE", "1"}} {
		t.Setenv(kv[0], kv[1])
		if a.configStamp() != plain {
			t.Errorf("%s=%s changed the config stamp, want it kept (it changes nothing a read returns)", kv[0], kv[1])
		}
	}
	t.Setenv("LORE_ORG", "globex")
	if a.configStamp() == plain {
		t.Errorf("LORE_ORG left the config stamp as it was, want a change (it picks the stores)")
	}
	_ = os.Unsetenv("LORE_ORG")
	write(filepath.Join("refs", "remotes", "origin", "HEAD"), "ref: refs/remotes/origin/trunk\n")
	if a.configStamp() == plain {
		t.Errorf("a new default branch (origin/HEAD) left the config stamp as it was, want a change (it decides which branches take a layer)")
	}
}

// TestReadCodeBranchNameFromHEAD: the branch a kept answer is checked on
// is read from .git/HEAD as readCodeRepo names it.
func TestReadCodeBranchNameFromHEAD(t *testing.T) {
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for head, want := range map[string]string{
		"ref: refs/heads/main\n":                     "main",
		"ref: refs/heads/feat/checkout\n":            "feat/checkout",
		"0123456789abcdef0123456789abcdef01234567\n": "",
	} {
		if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte(head), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := readCodeBranchName(background(), repo); got != want {
			t.Errorf("HEAD %q: branch %q, want %q", head, got, want)
		}
	}
}
