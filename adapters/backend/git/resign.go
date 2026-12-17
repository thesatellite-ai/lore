package git

// resign.go — `lore store compact --agent-commits` (devco:D-1092, hunt
// H-356): re-sign the commits older lore versions signed as an agent
// ("<person> via <tool>" <agent.auto/<tool>/<hex>@lore.invalid>, or a
// Lore-Agent trailer) as their person, through the same verified epoch
// path a compaction takes, so every clone adopts the new history on its
// next sync instead of a hand-run filter-repo and force-push:
//
//	old history (tip h) ─▶ every commit re-made, trees and parents as
//	                       they are, an agent signature replaced
//	                       (resignMeta), Lore-Agent trailers dropped
//	                    ─▶ epoch commit (Checkpoint kind resign)
//	                    ─▶ publishRewrite: archive h, force-push, layers
//	                       and signals/live refs moved and re-signed
//	clone sync          ─▶ verifyEpoch: re-does the same rewrite from its
//	                       own copy of h; equal ─▶ adopts (adoptEpoch)
//
// The rewrite is a pure function of the old history, so a clone can
// reproduce it bit for bit: the person's e-mail is the newest e-mail the
// same name signed a person's commit with in that history, else lore's
// own (DefaultAuthor's), never a made-up one.

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/gitcommit"
	"github.com/thesatellite-ai/lore/model/errs"
)

// CheckpointResign is the Checkpoint.Kind of an agent-commit re-signing.
const CheckpointResign = "resign"

// BackupRefNS is where lore keeps local backups of a history it replaced
// (a compaction's, a re-signing's, an adopted epoch's old tip). They are
// never pushed, so the agent_commits count leaves them out: the backup of
// a re-signed history still names the agent by design.
const BackupRefNS = backupRefNS

// resignSubject starts a re-signing's epoch commit.
const resignSubject = "lore: sign the agent commits of the store history as their people (epoch "

// RefCount is one ref of the clone as a re-signing sees it: how many
// commits it reaches, how many of them name an agent, and how many a
// re-signing re-makes (an agent's commit and every commit after one get
// new ids).
type RefCount struct {
	Ref     string
	Commits int
	Agent   int
	Changed int
	// Example names the newest agent commit the ref reaches: its agent's
	// "name <email>" or its Lore-Agent line ("" when Agent is 0), for a
	// finding that shows what it counted.
	Example string
}

// ResignRequest asks for the agent-signed commits of the store history to
// be re-signed as their people.
type ResignRequest struct {
	// DryRun only counts.
	DryRun bool
	// Squash folds unpushed local commits into one before the rewrite
	// pushes them (batch and manual modes).
	Squash bool
}

// ResignResult is what ResignAgentCommits did (or would do).
type ResignResult struct {
	CompactResult
	// Refs is every ref of the clone the re-signing covers (the store
	// branch, every refs/lore/ ref but backups, and the fetched copies of
	// the remote's refs/lore/ refs), counted before the run; After is the
	// same refs counted after a real run (a ref that is gone is left out).
	Refs  []RefCount
	After []RefCount
	// Commits is how many commits of the store branch the rewrite re-made
	// (every commit from the first agent-signed one on gets a new id).
	Commits int
	// Restored is the layer refs (refs/lore/…) an earlier re-signing
	// (v0.1.93, devco:D-1098) moved to refs/lore-archive/refs-epoch-N/
	// that this run brings back as live layers on the current history (a
	// dry run: would bring back).
	Restored []string
}

// remetaKey carries the commit-metadata rewrite of a re-signing through
// the shared rewrite helpers (writeKept): the layers and lore refs a
// rewrite moves are re-made with the same rule as the branch.
type remetaKey struct{}

// withRemeta is ctx with f applied to every commit writeKept re-makes.
func withRemeta(ctx context.Context, f func(commitMeta) commitMeta) context.Context {
	return context.WithValue(ctx, remetaKey{}, f)
}

// remetaOf is the rewrite withRemeta set, nil when none.
func remetaOf(ctx context.Context) func(commitMeta) commitMeta {
	f, _ := ctx.Value(remetaKey{}).(func(commitMeta) commitMeta)
	return f
}

