//go:build journeys && !windows

package journeys

// realshape_gitcalls_test.go — devco:D-1139 (bug hunt H-401): on a small
// world of the real shape, with git itself reading (LORE_GIT_FAST=0)
// right after an upgrade, each command the budgets measure asks git each
// question once. Before, lore doctor asked the store's remote twice (`git
// ls-remote --heads`: the store was configured both in the org's
// lore-org.yaml and in the repo's stores.yaml, one probe per place), the
// commit checks listed the same refs and ran the same rev-lists once per
// part of the check, the pre-push checks asked whether the remote's old
// tip exists three times, and every part of lore asked git one location
// question of its own (`rev-parse --git-path index`, `... hooks`, `...
// config`, `--git-common-dir`, ...): 99 git processes per doctor on shape
// A, against a target of 90.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/realshape"
)

// jGCShape is a small store of the real shape: a few folders, layer refs,
// remote refs and big commits, built in seconds.
var jGCShape = realshape.Shape{Label: "T", Folders: 2, Rows: 60, Commits: 40, RemoteRefs: 6, LayerRefs: 2, Biggest: []int{6, 9, 14}}

// jGCAgain are git questions a command may ask twice in one repository,
// each with why: the pre-push hook's live session asks again after taking
// the live lock (another process may have moved the refs meanwhile: its
// read cache is emptied then), and object reads fed on stdin differ by
// what they are fed.
var jGCAgain = map[string]string{
	"pre-push hook|cat-file -e <sha>^{commit}":           "the live session asks again under the live lock",
	"pre-push hook|merge-base --is-ancestor <sha> <sha>": "the live session asks again under the live lock",
}

// jGCReadOnly are the commands that write nothing git reads back (doctor
// and the leak checks): any question asked twice in one of them is a
// repeat. The others render or commit between their reads, so a read
// after the write is a new question.
var jGCReadOnly = map[string]bool{"lore doctor": true, "commit-msg leak check": true, "pre-commit leak check": true, "pre-push hook": true}

// jGCFedOnStdin are commands whose question is what they read on stdin
// (the trace does not show it), so a second run is another question.
var jGCFedOnStdin = []string{"cat-file --batch", "diff-tree --stdin", "check-ignore -v -n -z --stdin"}

// jGCLocationRe matches a rev-parse that asks only where things are (the
// location batch answers these: one git per repository).
var jGCLocationRe = regexp.MustCompile(`^rev-parse( --path-format=absolute)? --git-path `)

func TestJourneyRealShapeAsksEachGitQuestionOnce(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	rs := jRealShape(t, w, jGCShape)
	lap := rs.lap
	w.Step("shape-T/a-history-to-push-and-amend", func() {
		for i := range 2 {
			rs.shop.WriteFile(fmt.Sprintf("base%d.go", i), "package main\n")
			jQuiet(rs.shop, "add", "-A")
			jQuiet(rs.shop, "commit", "-q", "-m", fmt.Sprintf("Base %d", i))
		}
		rs.shop.WriteFile("staged.go", "package main\n\nconst staged = 1\n")
		jQuiet(rs.shop, "add", "staged.go")
		lap.LoreIn(rs.shop, "render").OK(t)
	})
	w.Step("shape-T/every-command-with-git-reading-after-an-upgrade-asks-each-question-once", func() {
		lap.SetEnv(jShapeGitFastEnv, "0")
		defer lap.SetEnv(jShapeGitFastEnv, "")
		for _, c := range jRSCmds {
			// as the budgets measure it: the command ran once, then lore
			// was installed again at a new path
			lap.LoreStdinIn(rs.shop, jGCStdin(c, rs), c.args(rs)...)
			jShapeUpgrade(t, w)
			args := c.args(rs)
			stdin := jGCStdin(c, rs)
			events := filepath.Join(t.TempDir(), "trace2.json")
			lap.SetEnv("GIT_TRACE2_EVENT", events)
			r := lap.LoreStdinIn(rs.shop, stdin, args...)
			lap.SetEnv("GIT_TRACE2_EVENT", "")
			if c.name == "lore doctor" {
				if r.Code > 1 {
					t.Fatalf("lore doctor: exit %d\n%s", r.Code, r.Out())
				}
			} else {
				r.OK(t)
			}
			calls := jGCCalls(t, events)
			if jGCReadOnly[c.name] {
				if again := jGCRepeats(c.name, calls); len(again) > 0 {
					t.Errorf("%s asked git the same question again: %s\n  every git it ran:\n%s", c.name, strings.Join(again, "; "), jGCList(calls))
				}
			}
			lsRemote, located := 0, map[string]int{}
			for _, call := range calls {
				if strings.Contains(call.argv, " ls-remote --heads ") || strings.HasPrefix(call.argv, "ls-remote --heads ") {
					lsRemote++
				}
				if jGCLocationRe.MatchString(call.argv) {
					located[call.repo]++
				}
			}
			if c.name == "lore doctor" && lsRemote != 1 {
				t.Errorf("lore doctor asked the store's remote %d times (git ls-remote --heads), want 1: one store, configured in two places", lsRemote)
			}
			for repo, n := range located {
				t.Errorf("%s asked git %d location question(s) one by one in %s; want them answered by the one location batch", c.name, n, repo)
			}
		}
	})
}

