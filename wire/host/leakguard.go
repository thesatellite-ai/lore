package host

// leakguard.go — the leak guard of a clone (H-18, H-19): lore's blocks in
// the commit-msg, pre-commit and pre-push hooks of the folder git runs
// hooks from. They go missing without lore knowing: removed by hand, or a
// hook manager (husky's core.hooksPath, the pre-commit framework's script)
// taking the hooks over. Then a commit holding a secret goes through with
// no word, so:
//
//	lore doctor ─▶ blocks missing in a clone lore wired before? ─▶ the
//	   first warning: what is not checked any more and `lore fix`
//	next lore command (read or write) ─▶ same look ─▶ one line, then a
//	   scan of the commits no remote has (the pre-push check's scan):
//	   a secret in one of them is named before it is pushed
//
// A hooks folder inside the work tree (husky's .husky) is committed with
// the repo: a write never creates a new hook file there (a new file
// reaches every teammate); `lore fix`, which asks first, does and says so.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/machineguard"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/fspath"
	"github.com/thesatellite-ai/lore/wire"
)

// guardHooks are the hooks whose lore block checks a commit or a push, and
// what goes unchecked without it, in the order the lines name them.
var guardHooks = []struct{ hook, unchecked string }{
	{hookCommitMsg, "commits are not checked for secrets"},
	{hookPrePush, "pushes are not checked for secrets"},
	{hookPreCommit, "broken lore row files are not refused on commit"},
}

// guardMarkers is the marker each guard hook's block carries: the project
// blocks start with gitBlockMarker (a sub-folder project adds ":<rel>"),
// the pre-push block is the repo-wide ride block.
var guardMarkers = map[string]string{
	hookCommitMsg: gitBlockMarker,
	hookPreCommit: gitBlockMarker,
	hookPrePush:   rideHookMarker,
}

// missingGuardHooks lists the guard hooks of dir that would not run lore's
// block: no file, no block, or a file git cannot run (not executable).
func missingGuardHooks(dir string) []string {
	var out []string
	for _, g := range guardHooks {
		p := filepath.Join(dir, g.hook)
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm()&rideExecBits == 0 {
			out = append(out, g.hook)
			continue
		}
		b, err := os.ReadFile(filepath.Clean(p))
		if err != nil || !strings.Contains(string(b), guardMarkers[g.hook]) {
			out = append(out, g.hook)
		}
	}
	return out
}

// guardOffText is the sentence for missing guard hooks of dir: which
// blocks are gone, where (with core.hooksPath when a setting moved the
// folder) and what goes unchecked.
func (s *liveSession) guardOffText(ctx context.Context, dir string, missing []string) string {
	gone := map[string]bool{}
	for _, m := range missing {
		gone[m] = true
	}
	var what []string
	for _, g := range guardHooks {
		if gone[g.hook] {
			what = append(what, g.unchecked)
		}
	}
	where := dir
	if out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--get", "core.hooksPath"}}); err == nil && strings.TrimSpace(string(out)) != "" && !s.machineGuarded(string(out)) {
		where += " (core.hooksPath=" + strings.TrimSpace(string(out)) + ")"
	}
	head := "leak guard off in this clone"
	if !gone[hookCommitMsg] && !gone[hookPrePush] {
		head = "lore's commit check is off in this clone"
	}
	return head + ": lore's hook blocks are missing in " + where + " (" + strings.Join(missing, ", ") + "), so " + strings.Join(what, " and ")
}

// machineGuarded reports whether hooksPath (git's core.hooksPath text)
// is the machine guard's folder (devco H-119): no hook manager owns it,
// and lore's blocks live where its dispatchers chain (hooksFolder).
func (s *liveSession) machineGuarded(hooksPath string) bool {
	_, ok := machineguard.Chained(strings.TrimSpace(hooksPath), s.h.cfg.Home)
	return ok && s.h.cfg.Home != ""
}

