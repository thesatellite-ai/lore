package host

// live_doctor.go — the live-rows rows of `lore doctor` for a binary built
// from the root module (LORE_TEAM_SPEC §9.4; ported in part from saas/cmd/cli
// live_doctor.go doctorLive, P3-MODEB-7). Only real problems are warnings
// (they degrade health); facts every team with live rows has (rows only in
// live, writes not pushed) are notes:
//
//	warning: the remote refused refs/lore/live, the remote live ref was
//	         rewritten, rows past live.max_age not copied, conflict markers
//	note:    last fetch, writes not pushed, rows only in live, rows waiting
//	         to land (and why: a protected default branch rides on the push)
//
//	warning: an unsafe fetch refspec into refs/lore/*, missing post-commit /
//	         pre-push blocks, a shallow clone
//	note:    the tracking refspec, the hook blocks, the live ref's commits
//	         since the last compaction

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/gitremote"
	"github.com/thesatellite-ai/lore/adapters/live"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
	"github.com/thesatellite-ai/lore/wire"
)

// liveDoctorPrefix starts every live doctor line.
const liveDoctorPrefix = "live: "

// doctorStoresOnlyNote is ops/doctor's note for a binary without lore.db
// checks (its Run adds it only when no Host is set; this Host replaces it).
const doctorStoresOnlyNote = "this build checks the stores only (no lore.db checks)"

// liveDoctor is the doctor Host LiveHook installs: the inner Host's base
// (or ops/doctor's default one) plus the live rows of the cwd project.
type liveDoctor struct {
	h     *liveHost
	inner opsdoctor.Host
}

