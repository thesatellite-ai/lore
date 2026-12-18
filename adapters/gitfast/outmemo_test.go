package gitfast

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGitModeKeepsLocationAndConfigAnswers: with LORE_GIT_FAST=0 git's own
// answers to location and config reads are kept for the command and
// shared by every caller (the -C form too), ref reads still run git each
// time, and any write drops what was kept: the next read sees the new
// value (bug hunt H-395, devco:D-1133: a lore doctor of a 19-folder store
// asked git the same location and config questions ~50 times).
func TestGitModeKeepsLocationAndConfigAnswers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv(EnvOff, "0")
	root := t.TempDir()
	repo := filepath.Join(root, "shop")
	gitT(t, root, "init", "-q", "-b", "main", repo)
	gitT(t, repo, "config", "remote.origin.url", "git@example.test:acme/shop.git")
	sub := filepath.Join(repo, "docs")
	must(t, os.MkdirAll(sub, 0o755))

	s := New()
	if !s.disabled {
		t.Fatal("LORE_GIT_FAST=0 did not turn the in-process reader off")
	}
	ctx := With(context.Background(), s)
	runs := map[string]int{}
	ask := func(dir string, args ...string) (string, int) {
		t.Helper()
		key := strings.Join(args, " ")
		if i := strings.Index(key, "rev-parse"); i >= 0 {
			key = key[i:]
		}
		if rep, ok := Try(ctx, dir, args, nil, nil); ok {
			return string(rep.Out), rep.Code
		}
		runs[key]++
		out, code := realGit(t, dir, args, nil)
		Note(ctx, dir, args, nil, nil, out, code, true)
		return string(out), code
	}
	for range 3 {
		if out, _ := ask(sub, "rev-parse", "--show-toplevel"); strings.TrimSpace(out) != repo {
			t.Fatalf("toplevel %q, want %q", out, repo)
		}
		ask(root, "-C", sub, "rev-parse", "--show-toplevel") // the same question in the same folder
		if out, _ := ask(repo, "config", "--get", "remote.origin.url"); strings.TrimSpace(out) != "git@example.test:acme/shop.git" {
			t.Fatalf("remote url %q", out)
		}
		if _, code := ask(repo, "config", "--get", "lore.unset"); code != 1 {
			t.Fatalf("unset key: exit %d, want 1", code)
		}
		ask(repo, "symbolic-ref", "--quiet", "--short", "HEAD")
	}
	want := map[string]int{"rev-parse --show-toplevel": 1, "config --get remote.origin.url": 1, "config --get lore.unset": 1, "symbolic-ref --quiet --short HEAD": 3}
	for k, n := range want {
		if runs[k] != n {
			t.Errorf("%q ran git %d times, want %d (all runs: %v)", k, runs[k], n, runs)
		}
	}

	// a write through any runner drops every kept answer
	set := []string{"config", "remote.origin.url", "git@example.test:acme/shop-2.git"}
	if _, ok := Try(ctx, repo, set, nil, nil); ok {
		t.Fatal("a config write was answered")
	}
	out, code := realGit(t, repo, set, nil)
	Note(ctx, repo, set, nil, nil, out, code, true)
	if out, _ := ask(repo, "config", "--get", "remote.origin.url"); strings.TrimSpace(out) != "git@example.test:acme/shop-2.git" {
		t.Fatalf("after the write the remote url read %q, want the new one", out)
	}
	if runs["config --get remote.origin.url"] != 2 {
		t.Errorf("after a write the url ran git %d times in all, want 2", runs["config --get remote.origin.url"])
	}

	// a read that ran while a write ran is not kept
	get := []string{"config", "--get", "lore.flag"}
	if _, ok := Try(ctx, repo, get, nil, nil); ok {
		t.Fatal("lore.flag answered before any run")
	}
	flag := []string{"config", "lore.flag", "on"}
	Try(ctx, repo, flag, nil, nil) // the write starts
	Note(ctx, repo, get, nil, nil, nil, 1, true)
	gitT(t, repo, flag...)
	Note(ctx, repo, flag, nil, nil, nil, 0, true) // and ends
	if rep, ok := Try(ctx, repo, get, nil, nil); ok {
		t.Fatalf("a read that overlapped a write was kept: %q exit %d", rep.Out, rep.Code)
	}
}

// TestGitModeWriteThroughBracketDropsKeptAnswers: a write run through
// Bracket (git's own output wanted) drops the kept answers with
// LORE_GIT_FAST=0 too.
func TestGitModeWriteThroughBracketDropsKeptAnswers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv(EnvOff, "0")
	root := t.TempDir()
	repo := filepath.Join(root, "shop")
	gitT(t, root, "init", "-q", repo)
	s := New()
	ctx := With(context.Background(), s)
	get := []string{"config", "--get", "lore.mode"}
	run := func(args []string) func() ([]byte, error) {
		return func() ([]byte, error) {
			out, code := realGit(t, repo, args, nil)
			if code != 0 {
				return out, fmt.Errorf("git %v: exit %d", args, code)
			}
			return out, nil
		}
	}
	read := func() (string, bool) {
		if rep, ok := Try(ctx, repo, get, nil, nil); ok {
			return string(rep.Out), true
		}
		out, code := realGit(t, repo, get, nil)
		Note(ctx, repo, get, nil, nil, out, code, true)
		return string(out), false
	}
	read()
	if _, kept := read(); !kept {
		t.Fatal("the unset key's answer was not kept")
	}
	set := []string{"config", "lore.mode", "team"}
	if _, err := Bracket(ctx, repo, set, nil, nil, run(set)); err != nil {
		t.Fatal(err)
	}
	if out, kept := read(); kept || strings.TrimSpace(out) != "team" {
		t.Fatalf("after a bracketed write: %q (kept answer: %v), want git's new answer", out, kept)
	}
}