// guardNextStep is the one next step of every leak-guard-off line (doctor
// and a read alike, devco:Q-16): `lore fix`, and when a hook manager moved
// the hooks folder (core.hooksPath: husky, a shared hooks folder), that it
// must run again after the manager reinstalls its hooks, since a reinstall
// rewrites the folder without lore's blocks.
//
// A hooks folder committed with the repo (D-501) takes the explicit yes:
// plain `lore fix` leaves it alone, so the step is `lore fix
// --tracked-hooks` (with the local way in trackedHooksSkipped).
func (s *liveSession) guardNextStep(ctx context.Context) string {
	dir, _, err := s.hooksFolder(ctx)
	if err != nil {
		return "; run `lore fix` to restore them"
	}
	cmd := s.hookBlocksCommand(ctx, dir)
	step := "; run `" + cmd + "` to restore them"
	if cmd == trackedHooksCommand {
		step += " (" + dir + " is committed with the repo: commit the blocks after; to keep them on this machine only, copy that folder's hooks into .git/hooks, run `git config --local core.hooksPath .git/hooks`, then `lore fix`)"
	}
	if out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--get", "core.hooksPath"}}); err == nil && strings.TrimSpace(string(out)) != "" && !s.machineGuarded(string(out)) {
		// D-709: a tracked folder needs the flag again after a reinstall
		step += " (core.hooksPath belongs to a hook manager: run `" + cmd + "` again after it reinstalls its hooks)"
	}
	return step
}

// hookBlocksCommand is the one answer every line gives to "which command
// puts lore's hook blocks into dir" (devco D-709): `lore fix` for a hooks
// folder lore may write, `lore fix --tracked-hooks` for one committed with
// the repo, where `lore sync`, a write, init, doctor --fix and plain
// `lore fix` all leave the blocks out (D-501). A line that named one of
// those there sent the person round a loop: sync refused, the pre-commit
// named sync again. Every hint about missing or stale hook blocks asks
// this function, so the command printed is one that works where printed.
func (s *liveSession) hookBlocksCommand(ctx context.Context, dir string) string {
	if s.trackedHooksFolder(ctx, dir) {
		return trackedHooksCommand
	}
	return "lore fix"
}

// guardOff lists the missing guard hooks of dir when doctor's leak-guard
// warning reports them (nil otherwise): a clone lore wired before, not a
// client repo's tracked hooks folder, not the 0.1.17 format. doctorHooks
// asks it so the same missing blocks get one warning, not two.
func (s *liveSession) guardOff(ctx context.Context, dir string) []string {
	if wire.ProjectFormatOld(s.top) {
		return nil
	}
	missing := missingGuardHooks(dir)
	if len(missing) == 0 || s.neverWired(ctx, dir) || s.clientHooksInWorkTree(ctx, dir) || s.privateTrackedHooks(ctx, dir) {
		return nil
	}
	return missing
}

// hooksInWorkTree reports whether dir is inside the work tree and outside
// the git folder: a hooks folder committed with the repo (husky's .husky).
func (s *liveSession) hooksInWorkTree(dir string) bool {
	rel, inside := fspath.Rel(s.top, dir)
	if !inside {
		return false
	}
	first := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
	return first != ".git"
}

// trackedHooksFolder reports whether dir is a hooks folder in the work
// tree that the repo commits (git tracks a file in it): only `lore fix
// --tracked-hooks` writes there (D-501).
func (s *liveSession) trackedHooksFolder(ctx context.Context, dir string) bool {
	if !s.hooksInWorkTree(dir) {
		return false
	}
	out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"ls-files", "--", dir}})
	return err == nil && strings.TrimSpace(string(out)) != ""
}

// privateTrackedHooks reports whether dir is a tracked hooks folder of a
// private project (.lore/ ignored by git, D-500): lore never puts its
// blocks there, so their absence is no leak-guard warning.
func (s *liveSession) privateTrackedHooks(ctx context.Context, dir string) bool {
	return s.trackedHooksFolder(ctx, dir) && !s.repoMayHoldLoreFiles(ctx, s.top)
}

// hookWrite is one lore block a command would put into a hook file.
type hookWrite struct {
	name, marker string
	lines        []string
}

