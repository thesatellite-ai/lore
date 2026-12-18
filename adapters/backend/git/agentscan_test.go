package git

import (
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// agentScanGit runs git in the bare repo dir as who ("name <email>"; ""
// for the person), returning trimmed stdout.
func agentScanGit(t *testing.T, dir, who string, args ...string) string {
	t.Helper()
	name, email := "Alice Example", "alice@example.com"
	if who != "" {
		n, e, _ := strings.Cut(who, " <")
		name, email = n, strings.TrimSuffix(e, ">")
	}
	cmd := exec.Command(mustGit(t), append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(dir, ".nogit"), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// sameAgentCounts fails unless kept (AgentRefsKept) counts what full
// (AgentRefsAt) counts: the same refs, per-ref agent commits and distinct
// total; each example names an agent.
func sameAgentCounts(t *testing.T, step string, kept, full []RefCount, keptTotal, fullTotal int) {
	t.Helper()
	if keptTotal != fullTotal || len(kept) != len(full) {
		t.Fatalf("%s: kept %+v (%d distinct), full scan %+v (%d distinct)", step, kept, keptTotal, full, fullTotal)
	}
	for i := range kept {
		if kept[i].Ref != full[i].Ref || kept[i].Agent != full[i].Agent || kept[i].Example == "" {
			t.Fatalf("%s: ref %d: kept %+v, full scan %+v", step, i, kept[i], full[i])
		}
	}
}

// TestAgentRefsKeptReadsOnlyNewCommits is devco:D-1118 (bug hunt H-274):
// lore doctor's agent_commits check read the whole history of every ref
// on every run (~30 s and hundreds of MB at 1M commits). Kept per tip, a
// second run reads no commit, and one after new commits reads only them;
// a new ref at an old commit reads none. The counts stay those of the full
// scan.
func TestAgentRefsKeptReadsOnlyNewCommits(t *testing.T) {
	dir := t.TempDir()
	agentScanGit(t, dir, "", "init", "-q", "--bare")
	tree := agentScanGit(t, dir, "", "mktree")
	const history = 300
	var ids []string
	parent := ""
	for i := range history {
		args := []string{"commit-tree", tree, "-m", "lore: memory add " + strconv.Itoa(i)}
		if parent != "" {
			args = append(args, "-p", parent)
		}
		parent = agentScanGit(t, dir, "", args...)
		ids = append(ids, parent)
	}
	agentScanGit(t, dir, "", "update-ref", "refs/heads/main", parent)
	for i := range 20 {
		agentScanGit(t, dir, "", "update-ref", "refs/lore/live/acme/r"+strconv.Itoa(i), ids[i*15])
	}
	keep := filepath.Join(t.TempDir(), "scan.gob")
	run := func(step string, wantRead int64) {
		t.Helper()
		before := agentScanCommits.Load()
		kept, kt, err := AgentRefsKept(t.Context(), dir, keep, "refs/heads", "refs/lore")
		if err != nil {
			t.Fatal(err)
		}
		if read := agentScanCommits.Load() - before; read != wantRead {
			t.Fatalf("%s: read %d commit(s), want %d", step, read, wantRead)
		}
		full, ft, err := AgentRefsAt(t.Context(), dir, "refs/heads", "refs/lore")
		if err != nil {
			t.Fatal(err)
		}
		sameAgentCounts(t, step, kept, full, kt, ft)
	}
	run("first run", history)
	run("second run, nothing new", 0)
	for i := range 5 {
		parent = agentScanGit(t, dir, "", "commit-tree", tree, "-p", parent, "-m", "lore: task add "+strconv.Itoa(i))
	}
	agentScanGit(t, dir, "", "update-ref", "refs/heads/main", parent)
	run("five new commits", 5)
	agentScanGit(t, dir, "", "update-ref", "refs/lore/layer/acme/new", ids[42])
	run("a new ref at an old commit", 0)
	agent := agentScanGit(t, dir, "Alice Example via codex <agent.auto/codex/0a1b2c@lore.invalid>", "commit-tree", tree, "-p", parent, "-m", "lore: memory add")
	agentScanGit(t, dir, "", "update-ref", "refs/heads/main", agent)
	run("one agent commit", 1)
	run("third run, nothing new", 0)
}

// TestAgentRefsKeptMatchesFullScan is devco:D-1118's lifecycle: a store's
// refs go through what lore and people do to them (commits by the person
// and, from old lore versions, by an agent; new refs at old commits;
// merges; refs moved back or rewritten; refs removed), and after every
// step the kept scan counts exactly what a full scan counts.
func TestAgentRefsKeptMatchesFullScan(t *testing.T) {
	for seed := range uint64(4) {
		t.Run("seed"+strconv.FormatUint(seed, 10), func(t *testing.T) {
			dir := t.TempDir()
			agentScanGit(t, dir, "", "init", "-q", "--bare")
			tree := agentScanGit(t, dir, "", "mktree")
			rng := rand.New(rand.NewPCG(seed, 1118))
			var commits []string
			refs := map[string]string{}
			n := 0
			commit := func(agentLine bool, parents ...string) string {
				n++
				who, msg := "", "lore: memory add "+strconv.Itoa(n)
				switch {
				case agentLine && rng.IntN(2) == 0:
					who = "Alice Example via codex <agent.auto/codex/0a1b2c@lore.invalid>"
				case agentLine:
					msg += "\n\nLore-Agent: codex (agent:auto/codex/0a1b2c)"
				}
				args := []string{"commit-tree", tree, "-m", msg}
				for _, p := range parents {
					args = append(args, "-p", p)
				}
				id := agentScanGit(t, dir, who, args...)
				commits = append(commits, id)
				return id
			}
			set := func(ref, id string) {
				refs[ref] = id
				agentScanGit(t, dir, "", "update-ref", ref, id)
			}
			pick := func() string {
				names := slices.Sorted(maps.Keys(refs))
				return names[rng.IntN(len(names))]
			}
			set("refs/heads/main", commit(false))
			keep := filepath.Join(t.TempDir(), "scan.gob")
			for step := range 40 {
				// mostly person commits; agent ones in a quarter of the
				// steps, so some stores have none for a long stretch
				agentOK := seed%2 == 1 || step > 25
				switch op := rng.IntN(10); {
				case op < 4:
					r := pick()
					set(r, commit(agentOK && rng.IntN(4) == 0, refs[r]))
				case op < 6:
					set("refs/lore/layer/acme/l"+strconv.Itoa(step), commits[rng.IntN(len(commits))])
				case op == 6:
					a, b := pick(), pick()
					if refs[a] != refs[b] {
						set(a, commit(false, refs[a], refs[b]))
					}
				case op == 7:
					// moved back or rewritten: a ref at an older commit, or a
					// new commit off an older one
					r := pick()
					old := commits[rng.IntN(len(commits))]
					if rng.IntN(2) == 0 {
						set(r, old)
					} else {
						set(r, commit(agentOK && rng.IntN(3) == 0, old))
					}
				case op == 8 && len(refs) > 1:
					r := pick()
					if r != "refs/heads/main" {
						delete(refs, r)
						agentScanGit(t, dir, "", "update-ref", "-d", r)
					}
				default:
					set("refs/lore/live/acme/r"+strconv.Itoa(step), commit(agentOK && rng.IntN(2) == 0, refs[pick()]))
				}
				if rng.IntN(3) == 0 {
					continue // several steps between two doctor runs
				}
				kept, kt, err := AgentRefsKept(t.Context(), dir, keep, "refs/heads", "refs/lore")
				if err != nil {
					t.Fatal(err)
				}
				full, ft, err := AgentRefsAt(t.Context(), dir, "refs/heads", "refs/lore")
				if err != nil {
					t.Fatal(err)
				}
				sameAgentCounts(t, "step "+strconv.Itoa(step), kept, full, kt, ft)
			}
		})
	}
}

// TestAgentRefsKeptPassesOverABrokenFile: a kept file that is not one,
// or of another format, is passed over (a full read) and written again.
func TestAgentRefsKeptPassesOverABrokenFile(t *testing.T) {
	dir := t.TempDir()
	agentScanGit(t, dir, "", "init", "-q", "--bare")
	tree := agentScanGit(t, dir, "", "mktree")
	c1 := agentScanGit(t, dir, "Alice Example via codex <agent.auto/codex/0a1b2c@lore.invalid>", "commit-tree", tree, "-m", "one")
	c2 := agentScanGit(t, dir, "", "commit-tree", tree, "-p", c1, "-m", "two")
	agentScanGit(t, dir, "", "update-ref", "refs/heads/main", c2)
	keep := filepath.Join(t.TempDir(), "scan.gob")
	if err := os.WriteFile(keep, []byte("not a kept scan"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := agentScanCommits.Load()
	got, total, err := AgentRefsKept(t.Context(), dir, keep, "refs/heads")
	if err != nil || total != 1 || len(got) != 1 || got[0].Agent != 1 || agentScanCommits.Load()-before != 2 {
		t.Fatalf("over a broken file: %+v %d %v, read %d", got, total, err, agentScanCommits.Load()-before)
	}
	if len(readAgentScan(keep)) != 1 {
		t.Fatal("the kept file was not written again")
	}
}

// TestAgentRefsKeptAfterAPrunedTip: a kept tip whose commit git no longer
// has (a rewritten ref, then a gc) does not fail the scan: the new tip's
// whole history is read, and it counts what a full scan counts.
func TestAgentRefsKeptAfterAPrunedTip(t *testing.T) {
	dir := t.TempDir()
	agentScanGit(t, dir, "", "init", "-q", "--bare")
	tree := agentScanGit(t, dir, "", "mktree")
	c1 := agentScanGit(t, dir, "", "commit-tree", tree, "-m", "one")
	c2 := agentScanGit(t, dir, "", "commit-tree", tree, "-p", c1, "-m", "two")
	agentScanGit(t, dir, "", "update-ref", "refs/heads/main", c2)
	keep := filepath.Join(t.TempDir(), "scan.gob")
	if _, _, err := AgentRefsKept(t.Context(), dir, keep, "refs/heads"); err != nil {
		t.Fatal(err)
	}
	// main rewritten (the agent commit is new), the old tip pruned
	r1 := agentScanGit(t, dir, "Alice Example via codex <agent.auto/codex/0a1b2c@lore.invalid>", "commit-tree", tree, "-m", "one again")
	agentScanGit(t, dir, "", "update-ref", "refs/heads/main", r1)
	agentScanGit(t, dir, "", "reflog", "expire", "--expire=now", "--all")
	agentScanGit(t, dir, "", "gc", "-q", "--prune=now")
	if out, err := exec.Command(mustGit(t), "-C", dir, "cat-file", "-e", c2).CombinedOutput(); err == nil {
		t.Fatalf("the old tip %s is still there: %s", c2, out)
	}
	kept, kt, err := AgentRefsKept(t.Context(), dir, keep, "refs/heads")
	if err != nil {
		t.Fatal(err)
	}
	full, ft, err := AgentRefsAt(t.Context(), dir, "refs/heads")
	if err != nil {
		t.Fatal(err)
	}
	sameAgentCounts(t, "after the prune", kept, full, kt, ft)
	if kt != 1 {
		t.Fatalf("counted %d agent commits, want 1", kt)
	}
}