// ResignAgentCommits re-signs every agent-signed commit of the store
// history as its person (a new epoch every clone verifies and adopts), or
// with DryRun lists the refs and counts it would change. Like Compact it
// needs the remote: everything local is pushed first, and the branch
// moves only after the remote took the rewrite.
func (b *Backend) ResignAgentCommits(ctx context.Context, req ResignRequest) (ResignResult, error) {
	if err := b.usable(ctx); err != nil {
		return ResignResult{}, err
	}
	if b.mode == modeRepo {
		return ResignResult{}, errs.New(errs.Refused, "git: lore never rewrites a code repository's history")
	}
	if err := b.refusePersonGitOp(ctx, b.work); err != nil {
		return ResignResult{}, err
	}
	if !req.DryRun {
		if err := b.compactSync(ctx, req.Squash); err != nil {
			return ResignResult{}, err
		}
	} else {
		_, _ = b.syncClone(ctx, SyncOptions{NoPush: true})
	}
	lock, err := b.root.Lock(ctx)
	if err != nil {
		return ResignResult{}, err
	}
	res, err := b.resignLocked(ctx, req)
	return res, releaseKeep(err, lock)
}

// resignLocked is ResignAgentCommits under the store lock.
func (b *Backend) resignLocked(ctx context.Context, req ResignRequest) (ResignResult, error) {
	h, err := b.head(ctx)
	if err != nil {
		return ResignResult{}, err
	}
	remote, err := b.resolve(ctx, b.work, trackingRefNS+b.branch)
	if err != nil {
		return ResignResult{}, err
	}
	// the remote's lore refs (other people's layers, signals) first, so
	// the plan counts every ref the real run rewrites (a fetch, never a push)
	b.fetchLoreRefs(ctx)
	var res ResignResult
	if h != "" && remote != "" {
		// layers an earlier re-signing archived come back first, so the
		// counts and the rewrite below cover them (devco:D-1098)
		if res.Restored, err = b.restoreArchivedLayers(ctx, h, req.DryRun); err != nil {
			return ResignResult{}, err
		}
	}
	if res.Refs, err = b.scanRefs(ctx, b.resignRefNames(ctx)); err != nil {
		return ResignResult{}, err
	}
	agent := 0
	for _, r := range res.Refs {
		agent += r.Agent
	}
	if h == "" || remote == "" || agent == 0 {
		res.Nothing = len(res.Restored) == 0
		res.FromEpoch = b.epochAt(ctx, h)
		res.ToEpoch = res.FromEpoch
		return res, nil
	}
	if !req.DryRun && h != remote {
		return ResignResult{}, errs.New(errs.Contended, "a write landed in this clone while the re-signing prepared; nothing was changed").
			WithHint("run it again")
	}
	res.FromEpoch = b.epochAt(ctx, h)
	res.ToEpoch = res.FromEpoch + 1
	res.Archive = archiveRef(res.FromEpoch)
	all, err := b.countRows(ctx, "", h)
	if err != nil {
		return ResignResult{}, err
	}
	for _, n := range all {
		res.Rows += n
	}
	if req.DryRun {
		// a re-signing re-makes every commit of h's history: the plan is
		// the real run's own layer decision on that map
		err := b.planRewrite(ctx, &res.CompactResult, h, func(string) bool { return true })
		return res, err
	}
	if _, _, err := b.compactorCheck(ctx, h); err != nil {
		return ResignResult{}, err
	}
	f, err := b.resigner(ctx, h)
	if err != nil {
		return ResignResult{}, err
	}
	ctx = withRemeta(ctx, f)
	newTip, idMap, err := b.resignAll(ctx, h)
	if err != nil {
		return ResignResult{}, err
	}
	for old, n := range idMap {
		if old != n {
			res.Commits++
		}
	}
	m, err := b.markerAt(ctx, h)
	if err != nil {
		return ResignResult{}, err
	}
	m.Epoch = res.ToEpoch
	cp := Checkpoint{V: checkpointVersion, Kind: CheckpointResign, FromEpoch: res.FromEpoch, ToEpoch: res.ToEpoch, OldTip: h,
		Archive: res.Archive, ArchiveURL: m.ArchiveURL}
	tip, err := b.epochCommitV2(ctx, newTip, m, cp)
	if err != nil {
		return ResignResult{}, err
	}
	root := ""
	if roots, rerr := b.lines(ctx, "find the root", "rev-list", "--max-parents=0", newTip); rerr == nil && len(roots) == 1 {
		root = roots[0]
	}
	cres, err := b.publishRewrite(ctx, res.CompactResult, h, remote, tip, root, idMap)
	if err != nil {
		return ResignResult{}, err
	}
	res.CompactResult = cres
	// every lore ref publishRewrite did not move (a history of its own:
	// signals, live, a layer it could not place) that still names an
	// agent is re-signed with the same rule and pushed with a lease
	if note := b.resignLeftRefs(ctx, h, idMap, true, res.FromEpoch); note != "" {
		res.LayerNote = strings.TrimPrefix(res.LayerNote+"; "+note, "; ")
	}
	// no carryReplay (devco:D-1114, bug hunt H-378): the old replay judged
	// each agent commit by its agent signature, and a re-signing changes
	// exactly that author, so its verdicts do not carry over. Every commit
	// is kept, so the next read replays the re-signed history in full and
	// reaches what a fresh clone reaches (resignNoCarry).
	names := make([]string, 0, len(res.Refs))
	for _, r := range res.Refs {
		names = append(names, r.Ref)
	}
	res.After, _ = b.scanRefs(ctx, names)
	return res, nil
}