// teamHookWrites splits writes into the hook files of dir that are the
// team's (H-19, stories H-1): dir is a hooks folder in the work tree that
// the repo commits (git tracks a file in it), and writing lore's block
// would create a file there git would not ignore (created) or change the
// bytes of one already there (changed). Either reaches every teammate
// with the next commit, so only an install step that asked first writes
// them. A folder git ignores (husky 9's .husky/_), one holding no tracked
// file (a person's own, not shared), or a file whose block is already
// current lists nothing.
func (s *liveSession) teamHookWrites(ctx context.Context, dir string, writes []hookWrite) (created, changed []string) {
	if !s.trackedHooksFolder(ctx, dir) {
		return nil, nil // not in the work tree, or nothing of it committed: not the team's
	}
	for _, w := range writes {
		p := filepath.Join(dir, w.name)
		cur, err := os.ReadFile(filepath.Clean(p))
		exists := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			continue // unreadable: ensureHookBlock reports it
		}
		if exists && hookBlockNext(string(cur), w.marker, w.lines) == string(cur) && hookFileRuns(p) {
			// lore's block is there as it would write it. A file git holds
			// without the exec bit counts as changed (D-732): ensureHookBlock
			// would chmod it, and git tracks that bit, so a teammate's clone
			// showed the committed post-checkout, post-merge and post-rewrite
			// modified after a plain lore sync.
			continue
		}
		if _, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"check-ignore", "-q", "--no-index", "--", p}}); err == nil {
			continue // ignored: never part of the tree
		}
		if exists {
			changed = append(changed, w.name)
		} else {
			created = append(created, w.name)
		}
	}
	sort.Strings(created)
	sort.Strings(changed)
	return created, changed
}

// teamHookNames joins what teamHookWrites found for the notices: "create
// a, b" and/or "add its block to c".
func teamHookNames(created, changed []string) string {
	var parts []string
	if len(created) > 0 {
		parts = append(parts, "create "+strings.Join(created, ", "))
	}
	if len(changed) > 0 {
		parts = append(parts, "add its block to "+strings.Join(changed, ", "))
	}
	return strings.Join(parts, " or ")
}

// trackedHooksSkipped is a command's line when it left hook files of a
// tracked hooks folder alone (H-19, stories H-1, devco D-501: init and
// doctor --fix too): "%s" is teamHookNames, then the folder. It names the
// explicit yes (`lore fix --tracked-hooks`) and the local way: hooks in
// .git/hooks are never committed.
const trackedHooksSkipped = "lore did not %s in %s: that folder is in the work tree and committed with the repo, so a new or changed file there reaches every teammate; to add lore's blocks there run `lore fix --tracked-hooks` (then commit them); to keep them on this machine only, copy the folder's hooks into .git/hooks, run `git config --local core.hooksPath .git/hooks`, then `lore fix`; or add lore's lines to your own hook files"

// fixTrackedHooksFlag is lore fix's flag giving the explicit yes to write
// lore's hook blocks into a hooks folder committed with the repo (D-501).
const fixTrackedHooksFlag = "tracked-hooks"

// trackedHooksCommand is the command giving that yes, as hints print it.
const trackedHooksCommand = "lore fix --" + fixTrackedHooksFlag

// trackedHooksKey marks a context whose run said yes to tracked hooks.
type trackedHooksKey struct{}

// withTrackedHooksYes marks ctx: this run (`lore fix --tracked-hooks`)
// may write lore's blocks into a tracked hooks folder (D-501).
func withTrackedHooksYes(ctx context.Context) context.Context {
	return context.WithValue(ctx, trackedHooksKey{}, true)
}

// trackedHooksYes reports whether ctx carries that yes.
func trackedHooksYes(ctx context.Context) bool {
	v, ok := ctx.Value(trackedHooksKey{}).(bool)
	return ok && v
}

// trackedHooksCreated follows the set-up line of `lore fix` when it
// created or changed files in a tracked hooks folder (H-19).
const trackedHooksCreated = "; new or changed files in %s, a folder committed with the repo: %s (commit them to share lore's checks with the team, they run lore only where it is installed; or undo them to keep them out)"

// trackedNoticeSuffix keys the read-notice memory of trackedHooksSkipped.
const trackedNoticeSuffix = ".tracked"

// guardNoticeSuffix keys the read-notice memory of the leak-guard line.
const guardNoticeSuffix = ".guard"

// maxUnguardedCommits caps the commits the guard-off scan reads: past it,
// the line says the pre-push check covers them once restored.
const maxUnguardedCommits = 200

