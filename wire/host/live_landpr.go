package host

// live_landpr.go — a landing onto a shared main goes through a pull
// request (devco:D-1046, #226 item 5; devco:D-1096, issue #1). Teams take
// changes to a shared main through pull requests by convention even where
// the host does not enforce it (no branch protection to refuse the push,
// so the ride-along of a protected branch never starts). `lore sync`
// pushed a "lore: land N rows" commit straight onto the default branch:
// first only client repos went to a pull request branch, now every repo
// whose main is shared does. Now:
//
//	landing pass ─▶ lore.landdirect true          ─▶ the default branch (opted in)
//	             ─▶ lore.landdirect false         ─▶ lore/land (opted in)
//	             ─▶ client repo, or a remote at a network address
//	                (https, ssh, git or scp-like host:path: a shared main)
//	                ─▶ a person at a terminal (not an agent)
//	                   ─▶ "land N rows straight onto main?" y ─▶ the default branch
//	                                                      else ─▶ lore/land
//	                ─▶ anyone else                  ─▶ lore/land
//	             ─▶ own repo whose remote is a local path or file:// url
//	                (a personal scratch remote: nobody else shares that
//	                main)                           ─▶ the default branch, as before
//	             ─▶ no remote                       ─▶ nothing lands, as before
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

// LandPRBranch is the branch a landing commit goes to when the default
// branch takes changes through pull requests: one fixed name, so a sync
// before the merge updates the same pull request instead of opening a
// second one.
const LandPRBranch = "lore/land"

// GitKeyLandDirect is the git config key (clone, global or system) that
// picks the landing route over the default (landRoute): true pushes
// landings straight to the default branch, false always sends them to
// LandPRBranch: `git config lore.landdirect true`.
const GitKeyLandDirect = "lore.landdirect"

// LandAskFunc asks the person at the terminal one yes/no question and
// reports the answer; it returns false without asking when no person can
// answer (no terminal). cmd/lore passes a stdin prompt; nil never asks.
type LandAskFunc func(ctx context.Context, question string) bool

// Why a landing goes to LandPRBranch (landRoute); landPRLine and the
// question name it.
const (
	landWhyClient = "this client repo takes changes through pull requests"
	landWhyShared = "main on a shared remote takes lore's landings through pull requests"
	landWhyConfig = "git config " + GitKeyLandDirect + " false sends this repo's landings through pull requests"
)

// landRoute is why this repo's landings go to LandPRBranch, "" when they
// push straight to the default branch: lore.landdirect decides when set;
// else a client repo, or a repo whose remote is at a network address (a
// main other people share), goes to the branch; an own repo whose remote
// is a local path keeps landing directly (devco:D-1096).
func (s *liveSession) landRoute(ctx context.Context) string {
	if on, set := s.landDirect(ctx); set {
		if on {
			return ""
		}
		return landWhyConfig
	}
	if clientRepoHere(ctx, s.h.cfg.ClientRepo) {
		return landWhyClient
	}
	if sharedRemoteURL(s.landRemoteURL(ctx)) {
		return landWhyShared
	}
	return ""
}

// landTarget is where this pass's landing of n rows onto branch goes: ""
// for branch itself, else LandPRBranch, and why (landRoute). A person at
// a terminal is asked once per session; the answer holds for the
// session's second pass.
func (s *liveSession) landTarget(ctx context.Context, branch string, n int) (string, string) {
	why := s.landRoute(ctx)
	if why == "" {
		return "", ""
	}
	if s.landAnswer == nil {
		yes := false
		if s.h.cfg.LandAsk != nil && !s.agent {
			yes = s.h.cfg.LandAsk(ctx, fmt.Sprintf(landAskQuestion, why, n, branch, LandPRBranch))
		}
		s.landAnswer = &yes
	}
	if *s.landAnswer {
		return "", ""
	}
	return LandPRBranch, why
}

// landAskQuestion is the question: why, rows, branch, PR branch.
const landAskQuestion = "%s: push %d finished row(s) straight onto %s? (no: they go to branch %s for a pull request; `git config " + GitKeyLandDirect + " true` lands directly without asking) [y/N]: "

// landDirect is git config lore.landdirect at any level git reads: its
// value and whether it is set (a value git cannot read as a bool is not
// set).
func (s *liveSession) landDirect(ctx context.Context) (bool, bool) {
	out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--bool", "--get", GitKeyLandDirect}})
	if err != nil {
		return false, false
	}
	on, perr := strconv.ParseBool(strings.TrimSpace(string(out)))
	return on, perr == nil
}

// landRemoteURL is the landing remote's url as configured, read now (""
// when none): `git remote get-url` applies insteadOf, which can turn a
// hosted address into a local mirror the person never opens.
func (s *liveSession) landRemoteURL(ctx context.Context) string {
	if s.ref.RemoteName == "" {
		return ""
	}
	url, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--get", "remote." + s.ref.RemoteName + ".url"}})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(url))
}

// sharedRemoteURL reports whether url names a remote at a network address
// (a scheme other than file://, or git's scp-like host:path), where other
// people share its main; a local path or file:// url is a personal
// scratch remote on this machine.
func sharedRemoteURL(url string) bool {
	if url == "" {
		return false
	}
	if scheme, _, ok := strings.Cut(url, "://"); ok && !strings.ContainsAny(scheme, "/\\") {
		return scheme != "file"
	}
	// git reads host:path as scp-like when the colon comes before any
	// slash; a one-letter host is a Windows drive (C:\repo)
	colon := strings.IndexByte(url, ':')
	if colon <= 0 || strings.ContainsAny(url[:colon], "/\\") {
		return false
	}
	return colon > 1
}

// prStep is how the person opens the pull request from pr into base, as
// it works where it is printed: `gh pr create` when the remote is on
// GitHub and gh is installed, else GitHub's compare page, else plain words
// for any other host.
func (s *liveSession) prStep(ctx context.Context, base, pr string) string {
	slug, onGitHub := githubSlug(s.landRemoteURL(ctx))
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
// why (landRoute), how to open the pull request.
const landPRLine = "%s%d row(s) %s branch %s, not %s: %s; %s (`git config " + GitKeyLandDirect + " true` lets lore push to %s directly)"

// prLines are landLines' lines for live.LandBranch and LandBranchHeld.
func prLines(out landOutcome) []string {
	verb := "went to"
	if out.Status == live.LandBranchHeld {
		verb = "wait for their pull request in"
	}
	return []string{fmt.Sprintf(landPRLine, liveLogPrefix, out.PRRows, verb, out.PRBranch, out.Branch, out.PRWhy, out.PRStep, out.Branch)}
}