// Base implements opsdoctor.Host.
func (d liveDoctor) Base(ctx context.Context, fix bool) (opsdoctor.Base, error) {
	base := opsdoctor.Base{Status: opsdoctor.StatusHealthy, DBOK: true, Notes: []string{doctorStoresOnlyNote}}
	if d.inner != nil {
		var err error
		if base, err = d.inner.Base(ctx, fix); err != nil {
			return base, err
		}
	}
	warn := func(msg string) {
		base.Warnings = append(base.Warnings, liveDoctorPrefix+msg)
		if base.Status == opsdoctor.StatusHealthy {
			base.Status = opsdoctor.StatusDegraded
		}
	}
	note := func(msg string) { base.Notes = append(base.Notes, liveDoctorPrefix+msg) }
	doctorWorkflowPin(ctx, d.h.cfg.WorkDir, d.h.pinVersion(), fix, warn) // devco:D-742
	d.h.doctorMachineGuard(ctx, fix, warn, note)                         // devco H-119
	s, folder, err := liveSync{h: d.h}.here(ctx)
	if err != nil || s == nil {
		// not a lore project in a git repo: no live rows to report; a
		// client repo with no .lore/ still has its leak guard (D-730)
		d.h.doctorClientGuard(ctx, fix, warn, note)
		return base, nil
	}
	if s.ref.Remote != nil {
		// plain doctor reads: it looks at the refspec and adds none
		// (owner bug 6); --fix adds it
		look := gitremote.InspectTrackingRefspec
		if fix {
			look = gitremote.EnsureTrackingRefspec
		}
		st, rerr := look(ctx, s.repo, s.ref.RemoteName)
		switch {
		case rerr != nil:
			warn("cannot check the fetch refspec: " + rerr.Error())
		case len(st.Unsafe) > 0:
			warn("a fetch refspec writes straight into refs/lore/* and can overwrite unpushed live writes on a plain git fetch: " + strings.Join(st.Unsafe, ", ") + " (remove it; lore uses refs/lore-remote/)")
		case !st.Present && wire.ProjectFormatOld(s.top):
			// fmt1: the one next step there is lore migrate run (doctor's
			// format line); lore sync writes nothing of a 0.1.17 project
		case !st.Present:
			note("tracking refspec not configured, so a plain `git fetch` does not fetch live rows (lore's own fetch does); `lore sync` or `lore doctor --fix` adds it")
		default:
			note("tracking refspec installed, not forced into refs/lore/*")
		}
	}
	if why := s.noteText(liveNoteRefused); why != "" {
		warn("the remote refused a push to refs/lore/live, so live rows stay on this machine (the host may allow only branches and tags): " + why)
	}
	if why := s.noteText(liveNoteFault); why != "" {
		// B3-14: waiting never fixes a wrong address or refused
		// credentials, so doctor names the remote rather than "offline"
		warn("live writes cannot be pushed: " + why + " (fix the remote's address with `git remote set-url " + s.ref.RemoteName + " <url>`, its folder's permissions or its credentials, as the reason says; the writes wait here)")
	}
	switch {
	case errors.Is(s.blocked, live.ErrRemoteGoneURLUnknown):
		warn(liveGoneURLUnknownText + "; live writes are stopped: " + liveGoneHint)
	case errors.Is(s.blocked, live.ErrRemoteLiveGone):
		warn(liveGoneText + "; live writes are stopped: " + liveGoneHint)
	case s.blocked != nil:
		warn("the remote live ref was deleted or rewritten; live writes are stopped until `lore live restore` (" + liveStoppedOthersGoOn + ")")
	}
	now := s.clk.Now()
	if at := live.FetchStamp(s.stateDir); !at.IsZero() {
		note("last fetch " + now.Sub(at).Round(time.Second).String() + " ago")
	}
	if snap, serr := s.ref.Snapshot(ctx); serr == nil && snap.Ahead() {
		p, _ := s.ref.Pending() // display only: max(len, 1) still reports the unpushed state
		note(fmt.Sprintf("%d live write(s) not pushed yet", max(len(p), 1)))
	}
	plan, err := s.plan(ctx, folder, nil)
	if err != nil {
		warn("read live ref: " + err.Error())
		return base, nil
	}
	branch := s.defaultBranch(ctx)
	keep := s.linkFilter(ctx)
	lands := landsNext(plan, folder, keep) // what the next sync lands (devco N-14)
	only, old, waiting, conflicts := 0, 0, 0, 0
	for _, p := range plan {
		if p.File.Deleted() {
			continue
		}
		if keep != nil && !p.File.Block.ToRepo {
			// devco:D-1095: a linked repo never lands its rows from before
			// the link (nor an actor row beside them), so none "reaches
			// main at live.max_age" or "waits to land"; the warning below
			// names the move
			if p.File.Block.Conflict || isConflict(p) {
				conflicts++
			}
			continue
		}
		if !p.Decision.OnMain() { // devco N-14: main holds this version too
			only++
		}
		if p.File.Block.Conflict || isConflict(p) {
			conflicts++
		}
		if lands[p.Key] {
			waiting++
		}
		since := p.File.Block.LastCopyAt
		if since.IsZero() {
			since = p.File.Block.LiveSince
		}
		// devco N-14: a row main already holds (its max-age copy landed)
		// is copied, whatever its live block's copy time says
		if !since.IsZero() && now.Sub(since) > s.cfg.MaxAge && !p.Leave && !p.Decision.OnMain() {
			old++
		}
	}
	if keep != nil {
		// devco:D-1095: name the move for the rows from before the link
		// (companion rows, an actor beside them, go when their rows go)
		if n := linkHeldCount(plan); n > 0 {
			_, move := s.linkHeld(ctx)
			warn(fmt.Sprintf(doctorLinkHeldWarning, n, branch, move))
		}
	}
	if only > 0 {
		note(fmt.Sprintf("%d row(s) exist only in live (forks, ZIP downloads and shallow clones do not carry refs/lore/*; open rows reach %s at live.max_age)", only, branch))
	}
	if waiting > 0 {
		why := "the next live write or `lore sync` lands them"
		if s.noteText(liveNoteProtected) != "" {
			why = branch + " is protected: they ride on your next push"
		}
		note(fmt.Sprintf("%d row(s) waiting to land; %s", waiting, why))
	}
	if old > 0 {
		warn(fmt.Sprintf("%d live row(s) older than live.max_age not copied to %s yet (run `lore sync`)", old, branch))
	}
	if conflicts > 0 {
		warn(fmt.Sprintf("%d live row(s) carry conflict markers and cannot land (`lore sync conflicts`)", conflicts))
	}
	if n, cerr := s.ref.CommitCount(ctx); cerr == nil && n > 0 {
		_, tree, _ := s.ref.LocalTree(ctx) // display only: an unreadable tree shows epoch 0
		note(fmt.Sprintf("live ref: %d commit(s) since the last compaction (epoch %d; automatic past %d)", n, tree.Epoch(), s.cfg.CompactAfter))
	}
	s.doctorHooks(ctx, branch, fix, warn, note)
	// S-8: row files removed by hand, not deleted with lore (handdelete.go)
	if root := liveProjectRoot(d.h.cfg.WorkDir); root != "" {
		if changed, _, cerr := changedUnder(ctx, s.repo, root, loreDataPathspec); cerr == nil {
			hand, moved, places, by := withoutMovedOut(ctx, root, handDeletedRows(ctx, s.repo, root, changed))
			if w := handDeletedWarning(hand); w != "" {
				warn(w)
			}
			if len(moved) > 0 {
				note(movedOutDoctorLine(root, moved, places, by, movedOutTidied(ctx, s.repo, root)))
			}
		}
	}
	if g := s.doctorGuard(ctx, branch); len(g) > 0 {
		// H-18: the leak guard being off is what a person must read
		// first, before rows riding along or fetch times
		base.Warnings = append(g, base.Warnings...)
		if base.Status == opsdoctor.StatusHealthy {
			base.Status = opsdoctor.StatusDegraded
		}
	}
	if out, serr := s.repo.Run(ctx, gitref.Invocation{Args: []string{"rev-parse", "--is-shallow-repository"}}); serr == nil && strings.TrimSpace(string(out)) == "true" {
		// F-7: a shallow clone is the normal CI checkout (GitHub Actions'
		// fetch-depth: 1), not damage: a note, so doctor stays HEALTHY there
		note("shallow clone (a CI checkout's default): landing and merged checks need the default branch's history; fetch it in full (git fetch --unshallow, or fetch-depth: 0 in GitHub Actions) where they must run")
	}
	return base, nil
}

