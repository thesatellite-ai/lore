package gitfast

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// TestLocBatchAnswersAsGitDoes: with git reading (LORE_GIT_FAST=0) the
// common location questions of a folder are answered from one git
// rev-parse, and every answer is byte for byte what git prints for that
// question itself: in a work tree, a subfolder, a linked worktree, a bare
// repository and with core.hooksPath set (bug hunt H-401, devco:D-1139:
// a lore doctor asked git ten such questions in the client repo, one
// process each).
func TestLocBatchAnswersAsGitDoes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv(EnvOff, "0")
	root := t.TempDir()
	repo := filepath.Join(root, "shop")
	gitT(t, root, "init", "-q", "-b", "main", repo)
	must(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o600))
	gitT(t, repo, "add", "a.txt")
	gitT(t, repo, "-c", "user.name=Ada", "-c", "user.email=ada@example.test", "commit", "-q", "-m", "first")
	sub := filepath.Join(repo, "docs")
	must(t, os.MkdirAll(sub, 0o755))
	linked := filepath.Join(root, "shop-feature")
	gitT(t, repo, "worktree", "add", "-q", "-b", "feature", linked)
	bare := filepath.Join(root, "shop.git")
	gitT(t, root, "init", "-q", "--bare", bare)
	hooked := filepath.Join(root, "hooked")
	gitT(t, root, "init", "-q", "-b", "main", hooked)
	gitT(t, hooked, "config", "core.hooksPath", filepath.Join(root, "own-hooks"))

	questions := [][]string{
		{"rev-parse", "--absolute-git-dir"},
		{"rev-parse", "--path-format=absolute", "--git-common-dir"},
		{"rev-parse", "--path-format=absolute", "--git-path", "index"},
		{"rev-parse", "--path-format=absolute", "--git-path", "index", "--git-path", "info/exclude"},
		{"rev-parse", "--path-format=absolute", "--git-path", "index.lock"},
		{"rev-parse", "--path-format=absolute", "--git-path", "hooks"},
		{"rev-parse", "--path-format=absolute", "--git-path", "config"},
		{"rev-parse", "--path-format=absolute", "--git-path", "info/attributes"},
		{"rev-parse", "--is-bare-repository", "--show-object-format"},
		{"rev-parse", "--is-inside-work-tree"},
	}
	for _, dir := range []string{repo, sub, linked, bare, hooked} {
		var gits atomic.Int64
		s := New()
		s.git = func(ctx context.Context, d string, args []string) ([]byte, error) {
			gits.Add(1)
			cmd := exec.CommandContext(ctx, "git", args...)
			cmd.Dir = d
			return cmd.Output()
		}
		ctx := With(context.Background(), s)
		for range 2 {
			for _, q := range questions {
				rep, ok := Try(ctx, dir, q, nil, nil)
				if !ok {
					t.Fatalf("%s: git %v was not answered from the batch", dir, q)
				}
				want, code := realGit(t, dir, q, nil)
				if code != 0 || rep.Code != 0 || string(rep.Out) != string(want) {
					t.Errorf("%s: git %v\n batch: exit %d %q\n git:   exit %d %q", dir, q, rep.Code, rep.Out, code, want)
				}
			}
			// the -C form asks the same folder
			if _, ok := Try(ctx, root, append([]string{"-C", dir}, questions[0]...), nil, nil); !ok {
				t.Errorf("%s: the -C form was not answered from the batch", dir)
			}
		}
		if n := gits.Load(); n != 1 {
			t.Errorf("%s: %d git processes for %d questions asked twice, want 1", dir, n, len(questions))
		}
	}
}

