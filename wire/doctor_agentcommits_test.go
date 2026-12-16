package wire

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
)

// agentCommitGit runs git in dir with an isolated config and the extra
// environment (an author for commit-tree), returning trimmed stdout.
func agentCommitGit(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(dir, ".nogit"), "GIT_CONFIG_NOSYSTEM=1"), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// agentCommitOn appends one empty-tree commit signed name <email> with msg
// to ref.
func agentCommitOn(t *testing.T, dir, ref, name, email, msg string) {
	t.Helper()
	tree := agentCommitGit(t, dir, nil, "mktree")
	args := []string{"commit-tree", tree, "-m", msg}
	if parent, err := exec.Command("git", "-C", dir, "rev-parse", "-q", "--verify", ref).Output(); err == nil {
		args = append(args, "-p", strings.TrimSpace(string(parent)))
	}
	env := []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}
	oid := agentCommitGit(t, dir, env, args...)
	agentCommitGit(t, dir, nil, "update-ref", ref, oid)
}

// TestDoctorAgentCommitsCountsAndRewrites is devco:D-983 (H-248): commits
// an older lore signed as an agent on refs/lore/* are counted per ref with
// an example, a person's commit is not, and the printed rewrite, run as
// printed, leaves no commit naming an agent.
func TestDoctorAgentCommitsCountsAndRewrites(t *testing.T) {
	dir := t.TempDir()
	agentCommitGit(t, dir, nil, "init", "-q")
	const signals, live = "refs/lore/signals/main", "refs/lore/live"
	agentCommitOn(t, dir, signals, "Alice Example", "alice@example.com", "claim one")
	agentCommitOn(t, dir, signals, "Alice Example via codex", "agent.auto/codex/abc123@lore.invalid", "claim two")
	agentCommitOn(t, dir, signals, "Alice Example", "alice@example.com", "claim three\n\nLore-Agent: codex (agent:auto/codex/abc123)")
	agentCommitOn(t, dir, live, "Alice Example", "alice@example.com", "live row")

	counts, total, err := gitbackend.AgentRefsAt(t.Context(), dir, agentCommitRefsRepo...)
	if err != nil || total != 2 || len(counts) != 1 || counts[0].Ref != signals || counts[0].Agent != 2 || !strings.Contains(counts[0].Example, "codex") {
		t.Fatalf("counts = %+v, want %s with 2 agent commits and an example naming the agent (and nothing on %s)", counts, signals, live)
	}
	if fix := agentCommitsFix(dir, []string{signals}, "Alice Via Codex", "agent.auto/codex/x@lore.invalid"); fix != "" {
		t.Fatalf("a rewrite to an agent identity was printed: %s", fix)
	}
	fix := agentCommitsFix(dir, []string{signals}, "Alice Example", "alice@example.com")
	if !strings.Contains(fix, "filter-repo --force --refs "+signals) || !strings.Contains(fix, "push --force origin "+signals) {
		t.Fatalf("fix = %s, want filter-repo over the ref and a forced push", fix)
	}
	if _, err := exec.LookPath("git-filter-repo"); err != nil {
		t.Log("git filter-repo is not installed: the printed rewrite is not run")
		return
	}
	rewrite, _, _ := strings.Cut(fix, " && ") // the push needs a remote
	cmd := exec.Command("sh", "-c", rewrite)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(dir, ".nogit"), "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the printed rewrite failed: %v\n%s\n%s", err, rewrite, out)
	}
	if left, _, _ := gitbackend.AgentRefsAt(t.Context(), dir, agentCommitRefsRepo...); len(left) != 0 {
		t.Fatalf("after the printed rewrite: %+v", left)
	}
	got := agentCommitGit(t, dir, nil, "log", "--format=%an <%ae> | %cn <%ce> | %s", signals)
	want := "Alice Example <alice@example.com> | Alice Example <alice@example.com> | claim three\n" +
		"Alice Example <alice@example.com> | Alice Example <alice@example.com> | claim two\n" +
		"Alice Example <alice@example.com> | Alice Example <alice@example.com> | claim one"
	if got != want {
		t.Fatalf("rewritten history:\n%s\nwant:\n%s", got, want)
	}
}

// TestDoctorAgentCommitsCountsSharedHistoryOnce (devco:D-1103, bug hunt
// H-365): lore refs share one history, so the per-ref counts add the same
// commit once per ref. A repo whose 2 agent-signed commits sit under 31
// refs/lore refs was reported as 62 commits (a store of 219 refs: 1922 for
// 10); doctor now says 2, and a store's warning names its first refs and
// how many more, not every one.
func TestDoctorAgentCommitsCountsSharedHistoryOnce(t *testing.T) {
	dir := t.TempDir()
	agentCommitGit(t, dir, nil, "init", "-q")
	agentCommitGit(t, dir, nil, "config", "user.name", "Alice Example")
	agentCommitGit(t, dir, nil, "config", "user.email", "alice@example.com")
	const signals = "refs/lore/signals/main"
	agentCommitOn(t, dir, signals, "Alice Example via codex", "agent.auto/codex/abc123@lore.invalid", "claim one")
	agentCommitOn(t, dir, signals, "Alice Example", "alice@example.com", "claim two\n\nLore-Agent: codex (agent:auto/codex/abc123)")
	tip := agentCommitGit(t, dir, nil, "rev-parse", signals)
	for i := range 30 {
		agentCommitGit(t, dir, nil, "update-ref", "refs/lore/live/r"+strconv.Itoa(i), tip)
	}
	a, err := New(Options{RepoDir: dir, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	got, err := a.DoctorAgentCommits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.Contains(got[0].Message, " holds 2 lore commit(s) signed as an agent") {
		t.Fatalf("findings = %+v, want one naming the 2 commits once", got)
	}
	var parts []string
	for i := range 8 {
		parts = append(parts, "refs/lore/live/r"+strconv.Itoa(i)+" (2)")
	}
	f := a.agentCommitsStoreFinding(t.Context(), "me", "me", "file:///nowhere/personal.git", t.TempDir(), 2, parts)
	if !strings.Contains(f.Message, "refs/lore/live/r4 (2), 3 more ref(s);") || strings.Contains(f.Message, "r5 (2)") {
		t.Fatalf("store finding = %q, want the first %d refs and \"3 more ref(s)\"", f.Message, agentCommitsRefsShown)
	}
}