// doctorHooks checks that the ride-along blocks are in the hook folder git
// uses. A read only looks (owner bug 6). `lore fix` / `lore doctor --fix`
// install the missing ones (owner item 37: the fix of this check is a set-up
// step, announced as a fixed line), unless the hook folder is in the work
// tree of a client repo, whose tracked files lore never changes: then the
// warning says so and never points at lore fix. A failed install names its
// error, so the cause is not lost on stderr.
func (s *liveSession) doctorHooks(ctx context.Context, branch string, fix bool, warn, note func(string)) {
	dir, shared, err := s.hooksFolder(ctx)
	if err != nil {
		return
	}
	s.doctorTrackedHooks(ctx, dir, shared, fix, warn, note) // D-732
	missing := missingRideHooks(dir)
	if len(missing) == 0 {
		note("post-commit and pre-push hook blocks installed")
		s.doctorHookBuild(ctx, dir, shared, warn, note)
		return
	}
	what := "git hook block missing in " + strings.Join(missing, ", ") + " (rows cannot ride along on a protected " + branch + ")"
	if s.clientHooksInWorkTree(ctx, dir) {
		warn(what + "; not installed: " + dir + " is in the work tree of a client repo, whose tracked files lore never changes; add the blocks by hand if this repo should carry rows on its pushes")
		return
	}
	if !fix && wire.ProjectFormatOld(s.top) {
		return // fmt1: lore fix refuses in a 0.1.17-format project; doctor names lore migrate run once
	}
	if !fix && s.neverWired(ctx, dir) {
		// M-5: every teammate's fresh clone read DEGRADED, as if broken; a
		// clone lore has not set up yet is a note (the merge driver's is one
		// too), and its first lore write, sync or fix sets it up
		// D-709: a hooks folder committed with the repo takes the flag;
		// a write, sync and plain fix leave it alone there
		if cmd := s.hookBlocksCommand(ctx, dir); cmd == trackedHooksCommand {
			note(what + "; this clone is not set up for lore yet (a fresh clone) and " + dir + " is committed with the repo: `" + cmd + "` installs it (then commit the blocks)")
		} else {
			note(what + "; this clone is not set up for lore yet (a fresh clone): the next lore write here, `lore sync` or `lore fix` installs it")
		}
		return
	}
	if !fix && len(s.guardOff(ctx, dir)) > 0 {
		return // devco:Q-16: the leak-guard warning names these blocks and `lore fix` (doctorGuard)
	}
	// devco D-501: the ride-along blocks went into a hooks folder committed
	// with the repo (core.hooksPath=.githooks) on doctor --fix with no
	// question, past the guard every other hook write has (teamHookWrites).
	// Only `lore fix --tracked-hooks` writes there, and never in a private
	// project (D-500).
	rides := make([]hookWrite, 0, len(missing))
	for _, h := range missing {
		rides = append(rides, hookWrite{name: h, marker: rideHookMarker, lines: rideBlockLines(h, shared, hookPinFor(ctx, s.top, dir, shared))})
	}
	if created, changed := s.teamHookWrites(ctx, dir, rides); len(created)+len(changed) > 0 {
		if !s.repoMayHoldLoreFiles(ctx, s.top) {
			note(what + "; not installed: " + dir + " is committed with the repo and this project is private to this machine (.lore/ is ignored by git), so lore adds no block there")
			return
		}
		if !fix || !trackedHooksYes(ctx) {
			warn(what + "; " + fmt.Sprintf(trackedHooksSkipped, teamHookNames(created, changed), dir))
			return
		}
		s.noteTrackedAsked(created) // D-732: the person's yes; doctor --fix keeps them
	}
	if !fix {
		warn(what + "; run `lore fix` (or `lore sync`) to install it; a read never does")
		return
	}
	for _, h := range missing {
		if rerr := hookRefused(s.top, dir, h); rerr != nil {
			warn(what + "; not installed: " + rerr.Error()) // D-502
			return
		}
		if ierr := ensureHookBlock(dir, h, rideHookMarker, rideBlockLines(h, shared, hookPinFor(ctx, s.top, dir, shared))); ierr != nil {
			warn(what + "; installing it failed: " + ierr.Error())
			return
		}
	}
	// the fixing run's line, which the re-check no longer gives: the
	// doctor lists it as fixed
	warn(what + "; installed now in " + dir)
}

