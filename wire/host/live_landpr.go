package host

// live_landpr.go — a client repo's landing goes through a pull request
// (devco:D-1046, #226 item 5). A client repo takes changes through pull
// requests by convention even where its host does not enforce it (no
// branch protection to refuse the push, so the ride-along of a protected
// branch never starts). `lore sync` pushed a "lore: land N rows" commit
// straight onto its default branch. Now:
//
//	landing pass ─▶ own repo (or no org)         ─▶ the default branch, as before
//	             ─▶ client repo, lore.landdirect  ─▶ the default branch (opted in)
//	             ─▶ client repo, a person at a terminal (not an agent)
//	                   ─▶ "land N rows straight onto main?" y ─▶ the default branch
//	                                                      else ─▶ lore/land
//	             ─▶ client repo, anyone else       ─▶ lore/land
//	lore/land    ─▶ one commit built on main's tip, pushed with a lease;
//	                the line names `gh pr create …` (or the compare page)
//	             ─▶ held already (pull request not merged) ─▶ nothing pushed
//
// The rows stay live until the default branch holds them (the pull request
// merged), then leave live as every landed row does.

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/live"
)

// LandPRBranch is the branch a client repo's landing commit goes to: one
// fixed name, so a sync before the merge updates the same pull request
// instead of opening a second one.
const LandPRBranch = "lore/land"

// GitKeyLandDirect is the git config key (clone, global or system) that
// lets landings in a client repo push straight to the default branch, as
// in an own repo: `git config lore.landdirect true`.
const GitKeyLandDirect = "lore.landdirect"

// LandAskFunc asks the person at the terminal one yes/no question and
// reports the answer; it returns false without asking when no person can
// answer (no terminal). cmd/lore passes a stdin prompt; nil never asks.
type LandAskFunc func(ctx context.Context, question string) bool

// landTarget is where this pass's landing of n rows onto branch goes: ""
// for branch itself, else LandPRBranch. A client repo asks once per
// session; the answer holds for the session's second pass.
func (s *liveSession) landTarget(ctx context.Context, branch string, n int) string {
	if !clientRepoHere(ctx, s.h.cfg.ClientRepo) || s.landDirectSet(ctx) {
		return ""
	}
	if s.landAnswer == nil {
		yes := false
		if s.h.cfg.LandAsk != nil && !s.agent {
			yes = s.h.cfg.LandAsk(ctx, fmt.Sprintf(landAskQuestion, n, branch, LandPRBranch))
		}
		s.landAnswer = &yes
	}
	if *s.landAnswer {
		return ""
	}
	return LandPRBranch
}

// landAskQuestion is the client repo's question: rows, branch, PR branch.
const landAskQuestion = "this is a client repo: push %d finished row(s) straight onto %s? (no: they go to branch %s for a pull request) [y/N]: "

// landDirectSet reports whether git config lore.landdirect is true at any
// level git reads (a value git cannot read as a bool is not true).
func (s *liveSession) landDirectSet(ctx context.Context) bool {
	out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--bool", "--get", GitKeyLandDirect}})
	if err != nil {
		return false
	}
	on, perr := strconv.ParseBool(strings.TrimSpace(string(out)))
	return perr == nil && on
}

// prStep is how the person opens the pull request from pr into base, as
// it works where it is printed: `gh pr create` when the remote is on
// GitHub and gh is installed, else GitHub's compare page, else plain words
// for any other host.
func (s *liveSession) prStep(ctx context.Context, base, pr string) string {
	// the url as configured: `git remote get-url` applies insteadOf, which
	// can turn a GitHub address into a mirror the person never opens
	url, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--get", "remote." + s.ref.RemoteName + ".url"}})
	slug, onGitHub := "", false
	if err == nil {
		slug, onGitHub = githubSlug(strings.TrimSpace(string(url)))
	}
	switch {
	case onGitHub && ghOnPath():
		return "open it with `gh pr create --base " + base + " --head " + pr + " --fill`"
	case onGitHub:
		return "open it at https://github.com/" + slug + "/compare/" + base + "..." + pr + "?expand=1"
	}
	return "open a pull request from " + pr + " into " + base + " on your git host"
}

// ghOnPath reports whether the GitHub CLI is installed (a var so tests
// pick either branch of prStep).
var ghOnPath = func() bool {
	_, err := exec.LookPath("gh")
	return err == nil
}

// githubSlug is "owner/repo" of a GitHub remote url (ssh, scp-like or
// https form) and whether url is one.
func githubSlug(url string) (string, bool) {
	rest := ""
	for _, prefix := range []string{"git@github.com:", "ssh://git@github.com/", "https://github.com/", "http://github.com/"} {
		if strings.HasPrefix(url, prefix) {
			rest = strings.TrimPrefix(url, prefix)
			break
		}
	}
	rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
	owner, repo, ok := strings.Cut(rest, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", false
	}
	return rest, true
}

// landPRLine is landLines' line for a landing that went to (or waits in)
// the pull request branch: prefix, count, verb phrase, PR branch, base,
// how to open the pull request.
const landPRLine = "%s%d row(s) %s branch %s, not %s: this client repo takes changes through pull requests; %s (`git config " + GitKeyLandDirect + " true` lets lore push to %s directly)"

// prLines are landLines' lines for live.LandBranch and LandBranchHeld.
func prLines(out landOutcome) []string {
	verb := "went to"
	if out.Status == live.LandBranchHeld {
		verb = "wait for their pull request in"
	}
	return []string{fmt.Sprintf(landPRLine, liveLogPrefix, out.PRRows, verb, out.PRBranch, out.Branch, out.PRStep, out.Branch)}
}