// sayGuardOff prints, once per state of the wired files and HEAD, the
// leak-guard line for missing (fixed: the blocks are back now) and the
// result of a secret scan of the commits no remote has: a commit made
// while the guard was off is named before it is pushed.
func (s *liveSession) sayGuardOff(ctx context.Context, dir string, missing []string, fixed bool, fp, readKey string) {
	if r := runFrom(ctx); r != nil && r.doctor && !fixed {
		return // doctor lists it first in its report (doctorGuard)
	}
	key := fp + "@" + s.headOID(ctx)
	if fixed {
		key += "+restored" // "restored now" is news even right after a read said "off"
	}
	if wire.ReadNoticeSaid(s.h.cfg.Home, readKey+guardNoticeSuffix, key) {
		return
	}
	line := s.guardOffText(ctx, dir, missing)
	if fixed {
		line += "; restored now (commits made meanwhile were not checked)"
	} else {
		line += s.guardNextStep(ctx)
	}
	s.cmdNotice(ctx, line)
	if found := s.unguardedLeaks(ctx); found != "" {
		s.cmdNotice(ctx, found)
	}
	wire.MarkReadNotice(ctx, s.h.cfg.Home, readKey+guardNoticeSuffix, key)
}

// unguardedLeaks scans the commits of HEAD that no remote-tracking ref
// has, as the pre-push check would, and returns the warning naming what
// it found ("" when clean, nothing to scan, or no check is wired).
func (s *liveSession) unguardedLeaks(ctx context.Context) string {
	if s.h.cfg.LeakCheck == nil {
		return ""
	}
	head := s.headOID(ctx)
	if head == "" {
		return ""
	}
	remote := ""
	if s.ref != nil {
		remote = s.ref.RemoteName
	}
	out, err := s.repo.Run(ctx, gitref.Invocation{Args: append([]string{"rev-list", "--count", head}, notOnRemote(ctx, s.repo, remote)...)})
	if err != nil {
		return ""
	}
	n := strings.TrimSpace(string(out))
	if n == "0" {
		return ""
	}
	c, aerr := strconv.Atoi(n)
	if aerr != nil {
		return ""
	}
	if c > maxUnguardedCommits {
		cmd := "lore fix"
		if dir, _, herr := s.hooksFolder(ctx); herr == nil {
			cmd = s.hookBlocksCommand(ctx, dir) // D-709
		}
		return n + " commit(s) here are on no remote and were not scanned now; once `" + cmd + "` restores the pre-push block, `git push` checks them"
	}
	updates := []pushUpdate{{localRef: "HEAD", localSHA: head, remoteRef: "HEAD", remoteSHA: strings.Repeat("0", len(head))}}
	sets, err := pushDocs(ctx, s.repo, remote, updates)
	if err != nil || len(sets) == 0 {
		return ""
	}
	cerr := checkPushDocs(wire.WithPushBases(ctx, pushBases(ctx, s.repo, remote, updates)), s.h.cfg.LeakCheck, sets, pushAddedLines(ctx, s.repo, remote, updates), pushKnown(ctx, s.repo, remote, updates))
	if cerr == nil {
		return ""
	}
	msg := cerr.Error()
	var e *errs.Error
	if errors.As(cerr, &e) {
		msg = e.Message
	}
	// the refusal's own first line speaks of a push; its finding lines
	// (path:line, rule, the `not a secret?` command) are kept
	if _, rest, ok := strings.Cut(msg, "\n"); ok {
		msg = rest
	}
	return "found what looks like a secret in the " + n + " commit(s) here that no remote has yet; rewrite the commit before you push (git commit --amend, or git rebase --interactive): `git push` refuses it once lore's pre-push block is in place:\n" + msg
}

// headOID is the commit HEAD names ("" before the first commit or on any
// git error). gitref's ResolveRef takes full ref names only.
func (s *liveSession) headOID(ctx context.Context) string {
	out, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"rev-parse", "--verify", "-q", "HEAD^{commit}"}})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// hookFileRuns reports whether the hook file at p has an exec bit, the
// one thing besides its bytes that ensureHookBlock changes and git tracks
// (100644 vs 100755): teamHookWrites lists a file without it as changed.
// An unreadable file reads as running: ensureHookBlock reports it.
func hookFileRuns(p string) bool {
	info, err := os.Stat(filepath.Clean(p))
	return err != nil || info.Mode().Perm()&rideExecBits != 0
}