// archivedLayer is one layer ref a re-signing moved to the archive.
type archivedLayer struct {
	archive, live, tip string
	cp                 Checkpoint
}

// archivedLayers lists the remote's layer refs under
// refs/lore-archive/refs-epoch-N/ whose epoch N a re-signing on h's
// first-parent line ended and whose live name (refs/lore/…) the remote
// does not hold: what v0.1.93's `--agent-commits` archived though a
// re-signing re-makes every commit, so every such layer can come back
// (devco:D-1098). A compaction's archived trashed layers stay archived.
// Offline it lists none.
func (b *Backend) archivedLayers(ctx context.Context, h string) ([]archivedLayer, error) {
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"ls-remote", "--", RemoteName}})
	if err != nil {
		return nil, nil // offline: nothing to restore now; the next run does it
	}
	remote := map[string]string{}
	for l := range strings.SplitSeq(trimmed(out), "\n") {
		if tip, ref, ok := strings.Cut(l, "\t"); ok {
			remote[ref] = tip
		}
	}
	ids, err := b.lines(ctx, "find the re-signing checkpoints", "log", "--first-parent", "--format=%H", "--grep=^"+TrailerCheckpoint+": ", h)
	if err != nil {
		return nil, err
	}
	resigned := map[int]Checkpoint{}
	for _, id := range ids {
		m, err := b.metaOf(ctx, id)
		if err != nil {
			return nil, err
		}
		if cp, ok := parseCheckpoint(m.msg); ok && cp.Kind == CheckpointResign {
			resigned[cp.FromEpoch] = cp
		}
	}
	var res []archivedLayer
	for _, ref := range slices.Sorted(maps.Keys(remote)) {
		rest, ok := strings.CutPrefix(ref, archivedRefPrefix)
		if !ok {
			continue
		}
		n, name, ok := strings.Cut(rest, "/")
		epoch, err := strconv.Atoi(n)
		if !ok || err != nil || !(strings.HasPrefix(name, "layer/") || strings.HasPrefix(name, "layer-trash/")) {
			continue
		}
		cp, ok := resigned[epoch]
		live := "refs/lore/" + name
		if _, held := remote[live]; !ok || held {
			continue
		}
		res = append(res, archivedLayer{archive: ref, live: live, tip: remote[ref], cp: cp})
	}
	return res, nil
}