// jGCCall is one git process lore started: the repository it ran in (its
// work tree, "" when none) and its arguments.
type jGCCall struct{ repo, argv string }

// jGCCalls reads the git processes lore itself started (not git's own
// children) from a GIT_TRACE2_EVENT file.
func jGCCalls(t *testing.T, events string) []jGCCall {
	t.Helper()
	b, err := os.ReadFile(events)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	argv, repo := map[string]string{}, map[string]string{}
	var order []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Event    string   `json:"event"`
			SID      string   `json:"sid"`
			Argv     []string `json:"argv"`
			Worktree string   `json:"worktree"`
		}
		if json.Unmarshal([]byte(line), &e) != nil || strings.Contains(e.SID, "/") {
			continue // a git started by git
		}
		switch e.Event {
		case "start":
			if len(e.Argv) > 0 {
				order = append(order, e.SID)
				argv[e.SID] = strings.Join(e.Argv[1:], " ")
			}
		case "def_repo":
			repo[e.SID] = e.Worktree
		}
	}
	out := make([]jGCCall, 0, len(order))
	for _, sid := range order {
		out = append(out, jGCCall{repo: repo[sid], argv: jGCOverrideRe.ReplaceAllString(argv[sid], "<store runner options> ")})
	}
	return out
}

// jGCOverrideRe matches the -c options lore's store runner puts before
// every call (one path per clone), shortened in messages.
var jGCOverrideRe = regexp.MustCompile(`(-c (commit\.gpgsign|core\.hooksPath|core\.autocrlf|merge\.lore\.driver|gc\.auto|maintenance\.auto)=\S* )+`)

// jGCShaRe matches an object id (masked when matching jGCAgain).
var jGCShaRe = regexp.MustCompile(`\b[0-9a-f]{40}\b`)

// jGCStdin is command c's input, if any.
func jGCStdin(c jRSCmd, rs *jRSWorld) string {
	if c.stdin == nil {
		return ""
	}
	return c.stdin(rs)
}

// jGCList is calls one per line, for a failure message.
func jGCList(calls []jGCCall) string {
	var b strings.Builder
	for _, c := range calls {
		fmt.Fprintf(&b, "    %s | %s\n", filepath.Base(c.repo), c.argv)
	}
	return b.String()
}

// jGCRepeats are the questions command cmd asked twice in one repository,
// bar jGCAgain and the stdin-fed ones, each with its count.
func jGCRepeats(cmd string, calls []jGCCall) []string {
	n := map[jGCCall]int{}
	for _, c := range calls {
		n[c]++
	}
	var out []string
	for c, k := range n {
		if k < 2 || jGCFed(c.argv) {
			continue
		}
		if _, ok := jGCAgain[cmd+"|"+jGCShaRe.ReplaceAllString(c.argv, "<sha>")]; ok && k == 2 {
			continue
		}
		out = append(out, fmt.Sprintf("%dx %q in %s", k, c.argv, c.repo))
	}
	sort.Strings(out)
	return out
}

// jGCFed reports whether argv's question is what it reads on stdin.
func jGCFed(argv string) bool {
	for _, f := range jGCFedOnStdin {
		if strings.Contains(argv, f) {
			return true
		}
	}
	return false
}
