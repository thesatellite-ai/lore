package git

import (
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
)

// TestBuiltTimesAreTheLogs (public issue #102): when each commit can have
// been made, worked out while a full replay reads its log, is what the git
// log of its own answered (leftCommitTimes): on histories with merges,
// author dates apart from commit dates, commits dated before what they are
// built on, and some dated ahead of the clock.
func TestBuiltTimesAreTheLogs(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(102, 1))
	dir := t.TempDir()
	agentScanGit(t, dir, "", "init", "-q", "--bare")
	tree := agentScanGit(t, dir, "", "mktree")
	date := func() string {
		year := "2025"
		if rng.IntN(8) == 0 {
			year = "2090" // a clock ahead
		}
		return year + "-0" + strconv.Itoa(1+rng.IntN(9)) + "-" + strconv.Itoa(10+rng.IntN(18)) + "T00:00:00Z"
	}
	var made []string
	for i := range 80 {
		args := []string{"-C", dir, "commit-tree", tree, "-m", strconv.Itoa(i)}
		var parents []string
		for range min(i, 1+rng.IntN(2)) {
			if p := made[len(made)-1-rng.IntN(min(len(made), 5))]; !slices.Contains(parents, p) {
				parents = append(parents, p)
				args = append(args, "-p", p)
			}
		}
		cmd := exec.Command(mustGit(t), args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(dir, ".nogit"), "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_DATE="+date(), "GIT_COMMITTER_DATE="+date(),
			"GIT_AUTHOR_NAME=x", "GIT_AUTHOR_EMAIL=max@example.com", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=max@example.com")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, strings.TrimSpace(string(out)))
	}
	b := &Backend{git: runner{bin: mustGit(t)}, work: dir}
	st := newRosterState()
	max := mustID[ids.Actor](t).String()
	st.setDoc(orgPath(string(schema.TableActors), mustID[ids.Actor](t)), rosterDoc{ID: max, StableKey: "human:max@example.com"})
	st.roles = map[string][]roleSpan{max: make([]roleSpan, 2)}
	if st.actorOf("max@example.com") != max {
		t.Fatal("the fixture's author is not on its roster")
	}
	tip := made[len(made)-1]
	want, err := b.leftCommitTimes(t.Context(), st, tip)
	if err != nil {
		t.Fatal(err)
	}
	commits, err := b.replayCommits(t.Context(), tip)
	if err != nil {
		t.Fatal(err)
	}
	times := &builtTimes{now: b.clockNow().Unix(), on: map[string]int64{}}
	for chunk := range slices.Chunk(commits, 7) {
		times.note(chunk)
	}
	if len(commits) < 40 || len(want) != len(commits) {
		t.Fatalf("%d commits, %d timed by git log: the fixture lost its point", len(commits), len(want))
	}
	later := 0
	for _, c := range commits {
		if c.earliest != want[c.id] {
			t.Errorf("%s: earliest %d, the git log says %d", c.id, c.earliest, want[c.id])
		}
		if c.earliest > c.authored && c.earliest > c.at {
			later++
		}
	}
	if later == 0 {
		t.Error("no commit is dated before what it is built on: the fixture lost its point")
	}
}

// TestShortReplayKeepsTheGCPace (public issue #102): only a long history
// slows the heap's growth for the rest of the process (paceReplayGC); an
// ordinary store's first read collected memory over and over for it.
func TestShortReplayKeepsTheGCPace(t *testing.T) {
	o := newOrgTeam(t)
	b := orgFolderClone(t, o.h.remote)
	h, err := b.head(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	was := debug.SetGCPercent(400)
	min := replayPaceMin
	t.Cleanup(func() { debug.SetGCPercent(was); replayPaceMin = min })
	paceAfter := func() int {
		if _, err := b.fullReplay(t.Context(), h); err != nil {
			t.Fatal(err)
		}
		return debug.SetGCPercent(400)
	}
	if got := paceAfter(); got != 400 {
		t.Errorf("after a short replay the pace is %d, want it left at 400", got)
	}
	replayPaceMin = 1
	if got := paceAfter(); got != replayGCPercent {
		t.Errorf("after a long replay the pace is %d, want %d", got, replayGCPercent)
	}
}