// TestLocBatchLeavesOtherQuestionsToGit: a question outside the batch
// (a relative path, --show-toplevel, --is-shallow-repository, which a
// fetch can change, a revision, a -c option that changes
// the answer, extra environment) is left to git, the batch is asked again
// after a write, and a folder where it fails (no repository) is left to
// git without a second try until the next write.
func TestLocBatchLeavesOtherQuestionsToGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv(EnvOff, "0")
	root := t.TempDir()
	repo := filepath.Join(root, "shop")
	gitT(t, root, "init", "-q", "-b", "main", repo)
	var gits atomic.Int64
	s := New()
	s.git = func(ctx context.Context, d string, args []string) ([]byte, error) {
		gits.Add(1)
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = d
		return cmd.Output()
	}
	ctx := With(context.Background(), s)
	for _, q := range [][]string{
		{"rev-parse", "--git-common-dir"},
		{"rev-parse", "--git-path", "hooks"},
		{"rev-parse", "--path-format=absolute", "--git-path", "objects"},
		{"rev-parse", "--path-format=absolute", "--path-format=relative", "--git-path", "index"},
		{"rev-parse", "--show-toplevel"},
		{"rev-parse", "--is-shallow-repository"},
		{"rev-parse", "--verify", "HEAD"},
		{"-c", "core.hooksPath=/elsewhere", "rev-parse", "--path-format=absolute", "--git-path", "hooks"},
		{"-c", "core.bare=true", "rev-parse", "--is-bare-repository"},
	} {
		if rep, ok := s.locBatchAnswer(ctx, mustParse(t, repo, q), nil, nil); ok {
			t.Errorf("git %v answered from the batch: %q", q, rep.Out)
		}
	}
	if _, ok := s.locBatchAnswer(ctx, mustParse(t, repo, []string{"rev-parse", "--absolute-git-dir"}), []string{"GIT_DIR=/elsewhere"}, nil); ok {
		t.Error("a question with extra environment was answered from the batch")
	}
	if n := gits.Load(); n != 0 {
		t.Errorf("%d batches asked for questions outside it, want 0", n)
	}

	ask := []string{"rev-parse", "--path-format=absolute", "--git-path", "hooks"}
	if _, ok := Try(ctx, repo, ask, nil, nil); !ok {
		t.Fatal("hooks path not answered")
	}
	// a status that takes no lock and `git remote get-url` are reads: the
	// batch is kept (each counted as a write and dropped every kept answer
	// mid-command)
	gitT(t, repo, "remote", "add", "origin", "git@example.test:acme/shop.git")
	for _, st := range [][]string{{"--no-optional-locks", "status", "--porcelain"}, {"remote", "get-url", "origin"}, {"remote", "-v"}} {
		if _, ok := Try(ctx, repo, st, nil, nil); !ok {
			out, code := realGit(t, repo, st, nil)
			Note(ctx, repo, st, nil, nil, out, code, true)
		}
	}
	if _, ok := Try(ctx, repo, ask, nil, nil); !ok {
		t.Fatal("hooks path not answered after a status")
	}
	if n := gits.Load(); n != 1 {
		t.Errorf("%d batches after a --no-optional-locks status and remote get-url, want 1 (they write nothing)", n)
	}
	set := []string{"config", "core.hooksPath", filepath.Join(root, "own-hooks")}
	if _, ok := Try(ctx, repo, set, nil, nil); ok {
		t.Fatal("a config write was answered")
	}
	out, code := realGit(t, repo, set, nil)
	Note(ctx, repo, set, nil, nil, out, code, true)
	rep, ok := Try(ctx, repo, ask, nil, nil)
	want, _ := realGit(t, repo, ask, nil)
	if !ok || string(rep.Out) != string(want) {
		t.Errorf("after the write the hooks path read %q (answered %v), want %q", rep.Out, ok, want)
	}
	if n := gits.Load(); n != 2 {
		t.Errorf("%d batches, want 2 (one before the write, one after)", n)
	}

	none := filepath.Join(root, "plain")
	must(t, os.MkdirAll(none, 0o755))
	t.Setenv("GIT_CEILING_DIRECTORIES", root)
	for range 2 {
		if _, ok := Try(ctx, none, []string{"rev-parse", "--absolute-git-dir"}, nil, nil); ok {
			t.Error("a folder that is no repository was answered from the batch")
		}
	}
	if n := gits.Load(); n != 3 {
		t.Errorf("%d batches, want 3 (the folder with no repository asked once)", n)
	}
}

// mustParse is parseInvocation of args in dir, failing t when it is not a
// plain invocation.
func mustParse(t *testing.T, dir string, args []string) invocation {
	t.Helper()
	inv, ok := parseInvocation(dir, args)
	if !ok {
		t.Fatalf("parse %v", args)
	}
	if strings.TrimSpace(inv.sub) == "" {
		t.Fatalf("no subcommand in %v", args)
	}
	return inv
}