// doctorHookBuild says which lore the clone's hook blocks run (devco P-2,
// D-795). A pin is a warning wherever it came from: every commit runs that
// build, not the lore on PATH; the line names the build, its LORE_HOME and
// the one command that removes it (lore fix run by the lore on PATH writes
// bare blocks). Hooks that call the lore on PATH while another build runs
// doctor are a note naming the opt-in that pins them to this build.
func (s *liveSession) doctorHookBuild(ctx context.Context, dir string, shared bool, warn, note func(string)) {
	if got, pinned := dirHookPin(dir); pinned {
		gone := ""
		if !executableHookFile(filepath.FromSlash(got.prog)) {
			gone = ", which is gone, so they run the first lore on PATH (" + pathLore() + ") instead"
		}
		warn("git hooks in " + dir + " are pinned to " + got.describe() + gone + ": every commit there runs that build, not the lore on PATH; `" + unpinHooksCommand + "` run by the lore on PATH removes the pin")
		return
	}
	if shared || hooksDirInWorkTree(s.top, dir) {
		return
	}
	if r := thisRun(ctx); !runsAsPathLore(r.exe, r.home, r.lookPath) {
		note("git hooks in " + dir + " run the first lore on PATH (" + pathLore() + "), not this build; `doctor --fix --" + pinHooksFlag + "` run with this build pins them to it")
	}
}

// pathLore is the first lore on PATH, for doctor's lines.
func pathLore() string {
	p, err := exec.LookPath(binaryName)
	if err != nil {
		return "none found"
	}
	return p
}

