package git

// agentscan.go — lore doctor's agent_commits counts, kept between runs
// (bug hunt H-274, devco:D-1118).
//
// AgentRefsAt reads the whole history of every ref of a place in one git
// log with each commit's full message, and keeps every commit's parents
// in memory to count per ref: on a store of 100k commits ~3 s of every
// lore doctor, at 1M commits ~30 s and hundreds of MB, on every run,
// though history under a commit id never changes. AgentRefsKept keeps
// what it found per ref tip in a small file and reads only commits no
// kept tip reaches:
//
//	refs ─▶ tips ─▶ kept tip?            ─▶ its agent commits, as kept
//	                 new tips, and no kept tip reaches an agent commit
//	                                    ─▶ ONE git log <new tips> --not
//	                                       <kept tips> (the new commits
//	                                       only): none names an agent =
//	                                       every new tip reaches none; one
//	                                       new tip = its agent commits
//	                 new tip, agent commits known
//	                                    ─▶ one log of the new tips, --not
//	                                       the kept tips that reach none,
//	                                       walked per tip (as AgentRefsAt)
//
// Exact by construction: every kept tip holds the full set of agent
// commits it reaches. When no kept tip reaches one, a new tip's agent
// commits are all among the commits no kept tip reaches. The file is a
// cache: unreadable, of another format or of a shallow clone (whose
// history under a tip can grow) it is passed over and written again.

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/thesatellite-ai/lore/adapters/gitcommit"
	"github.com/thesatellite-ai/lore/model/errs"
)

// AgentScanCacheDir is the folder under the lore home's cache that keeps
// one AgentRefsKept file per git directory.
const AgentScanCacheDir = "agentscan"

// agentScanFormat is the layout and the rules of an agentScanFile: bump
// it when either changes (what names an agent: IsAgentSignature,
// agentTrailerLine), so a kept count by old rules is passed over.
const agentScanFormat = 1

// agentScanFile is what AgentRefsKept keeps for one git directory.
type agentScanFile struct {
	Format int
	// IDs are the agent commits the kept tips reach, each once
	IDs []string
	// Tips are the ref tips of the last run, by commit id
	Tips map[string]agentTip
}

// agentTip is one kept tip: every agent commit it reaches (indexes into
// agentScanFile.IDs, newest first) and an example of what names an agent
// in the newest.
type agentTip struct {
	Agents  []int
	Example string
}

// tipAgents is one tip's agent commits while AgentRefsKept runs.
type tipAgents struct {
	ids     []string
	example string
}

// AgentScanFile is where AgentRefsKept keeps the counts of the git
// directory dir under the lore home home ("" when home is ""). Kept in the
// home's cache, never in dir: a read must not write into a repo or clone a
// person owns (devco:D-812).
func AgentScanFile(home, dir string) string {
	return keptFileFor(home, AgentScanCacheDir, dir)
}