// restoreArchivedLayers brings back every layer archivedLayers lists: its
// old tip re-made on the re-signed history (the epoch's own map, which
// verifyResign rebuilds bit for bit from the archived old history),
// re-signed with the same rule, pushed to its live name in one atomic
// push that also deletes only the archive refs it restored. A dry run
// only names them. It returns the live names (sorted).
func (b *Backend) restoreArchivedLayers(ctx context.Context, h string, dry bool) ([]string, error) {
	list, err := b.archivedLayers(ctx, h)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	if dry {
		var names []string
		for _, a := range list {
			names = append(names, a.live)
		}
		return names, nil
	}
	fetch := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--", RemoteName}
	for _, a := range list {
		fetch = append(fetch, "+"+a.archive+":"+a.archive)
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: fetch}); err != nil {
		return nil, errs.Wrap(errs.Internal, "git: fetch the archived layers", err)
	}
	type epochMap struct {
		ctx   context.Context
		idMap map[string]string
		ok    bool
	}
	epochs := map[int]epochMap{}
	args := []string{"push", "--porcelain", "--no-verify", "--atomic"}
	var refspecs, names []string
	made := map[string]string{}
	for _, a := range list {
		em, seen := epochs[a.cp.FromEpoch]
		if !seen {
			em = epochMap{}
			if b.haveOrFetch(ctx, a.cp.OldTip, a.cp) {
				f, err := b.resigner(ctx, a.cp.OldTip)
				if err != nil {
					return nil, err
				}
				em.ctx = withRemeta(ctx, f)
				tip, idMap, err := b.resignAll(em.ctx, a.cp.OldTip)
				if err != nil {
					return nil, err
				}
				// a later rewrite replaced that history again: not placeable
				em.idMap, em.ok = idMap, false
				if anc, _ := b.isAncestor(ctx, tip, h); anc {
					em.ok = true
				}
			}
			epochs[a.cp.FromEpoch] = em
		}
		if !em.ok {
			continue
		}
		n, move, err := b.remakeLayer(em.ctx, a.tip, a.cp.OldTip, em.idMap)
		if err != nil {
			return nil, err
		}
		if move != layerMoves {
			continue
		}
		args = append(args, "--force-with-lease="+a.live+":")
		refspecs = append(refspecs, n+":"+a.live, ":"+a.archive)
		names = append(names, a.live)
		made[a.live] = n
	}
	if len(refspecs) == 0 {
		return nil, nil
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: append(append(args, "--", RemoteName), refspecs...)}); err != nil {
		return nil, errs.Wrap(errs.Contended, "git: push the restored layers", err)
	}
	for _, a := range list {
		if n, ok := made[a.live]; ok {
			_, _ = b.git.run(ctx, call{dir: b.work, args: []string{"update-ref", trackingOfLore(a.live), n}})
			_, _ = b.git.run(ctx, call{dir: b.work, args: []string{"update-ref", "-d", a.archive}})
		}
	}
	slices.Sort(names)
	return names, nil
}

