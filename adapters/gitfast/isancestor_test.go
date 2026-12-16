package gitfast

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// TestIsAncestorLongHistory is devco:D-1106 (hunt H-370): every commit
// hook's org lookup asks `merge-base --is-ancestor <local> <remote copy>`
// of a store clone. While a write waits to be pushed the local branch is
// ahead, and the answer ("no") walked the remote copy's whole history: on
// a long history past maxWalk it gave up and started git. Ahead, behind
// or diverged by a few commits on a history longer than maxWalk, every
// answer now comes without git and matches git's.
func TestIsAncestorLongHistory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	gitT(t, dir, "init", "-q", "-b", "main")
	// a long line on main, then two commits ahead on "ahead" and a side
	// branch "side" off the same base: one fast-import
	n := maxWalk + 5000
	cmd := exec.Command("git", "-C", dir, "fast-import", "--quiet", "--done")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(in, 1<<20)
	commit := func(ref string, mark, from int, msg string) {
		fmt.Fprintf(w, "commit %s\nmark :%d\ncommitter Ann <ann@example.test> %d +0000\ndata %d\n%s\n", ref, mark, 1700000000+mark, len(msg), msg)
		if from > 0 {
			fmt.Fprintf(w, "from :%d\n", from)
		}
		fmt.Fprintf(w, "M 100644 inline f.txt\ndata %d\n%s\n", len(msg), msg)
	}
	for i := 1; i <= n; i++ {
		from := i - 1
		commit("refs/heads/main", i, from, fmt.Sprintf("c%d", i))
	}
	commit("refs/heads/ahead", n+1, n, "a1")
	commit("refs/heads/ahead", n+2, n+1, "a2")
	commit("refs/heads/side", n+3, n-1, "s1")
	fmt.Fprint(w, "done\n")
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("fast-import: %v", err)
	}
	rev := func(r string) string { return gitT(t, dir, "rev-parse", r) }
	main, ahead, side := rev("main"), rev("ahead"), rev("side")
	behind := rev("main~3")
	for _, c := range []struct {
		name string
		a, b string
	}{
		{"local ahead of its remote copy", ahead, main},
		{"local behind its remote copy", behind, main},
		{"remote copy behind local", main, ahead},
		{"one apart", rev("main~1"), main},
	} {
		s := New()
		rep, ok := s.Answer(context.Background(), dir, []string{"merge-base", "--is-ancestor", c.a, c.b}, nil, nil)
		s.Close()
		if !ok {
			t.Errorf("%s: answered by git, want in-process on a %d-commit history", c.name, n)
			continue
		}
		_, code := realGit(t, dir, []string{"merge-base", "--is-ancestor", c.a, c.b}, nil)
		if rep.Code != code {
			t.Errorf("%s: exit %d, git says %d", c.name, rep.Code, code)
		}
	}
	// diverged: the walk may give up (git answers then), never answer wrong
	for _, args := range [][]string{{side, main}, {main, side}} {
		s := New()
		rep, ok := s.Answer(context.Background(), dir, append([]string{"merge-base", "--is-ancestor"}, args...), nil, nil)
		s.Close()
		_, code := realGit(t, dir, append([]string{"merge-base", "--is-ancestor"}, args...), nil)
		if ok && rep.Code != code {
			t.Errorf("diverged %s: exit %d, git says %d", strings.Join(args, " "), rep.Code, code)
		}
	}
}