// AgentRefsKept is AgentRefsAt with its counts kept in the file keep
// (AgentScanFile; "" keeps nothing): a later run reads only the commits
// none of the kept tips reaches. Same refs, agent commits per ref and
// distinct total as AgentRefsAt, an example from each ref's agent commits
// (the newest by commit date); RefCount.Commits and Changed (lore store
// compact's numbers) are not counted.
func AgentRefsKept(ctx context.Context, dir, keep string, namespaces ...string) ([]RefCount, int, error) {
	bin, err := lookGit(DefaultBinary)
	if err != nil {
		return nil, 0, err
	}
	b := &Backend{git: runner{bin: bin}, work: dir, mode: modeClone}
	names, tips, err := b.agentRefTips(ctx, namespaces...)
	if err != nil {
		return nil, 0, err
	}
	if keep != "" && !fullHistoryDir(dir) {
		keep = "" // a shallow clone's history under a tip grows with a deepening fetch
	}
	known := readAgentScan(keep)
	var fresh []string // tips not kept, each once, in a fixed order
	for _, ref := range names {
		if t := tips[ref]; t != "" && !slices.Contains(fresh, t) {
			if _, ok := known[t]; !ok {
				fresh = append(fresh, t)
			}
		}
	}
	slices.Sort(fresh)
	if len(fresh) > 0 && !anyAgents(known) {
		// no kept tip reaches an agent commit: ONE log of every new tip,
		// --not the kept tips, tells whether any new one does, and for a
		// single new tip which (a log per tip was ~100 git processes on a
		// store with ~100 refs and an empty cache, devco:D-1130, bug hunt
		// H-392); new tips that reach some are walked below
		found, err := b.agentsOnlyIn(ctx, fresh, slices.Sorted(maps.Keys(known)))
		if err != nil {
			return nil, 0, err
		}
		switch {
		case len(found.ids) == 0:
			for _, t := range fresh {
				known[t] = tipAgents{}
			}
			fresh = nil
		case len(fresh) == 1:
			known[fresh[0]] = found // one new tip: what it alone reaches
			fresh = nil
		}
	}
	if len(fresh) > 0 {
		// agent commits are known: a new tip may reach one a kept tip
		// reaches, so the new tips are walked (as AgentRefsAt), leaving out
		// only the history of the kept tips that reach none
		var clean []string
		for t, k := range known {
			if len(k.ids) == 0 {
				clean = append(clean, t)
			}
		}
		slices.Sort(clean)
		found, err := b.agentsWalked(ctx, fresh, clean)
		if err != nil {
			return nil, 0, err
		}
		for t, k := range found {
			known[t] = k
		}
	}
	var res []RefCount
	all := map[string]bool{}
	current := map[string]tipAgents{}
	for _, ref := range names {
		t := tips[ref]
		k, ok := known[t]
		if t == "" || !ok {
			continue
		}
		current[t] = k
		for _, id := range k.ids {
			all[id] = true
		}
		if len(k.ids) > 0 {
			res = append(res, RefCount{Ref: ref, Agent: len(k.ids), Example: k.example})
		}
	}
	if !KeepInMemory(ctx) { // a dry run writes no kept scan (devco:D-1144)
		writeAgentScan(keep, current)
	}
	return res, len(all), nil
}

// fullHistoryDir reports whether the git directory of dir (a work tree
// with a .git folder, or a bare repository) is known to hold each commit's
// whole history: it has no shallow file. A linked work tree (a .git file)
// is not looked into: false. Read from the folder, not with a git process
// (the git-exec budget of lore doctor, devco:D-418).
func fullHistoryDir(dir string) bool {
	gd, ok := plainGitDir(dir)
	if !ok {
		if st, err := os.Lstat(filepath.Join(dir, "HEAD")); err != nil || !st.Mode().IsRegular() {
			return false
		}
		if st, err := os.Lstat(filepath.Join(dir, "objects")); err != nil || !st.IsDir() {
			return false
		}
		gd = dir // a bare repository
	}
	_, err := os.Lstat(filepath.Join(gd, "shallow"))
	return errors.Is(err, os.ErrNotExist)
}

// anyAgents reports whether any tip of known reaches an agent commit.
func anyAgents(known map[string]tipAgents) bool {
	for _, k := range known {
		if len(k.ids) > 0 {
			return true
		}
	}
	return false
}

// agentLogFormat is one commit of an agent scan's log: id, parents,
// author, committer, message, ended by \x1e (scanTips' format).
const agentLogFormat = "--format=%H%x1f%P%x1f%an%x1f%ae%x1f%cn%x1f%ce%x1f%B%x1e"

// agentLogRecord is one commit of agentLogFormat: its id, parents and
// what names an agent in it ("" for none).
type agentLogRecord struct {
	id, example string
	parents     []string
}

// agentScanCommits counts the commits agent scans parsed (tests read it:
// a kept scan reads only the new ones).
var agentScanCommits atomic.Int64

// parseAgentRecord parses one agentLogFormat record (false: not one).
func parseAgentRecord(rec []byte) (agentLogRecord, bool) {
	f := strings.SplitN(strings.TrimLeft(string(rec), "\n"), "\x1f", 7)
	if len(f) != 7 {
		return agentLogRecord{}, false
	}
	agentScanCommits.Add(1)
	r := agentLogRecord{id: f[0], parents: strings.Fields(f[1])}
	switch {
	case gitcommit.IsAgentSignature(f[2], f[3]):
		r.example = f[2] + " <" + f[3] + ">"
	case gitcommit.IsAgentSignature(f[4], f[5]):
		r.example = f[4] + " <" + f[5] + ">"
	default:
		if l, ok := agentTrailerLine(f[6]); ok {
			r.example = l
		}
	}
	return r, true
}