// fetchLoreRefs fetches the remote's refs/lore/* refs into the clone's
// copies of them (best effort: offline, the clone's copies are counted).
func (b *Backend) fetchLoreRefs(ctx context.Context) {
	_, _ = b.git.run(ctx, call{dir: b.work, args: []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--", RemoteName, "+refs/lore/*:" + loreTrackingNS + "*"}})
}

// resignRefNames are the refs a re-signing covers: the store branch, every
// refs/lore/ ref but lore's local backups, and the fetched copies of the
// remote's refs/lore/ refs.
func (b *Backend) resignRefNames(ctx context.Context) []string {
	out := []string{"refs/heads/" + b.branch}
	listed, _ := b.lines(ctx, "list the lore refs", "for-each-ref", "--format=%(refname)", "refs/lore/", loreTrackingNS)
	for _, ref := range listed {
		if !strings.HasPrefix(ref, BackupRefNS) {
			out = append(out, ref)
		}
	}
	return out
}

// AgentRefs lists the clone's branches and lore refs (not lore's local
// backups) whose commits name an agent (an agent's author or committer,
// or a Lore-Agent trailer), as lore doctor's agent_commits check counts
// them: one pass over the history, however many refs share it.
func (b *Backend) AgentRefs(ctx context.Context) ([]RefCount, error) {
	refs, _, err := b.agentRefsIn(ctx, "refs/heads", "refs/lore")
	return refs, err
}

// AgentRefsAt is AgentRefs for the git directory dir, read without opening
// it as a store, over the refs under namespaces (lore's local backups left
// out), and how many distinct commits those refs reach that name an agent
// (refs share history: the per-ref counts add one commit once per ref). Why: lore doctor reads the code repo's refs/lore and, with --all,
// every store clone on the machine, also the ones no store of the repo it
// runs in opens; read ref by ref, a store of a few hundred lore refs over
// ten thousand commits took one git log per ref (devco:D-1103). A git that
// is missing is E_GIT_MISSING; a history git cannot read, E_INTERNAL.
func AgentRefsAt(ctx context.Context, dir string, namespaces ...string) ([]RefCount, int, error) {
	bin, err := lookGit(DefaultBinary)
	if err != nil {
		return nil, 0, err
	}
	b := &Backend{git: runner{bin: bin}, work: dir, mode: modeClone}
	return b.agentRefsIn(ctx, namespaces...)
}

// agentRefsIn is AgentRefsAt in the clone: the refs and their tips come
// from one for-each-ref, the counts from one git log. The format keeps to
// the atoms gitfast answers in-process (objectname, objecttype, refname),
// so listing starts no git; a ref naming an annotated tag (never one lore
// writes) is peeled to its commit with a rev-parse of its own.
func (b *Backend) agentRefsIn(ctx context.Context, namespaces ...string) ([]RefCount, int, error) {
	names, tips, err := b.agentRefTips(ctx, namespaces...)
	if err != nil {
		return nil, 0, err
	}
	counts, distinct, err := b.scanTips(ctx, names, tips)
	if err != nil {
		return nil, 0, err
	}
	var out []RefCount
	for _, c := range counts {
		if c.Agent > 0 {
			out = append(out, c)
		}
	}
	return out, distinct, nil
}

// agentRefTips is the refs under namespaces (lore's local backups left
// out) in for-each-ref order and each one's commit, from one for-each-ref
// (agentRefsIn, AgentRefsKept).
func (b *Backend) agentRefTips(ctx context.Context, namespaces ...string) ([]string, map[string]string, error) {
	listed, err := b.lines(ctx, "list the refs", append([]string{"for-each-ref", "--format=%(objectname) %(objecttype) %(refname)"}, namespaces...)...)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	tips := map[string]string{}
	for _, l := range listed {
		f := strings.SplitN(l, " ", 3)
		if len(f) != 3 || strings.HasPrefix(f[2], BackupRefNS) {
			continue
		}
		id, ref := f[0], f[2]
		if f[1] != "commit" {
			if id, err = b.resolve(ctx, b.work, ref); err != nil || id == "" {
				continue // not a commit (a tag of a tree or blob): no history to read
			}
		}
		names = append(names, ref)
		tips[ref] = id
	}
	return names, tips, nil
}

// scanRefs counts each ref of names (in that order; one that does not
// resolve is left out) in ONE git log over all of them (scanTips).
func (b *Backend) scanRefs(ctx context.Context, names []string) ([]RefCount, error) {
	tips := map[string]string{}
	for _, ref := range names {
		id, err := b.resolve(ctx, b.work, ref)
		if err != nil || id == "" {
			continue
		}
		tips[ref] = id
	}
	counts, _, err := b.scanTips(ctx, names, tips)
	return counts, err
}

// scanTips counts each ref of names at its tip in tips (a ref with no tip
// is left out) in ONE git log over all of them: a commit
// names an agent (author, committer or a Lore-Agent line), and it changes
// when it names one or any parent changes. Each ref then walks its own
// commits in memory, so a store of tens of thousands of commits over many
// refs is read once. It also returns how many distinct commits of that
// history name an agent.
func (b *Backend) scanTips(ctx context.Context, names []string, tips map[string]string) ([]RefCount, int, error) {
	var revs []string
	for _, ref := range names {
		if id := tips[ref]; id != "" {
			revs = append(revs, id)
		}
	}
	if len(revs) == 0 {
		return nil, 0, nil
	}
	// a plain log of the tips, in no particular order: with one tip on a
	// linear history gitfast answers it in-process (no git started), and
	// changed is worked out below whatever the order
	out, err := b.git.run(ctx, call{dir: b.work, args: append(append([]string{"log",
		"--format=%H%x1f%P%x1f%an%x1f%ae%x1f%cn%x1f%ce%x1f%B%x1e"}, slices.Compact(slices.Sorted(slices.Values(revs)))...), "--")})
	if err != nil {
		return nil, 0, errs.Wrap(errs.Internal, "git: read the refs' history", err)
	}
	parents := map[string][]string{}
	agent := map[string]bool{}
	example := map[string]string{} // an agent commit ─▶ what names the agent in it
	for rec := range strings.SplitSeq(string(out), "\x1e") {
		f := strings.SplitN(strings.TrimLeft(rec, "\n"), "\x1f", 7)
		if len(f) != 7 {
			continue
		}
		id := f[0]
		parents[id] = strings.Fields(f[1])
		switch {
		case gitcommit.IsAgentSignature(f[2], f[3]):
			example[id] = f[2] + " <" + f[3] + ">"
		case gitcommit.IsAgentSignature(f[4], f[5]):
			example[id] = f[4] + " <" + f[5] + ">"
		default:
			if l, ok := agentTrailerLine(f[6]); ok {
				example[id] = l
			}
		}
		_, agent[id] = example[id]
	}
	changed := changedSince(parents, agent)
	var res []RefCount
	for _, ref := range names {
		tip, ok := tips[ref]
		if !ok || tip == "" {
			continue
		}
		c := RefCount{Ref: ref}
		seen := map[string]bool{tip: true}
		for stack := []string{tip}; len(stack) > 0; {
			id := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			c.Commits++
			if agent[id] {
				c.Agent++
				if c.Example == "" {
					c.Example = example[id] // the walk starts at the tip: the newest first
				}
			}
			if changed[id] {
				c.Changed++
			}
			for _, p := range parents[id] {
				if !seen[p] {
					seen[p] = true
					stack = append(stack, p)
				}
			}
		}
		res = append(res, c)
	}
	return res, len(example), nil
}

// changedSince marks each commit of parents that a re-signing re-makes:
// it names an agent (agent) or any parent is re-made. Worked out from the
// parent links alone (an explicit stack, parents before children), so the
// log may list the commits in any order; a parent outside the history read
// (a shallow clone's edge) counts as unchanged.
func changedSince(parents map[string][]string, agent map[string]bool) map[string]bool {
	changed := make(map[string]bool, len(parents))
	done := make(map[string]bool, len(parents))
	for start := range parents {
		if done[start] {
			continue
		}
		for stack := []string{start}; len(stack) > 0; {
			id := stack[len(stack)-1]
			if done[id] {
				stack = stack[:len(stack)-1]
				continue
			}
			pending := false
			for _, p := range parents[id] {
				if _, known := parents[p]; known && !done[p] {
					stack = append(stack, p)
					pending = true
				}
			}
			if pending {
				continue
			}
			c := agent[id]
			for _, p := range parents[id] {
				c = c || changed[p]
			}
			changed[id], done[id] = c, true
			stack = stack[:len(stack)-1]
		}
	}
	return changed
}

// resigner is the re-signing rule for the history at tip: resignMeta with
// the e-mail each person signed their own commits with there.
func (b *Backend) resigner(ctx context.Context, tip string) (func(commitMeta) commitMeta, error) {
	emails, err := b.personEmails(ctx, tip)
	if err != nil {
		return nil, err
	}
	return func(m commitMeta) commitMeta { return resignMeta(m, emails) }, nil
}

// personEmails is name ─▶ the newest e-mail that name signed a person's
// (not an agent's) commit with in the history of tip, author or
// committer. Newest first is git log's own order, the same in every clone
// of that history.
func (b *Backend) personEmails(ctx context.Context, tip string) (map[string]string, error) {
	recs, err := b.lines(ctx, "read the history's people", "log", "--format=%an%x1f%ae%x1f%cn%x1f%ce", tip, "--")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range recs {
		f := strings.Split(r, "\x1f")
		for i := 0; i+1 < len(f); i += 2 {
			name, email := strings.TrimSpace(f[i]), strings.TrimSpace(f[i+1])
			if name == "" || email == "" || gitcommit.IsAgentSignature(name, email) {
				continue
			}
			if _, ok := out[name]; !ok {
				out[name] = email
			}
		}
	}
	return out, nil
}

// resignMeta is m with an agent's author or committer replaced by its
// person (the name before " via ", the e-mail emails names for it, else
// DefaultAuthor's) and every Lore-Agent trailer line dropped. Dates are
// kept. A commit with neither is returned as it is, so its id stays.
func resignMeta(m commitMeta, emails map[string]string) commitMeta {
	env := slices.Clone(m.env)
	pairs := [][2]string{{envAuthorName, envAuthorEmail}, {envCommitterName, envCommitterEmail}}
	for _, p := range pairs {
		ni, ei := envIndex(env, p[0]), envIndex(env, p[1])
		if ni < 0 || ei < 0 {
			continue
		}
		name, email := strings.TrimPrefix(env[ni], p[0]+"="), strings.TrimPrefix(env[ei], p[1]+"=")
		if !gitcommit.IsAgentSignature(name, email) {
			continue
		}
		person, _, _ := strings.Cut(name, " via ")
		person = strings.TrimSpace(person)
		addr, ok := emails[person]
		if person == "" || !ok {
			if person == "" {
				person = DefaultAuthor.Name
			}
			addr = DefaultAuthor.Email
		}
		env[ni], env[ei] = p[0]+"="+person, p[1]+"="+addr
	}
	msg := m.msg
	if hasAgentTrailer(msg) {
		var kept []string
		for l := range strings.SplitSeq(msg, "\n") {
			if !strings.HasPrefix(l, gitcommit.AgentTrailer) {
				kept = append(kept, l)
			}
		}
		msg = strings.TrimRight(strings.Join(kept, "\n"), "\n ")
	}
	return commitMeta{env: env, msg: msg}
}

// envIndex is the index of key's entry in env, -1 when absent.
func envIndex(env []string, key string) int {
	return slices.IndexFunc(env, func(e string) bool { return strings.HasPrefix(e, key+"=") })
}

// resignAll re-makes every commit of tip's history with the re-signing
// rule of ctx (trees and parent order as they are): the new tip and the
// old ─▶ new id of every commit. A commit the rule leaves unchanged whose
// parents kept their ids keeps its own id (writeKept), so only the
// commits from the first agent-signed one on are new.
func (b *Backend) resignAll(ctx context.Context, tip string) (string, map[string]string, error) {
	ls, err := b.lines(ctx, "list the store history", "log", "--reverse", "--topo-order", "--format=%H %T %P", tip)
	if err != nil {
		return "", nil, err
	}
	var kept []keptCommit
	parents := [][]string{}
	idMap := map[string]string{}
	for _, l := range ls {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		var ps []string
		for _, p := range f[2:] {
			np, ok := idMap[p]
			if !ok {
				return "", nil, errs.New(errs.Internal, "git: commit "+short(f[0])+" has a parent outside the store history")
			}
			ps = append(ps, np)
		}
		idMap[f[0]] = markOf(len(kept))
		kept = append(kept, keptCommit{id: f[0], tree: f[1], parents: f[2:]})
		parents = append(parents, ps)
	}
	if len(kept) == 0 {
		return tip, idMap, nil
	}
	if err := b.writeKept(ctx, kept, parents, nil, nil, idMap); err != nil {
		return "", nil, err
	}
	return idMap[tip], idMap, nil
}

// resignLeftRefs re-signs every refs/lore/ ref of the clone (and, with
// push, every fetched copy of the remote's) that still reaches a commit
// naming an agent once the branch was rewritten from oldTip (idMap: old ─▶
// new id of every commit of oldTip's history), with the rule in ctx, and
// with push sends them in one atomic push with a lease on what the remote
// held. A clone adopting a re-signing runs it without push on its own
// refs: the rule is the same, so it lands on the ids the remote holds. It
// returns a note when a ref could not be moved or pushed ("" = all done).
func (b *Backend) resignLeftRefs(ctx context.Context, oldTip string, idMap map[string]string, push bool, epoch int) string {
	if remetaOf(ctx) == nil {
		f, err := b.resigner(ctx, oldTip)
		if err != nil {
			return "the lore refs were not re-signed (" + err.Error() + ")"
		}
		ctx = withRemeta(ctx, f)
	}
	listed, err := b.lines(ctx, "list the lore refs", "for-each-ref", "--format=%(refname) %(objectname)", "refs/lore/", loreTrackingNS)
	if err != nil {
		return "the lore refs were not re-signed (" + err.Error() + ")"
	}
	was := map[string]string{}
	var names []string
	for _, l := range listed {
		ref, tip, ok := strings.Cut(l, " ")
		if !ok || strings.HasPrefix(ref, BackupRefNS) || (!push && strings.HasPrefix(ref, loreTrackingNS)) {
			continue
		}
		was[ref] = tip
		names = append(names, ref)
	}
	counts, err := b.scanRefs(ctx, names)
	if err != nil {
		return "the lore refs were not re-signed (" + err.Error() + ")"
	}
	moved := map[string]string{}
	for _, c := range counts {
		if c.Agent == 0 {
			continue
		}
		n, err := b.resignRef(ctx, was[c.Ref], oldTip, idMap)
		if err != nil {
			return "re-signing " + c.Ref + " failed (" + err.Error() + ")"
		}
		if n == was[c.Ref] {
			continue
		}
		if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"update-ref", c.Ref, n, was[c.Ref]}}); err != nil {
			return "moving " + c.Ref + " failed (" + err.Error() + ")"
		}
		moved[c.Ref] = n
	}
	if !push || len(moved) == 0 {
		return ""
	}
	if err := b.pushMovedRefs(ctx, moved, nil, was, epoch); err != nil {
		return strconv.Itoa(len(moved)) + " re-signed lore ref(s) not pushed (" + err.Error() + "): run the command again"
	}
	return ""
}

// resignRef re-makes tip's history outside oldTip's with the rule in ctx,
// every parent in oldTip's history mapped through idMap: the new tip (tip
// itself when nothing changes). Only the commits the ref adds are read,
// never the shared history again.
func (b *Backend) resignRef(ctx context.Context, tip, oldTip string, idMap map[string]string) (string, error) {
	if n, ok := idMap[tip]; ok {
		return n, nil
	}
	ls, err := b.lines(ctx, "list a lore ref", "log", "--reverse", "--topo-order", "--format=%H %T %P", tip, "--not", oldTip)
	if err != nil {
		return "", err
	}
	m := map[string]string{}
	var made []keptCommit
	var parents [][]string
	for _, l := range ls {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		var ps []string
		for _, p := range f[2:] {
			np, ok := m[p]
			if !ok {
				np, ok = idMap[p]
			}
			if !ok {
				np = p // outside both (a history the clone never rewrote): kept as it is
			}
			ps = append(ps, np)
		}
		m[f[0]] = markOf(len(made))
		made = append(made, keptCommit{id: f[0], tree: f[1], parents: f[2:]})
		parents = append(parents, ps)
	}
	// a layer commit names its base on the branch: the base's new id
	rebase := func(msg string) string {
		v := trailerValue(msg, TrailerStoreBase)
		if n, ok := idMap[v]; ok && v != "" {
			return strings.ReplaceAll(msg, TrailerStoreBase+": "+v, TrailerStoreBase+": "+n)
		}
		return msg
	}
	if err := b.writeKept(ctx, made, parents, nil, rebase, m); err != nil {
		return "", err
	}
	if n, ok := m[tip]; ok {
		return n, nil
	}
	return tip, nil
}

// hasAgentTrailer reports whether a commit message has a line starting
// with gitcommit.AgentTrailer.
func hasAgentTrailer(msg string) bool {
	_, ok := agentTrailerLine(msg)
	return ok
}

// agentTrailerLine is the first line of msg starting with
// gitcommit.AgentTrailer, trimmed.
func agentTrailerLine(msg string) (string, bool) {
	for l := range strings.SplitSeq(msg, "\n") {
		if strings.HasPrefix(l, gitcommit.AgentTrailer) {
			return strings.TrimSpace(l), true
		}
	}
	return "", false
}

// verifyResign checks a re-signing: the clone's own re-signing of
// cp.OldTip must be p.
func (b *Backend) verifyResign(ctx context.Context, cp Checkpoint, p string, refuse func(string) (epochProof, string, error)) (epochProof, string, error) {
	f, err := b.resigner(ctx, cp.OldTip)
	if err != nil {
		return epochProof{}, "", err
	}
	tip, idMap, err := b.resignAll(withRemeta(ctx, f), cp.OldTip)
	if err != nil {
		return refuse(err.Error())
	}
	if tip != p {
		return refuse("its re-signed history differs from this clone's re-signing of the old history")
	}
	return epochProof{oldTip: cp.OldTip, idMap: idMap, resign: true}, "", nil
}