// missingRideHooks are the ride-along hooks (post-commit, pre-push) in
// dir that do not hold lore's block.
func missingRideHooks(dir string) []string {
	var missing []string
	for _, h := range []string{hookPostCommit, hookPrePush} {
		b, rerr := os.ReadFile(filepath.Clean(filepath.Join(dir, h)))
		if rerr != nil || !strings.Contains(string(b), rideHookMarker) {
			missing = append(missing, h)
		}
	}
	return missing
}

// neverWired reports whether lore never set up git in this clone: no
// merge.lore.driver in its config and no lore block (gitBlockMarker, the
// ride-along blocks included) in any hook of dir. A fresh clone is like
// that until its first lore write; a clone whose blocks were removed after
// lore wired it keeps its driver config and is not. The commit-msg block
// `lore org link` puts into a client repo (clientguard.go, with
// lore.clientrepo set) is not a set-up of the clone: the first lore init
// there said "leak guard off … restored now (commits made meanwhile were
// not checked)" for hooks lore had never installed (devco:N-10). Every
// hook the guard installs counts (commit-msg and pre-push since D-730):
// once the first link installed the guard (D-733), init named pre-push
// as lore's wiring and said the guard was off.
func (s *liveSession) neverWired(ctx context.Context, dir string) bool {
	if out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--get", "merge." + mergeDriverLore + ".driver"}}); err == nil && strings.TrimSpace(string(out)) != "" {
		return false
	}
	onlyGuard := false
	if out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--get", wire.ClientRepoGitKey}}); err == nil && strings.TrimSpace(string(out)) == "true" {
		onlyGuard = true // the link's commit guard alone is no wiring
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return true // no hook folder yet: nothing was ever installed
	}
	for _, e := range ents {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".sample") || (onlyGuard && slices.Contains(clientGuardHookNames, e.Name())) {
			continue
		}
		if b, rerr := os.ReadFile(filepath.Clean(filepath.Join(dir, e.Name()))); rerr == nil && strings.Contains(string(b), gitBlockMarker) {
			return false
		}
	}
	return true
}

// clientHooksInWorkTree reports whether the repo is marked a client repo
// (git config lore.clientrepo, wire/clientmark.go) and its hook folder is
// inside the work tree (a core.hooksPath into a tracked folder), where
// installing a block would change a file of theirs.
func (s *liveSession) clientHooksInWorkTree(ctx context.Context, dir string) bool {
	out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--get", wire.ClientRepoGitKey}})
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return false
	}
	return s.hooksInWorkTree(dir)
}

// doctorGuard is the leak-guard warnings of doctor (H-18): lore's
// commit-msg, pre-commit or pre-push block missing in a clone lore wired
// before, with `lore fix`, then what a scan of the commits no remote has
// found. Nil when the guard is in place, in a fresh clone (the set-up
// note covers it), in a client repo whose hooks are tracked files lore
// never changes (doctorHooks says so), and on the 0.1.17 format.
func (s *liveSession) doctorGuard(ctx context.Context, branch string) []string {
	dir, _, err := s.hooksFolder(ctx)
	if err != nil {
		return nil
	}
	missing := s.guardOff(ctx, dir)
	if len(missing) == 0 {
		return nil
	}
	line := s.guardOffText(ctx, dir, missing)
	// devco:D-326: doctorHooks leaves the missing ride-along blocks to this
	// line (Q-16, one line per cause), so it names the ones that are no
	// guard hook (post-commit) too; they were left unreported.
	var rideOnly []string
	for _, h := range missingRideHooks(dir) {
		if !slices.Contains(missing, h) {
			rideOnly = append(rideOnly, h)
		}
	}
	if len(rideOnly) > 0 {
		line += "; the " + strings.Join(rideOnly, ", ") + " hook block is missing too, so rows cannot ride along on a protected " + branch
	}
	out := []string{liveDoctorPrefix + line + s.guardNextStep(ctx)}
	if found := s.unguardedLeaks(ctx); found != "" {
		out = append(out, liveDoctorPrefix+found)
	}
	return out
}
