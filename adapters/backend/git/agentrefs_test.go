package git

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// agentRefsGit runs git in dir with an isolated config (stdin optional) and
// returns trimmed stdout.
func agentRefsGit(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(mustGit(t), append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(dir, ".nogit"), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_COMMITTER_NAME=Alice Example", "GIT_COMMITTER_EMAIL=alice@example.com")
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// TestAgentRefsAtReadsManyRefsInOnePass (devco:D-1103, bug hunt H-365): a
// store clone lore doctor --all reads without opening it holds a long
// shared history under hundreds of lore refs (one real store: 219 refs
// over ~10k commits), read before one git log per ref. AgentRefsAt reads
// the whole directory in one pass and still counts each ref on its own:
// how many commits it reaches, how many name an agent (author, committer
// or a Lore-Agent line), the newest such commit as the example; lore's
// local backups are left out and an annotated tag counts as its commit.
func TestAgentRefsAtReadsManyRefsInOnePass(t *testing.T) {
	dir := t.TempDir()
	agentRefsGit(t, dir, "", "init", "-q", "--bare")
	const (
		person  = "Alice Example <alice@example.com>"
		agent   = "Alice Example via codex <agent.auto/codex/0a1b2c@lore.invalid>"
		commits = 600
		refs    = 240
	)
	// one history: commit 100 signed as the agent, commit 400 with a
	// Lore-Agent line; ref i points at commit 2*i+1 (so refs past 50 reach
	// the first, refs past 200 the second too)
	var fi strings.Builder
	for i := 1; i <= commits; i++ {
		who, msg := person, "lore: memory add "+strconv.Itoa(i)
		if i == 100 {
			who = agent
		}
		if i == 400 {
			msg += "\n\nLore-Agent: codex (agent:auto/codex/0a1b2c)"
		}
		fi.WriteString("commit refs/heads/main\nmark :" + strconv.Itoa(i) + "\n")
		fi.WriteString("author " + who + " 1767600000 +0000\ncommitter " + who + " 1767600000 +0000\n")
		fi.WriteString("data " + strconv.Itoa(len(msg)) + "\n" + msg + "\n")
		if i > 1 {
			fi.WriteString("from :" + strconv.Itoa(i-1) + "\n")
		}
		fi.WriteString("\n")
	}
	for i := range refs {
		fi.WriteString("reset refs/lore/live/acme/r" + strconv.Itoa(i) + "\nfrom :" + strconv.Itoa(2*i+1) + "\n\n")
	}
	fi.WriteString("reset " + BackupRefNS + "x\nfrom :" + strconv.Itoa(commits) + "\n\n")
	agentRefsGit(t, dir, fi.String(), "fast-import", "--quiet")
	agentRefsGit(t, dir, "", "tag", "-a", "-m", "annotated", "v1", "refs/lore/live/acme/r239")
	agentRefsGit(t, dir, "", "update-ref", "refs/lore/tagged", agentRefsGit(t, dir, "", "rev-parse", "v1"))

	got, distinct, err := AgentRefsAt(t.Context(), dir, "refs/heads", "refs/lore")
	if err != nil {
		t.Fatal(err)
	}
	if distinct != 2 {
		t.Errorf("distinct agent commits = %d, want 2 (one commit reached by many refs counts once)", distinct)
	}
	byRef := map[string]RefCount{}
	for _, c := range got {
		byRef[c.Ref] = c
	}
	if _, ok := byRef[BackupRefNS+"x"]; ok {
		t.Fatalf("lore's local backup is counted: %+v", byRef[BackupRefNS+"x"])
	}
	want := map[string]RefCount{
		"refs/heads/main":          {Commits: commits, Agent: 2, Example: "Lore-Agent: codex (agent:auto/codex/0a1b2c)"},
		"refs/lore/live/acme/r49":  {}, // commit 99: before the agent's
		"refs/lore/live/acme/r50":  {Commits: 101, Agent: 1, Example: agent},
		"refs/lore/live/acme/r199": {Commits: 399, Agent: 1, Example: agent},
		"refs/lore/live/acme/r200": {Commits: 401, Agent: 2, Example: "Lore-Agent: codex (agent:auto/codex/0a1b2c)"},
		"refs/lore/tagged":         {Commits: 479, Agent: 2, Example: "Lore-Agent: codex (agent:auto/codex/0a1b2c)"},
	}
	for ref, w := range want {
		c, ok := byRef[ref]
		if w.Agent == 0 {
			if ok {
				t.Errorf("%s reaches no agent commit but is listed: %+v", ref, c)
			}
			continue
		}
		if !ok || c.Commits != w.Commits || c.Agent != w.Agent || c.Example != w.Example {
			t.Errorf("%s = %+v, want %d commits, %d naming an agent, example %q", ref, c, w.Commits, w.Agent, w.Example)
		}
	}
	if n := len(got); n != 1+(refs-50)+1 {
		t.Errorf("listed %d refs, want the branch, the %d live refs past r49 and the tagged ref", n, refs-50)
	}
}

// TestChangedSinceIgnoresLogOrder (devco:D-1103): the one-pass scan reads a
// plain git log (newest first, or any order a merge gives), so whether a
// commit is re-made is worked out from the parent links alone: an agent's
// commit and everything after it, across a merge, and nothing before it or
// on a side that never reaches it; a parent outside the history counts as
// unchanged.
func TestChangedSinceIgnoresLogOrder(t *testing.T) {
	// root ─ a ─ b(agent) ─ m(merge of b and s) ─ c
	//          └─ s ────────┘          x (parent "gone", not read)
	parents := map[string][]string{
		"c": {"m"}, "m": {"b", "s"}, "b": {"a"}, "s": {"a"}, "a": {"root"}, "root": nil, "x": {"gone"},
	}
	got := changedSince(parents, map[string]bool{"b": true})
	want := map[string]bool{"c": true, "m": true, "b": true, "s": false, "a": false, "root": false, "x": false}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("changed[%s] = %v, want %v (all: %v)", id, got[id], w, got)
		}
	}
}