// agentsOnlyIn is the agent commits that tips reach and none of not
// reaches, read as a stream (one commit in memory at a time), newest
// first: ONE git log however many tips.
func (b *Backend) agentsOnlyIn(ctx context.Context, tips, not []string) (tipAgents, error) {
	args := append([]string{"log", agentLogFormat}, tips...)
	if len(not) > 0 {
		args = append(append(args, "--not"), not...)
	}
	var k tipAgents
	err := b.git.stream(ctx, call{dir: b.work, args: append(args, "--")}, '\x1e', func(rec []byte) error {
		r, ok := parseAgentRecord(rec)
		if ok && r.example != "" {
			if k.example == "" {
				k.example = r.example
			}
			k.ids = append(k.ids, r.id)
		}
		return nil
	})
	if err != nil && len(not) > 0 && ctx.Err() == nil {
		// a kept tip git no longer has (a rewritten history, pruned): the
		// tips' whole history, which counts the same
		return b.agentsOnlyIn(ctx, tips, nil)
	}
	if err != nil {
		return tipAgents{}, errs.Wrap(errs.Internal, "git: read the refs' history", err)
	}
	return k, nil
}

// agentsWalked is each tip's agent commits, from one log of tips --not
// clean (tips that reach no agent commit, so neither does anything they
// reach), walked per tip from its parents as scanTips walks them.
func (b *Backend) agentsWalked(ctx context.Context, tips, clean []string) (map[string]tipAgents, error) {
	args := append([]string{"log", agentLogFormat}, tips...)
	if len(clean) > 0 {
		args = append(append(args, "--not"), clean...)
	}
	parents := map[string][]string{}
	example := map[string]string{}
	err := b.git.stream(ctx, call{dir: b.work, args: append(args, "--")}, '\x1e', func(rec []byte) error {
		if r, ok := parseAgentRecord(rec); ok {
			parents[r.id] = r.parents
			if r.example != "" {
				example[r.id] = r.example
			}
		}
		return nil
	})
	if err != nil && len(clean) > 0 && ctx.Err() == nil {
		return b.agentsWalked(ctx, tips, nil) // a kept tip git no longer has: the tips' whole history
	}
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: read the refs' history", err)
	}
	out := map[string]tipAgents{}
	for _, tip := range tips {
		var k tipAgents
		seen := map[string]bool{tip: true}
		for stack := []string{tip}; len(stack) > 0; {
			id := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if e, ok := example[id]; ok {
				k.ids = append(k.ids, id)
				if k.example == "" {
					k.example = e // the walk starts at the tip: the newest first
				}
			}
			for _, p := range parents[id] {
				if !seen[p] {
					seen[p] = true
					stack = append(stack, p)
				}
			}
		}
		out[tip] = k
	}
	return out, nil
}

// readAgentScan is the tips kept in the file p (none when p is "",
// missing, unreadable or of another format).
func readAgentScan(p string) map[string]tipAgents {
	known := map[string]tipAgents{}
	if p == "" {
		return known
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return known
	}
	var f agentScanFile
	if gob.NewDecoder(bytes.NewReader(raw)).Decode(&f) != nil || f.Format != agentScanFormat {
		return known
	}
	for t, e := range f.Tips {
		k := tipAgents{example: e.Example}
		for _, i := range e.Agents {
			if i < 0 || i >= len(f.IDs) {
				return map[string]tipAgents{} // a broken file: nothing of it is used
			}
			k.ids = append(k.ids, f.IDs[i])
		}
		known[t] = k
	}
	return known
}

// writeAgentScan keeps tips in the file p (written whole, then renamed;
// a failure only costs the next run a read).
func writeAgentScan(p string, tips map[string]tipAgents) {
	if p == "" {
		return
	}
	f := agentScanFile{Format: agentScanFormat, Tips: map[string]agentTip{}}
	at := map[string]int{}
	for t, k := range tips {
		e := agentTip{Example: k.example}
		for _, id := range k.ids {
			i, ok := at[id]
			if !ok {
				i = len(f.IDs)
				at[id] = i
				f.IDs = append(f.IDs, id)
			}
			e.Agents = append(e.Agents, i)
		}
		f.Tips[t] = e
	}
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(&f) != nil {
		return
	}
	writeKeptFile(p, buf.Bytes())
}
