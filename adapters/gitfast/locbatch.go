package gitfast

// locbatch.go — git's answers to a repository's common location
// questions, asked of git once per folder until the next write (bug hunt
// H-401, devco:D-1139).
//
// Why: with git itself reading (LORE_GIT_FAST=0, or a repository layout
// only git reads) each part of lore asked git one location question of
// its own: where the index, its lock, the hooks, the config, the
// info/attributes and info/exclude files are, where the common git dir
// is, whether the repository is bare or shallow, its object format. The
// kept answers (outmemo.go) only spare the same question asked twice;
// these are ten different questions, ten git processes per lore doctor in
// the client repo alone. One `git rev-parse` prints every one of
// them, one line each, in the order asked, so the first such question in
// a folder asks git all of them and the rest are answered from its lines.
//
// What is answered: a rev-parse whose every argument is one of
// locBatchItems (--git-common-dir and --git-path only after
// --path-format=absolute), with no extra environment, no input and no -c
// option that could change an answer (core.hooksPath for the hooks path).
// Anything else, or a folder where the batch failed (not a repository, a
// git too old for one of its options), is left to git as before. Every
// write drops the lines, like the other kept answers. Not in the batch:
// --is-shallow-repository, which a fetch (not a write here) can change.

import (
	"context"
	"strings"
)

// locBatchItems are the lines one location batch prints, in order: the
// argument (or "--path-format=absolute" pair) each line answers.
var locBatchItems = []string{
	"--absolute-git-dir",
	"--is-bare-repository",
	"--is-inside-work-tree",
	"--show-object-format",
	locAbs + "--git-common-dir",
	locAbs + "--git-path index",
	locAbs + "--git-path index.lock",
	locAbs + "--git-path hooks",
	locAbs + "--git-path config",
	locAbs + "--git-path info/attributes",
	locAbs + "--git-path info/exclude",
}

// locAbs marks an item answered with --path-format=absolute in force.
const locAbs = "abs:"

// locPathFormatAbs and locPathFormatRel switch how the paths after them
// are printed.
const (
	locPathFormatAbs = "--path-format=absolute"
	locPathFormatRel = "--path-format=relative"
)

// locBatchArgs is the one rev-parse that prints every item of
// locBatchItems, one line each.
func locBatchArgs() []string {
	args := []string{"rev-parse"}
	abs := false
	for _, it := range locBatchItems {
		q, wantAbs := strings.CutPrefix(it, locAbs)
		if wantAbs && !abs {
			args = append(args, locPathFormatAbs)
			abs = true
		}
		args = append(args, strings.Fields(q)...)
	}
	return args
}

// locBatch is one folder's batch: done closes once lines (item → line)
// is set, or failed when git gave no usable answer.
type locBatch struct {
	gen    uint64
	done   chan struct{}
	lines  map[string]string
	failed bool
}

// locItemsOf is the batch items rev-parse args ask, in order; ok is false
// when an argument is not one of them.
func locItemsOf(args []string) ([]string, bool) {
	var items []string
	abs := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == locPathFormatAbs:
			abs = true
			continue
		case a == locPathFormatRel:
			abs = false
			continue
		case a == "--git-path" && i+1 < len(args):
			a += " " + args[i+1]
			i++
			fallthrough
		case a == "--git-common-dir":
			if !abs {
				return nil, false // a relative path: git's own answer
			}
			a = locAbs + a
		}
		if !isLocItem(a) {
			return nil, false
		}
		items = append(items, a)
	}
	return items, len(items) > 0
}

// isLocItem reports whether item is one of locBatchItems.
func isLocItem(item string) bool {
	for _, it := range locBatchItems {
		if it == item {
			return true
		}
	}
	return false
}

// locBatchAnswer answers inv, a read, from its folder's location batch,
// asking git for the batch first when the folder has none since the last
// write. handled=false: run git as usual.
func (s *Session) locBatchAnswer(ctx context.Context, inv invocation, env []string, stdin []byte) (Reply, bool) {
	if inv.sub != "rev-parse" || len(env) != 0 || len(stdin) != 0 || len(inv.cflags) != 0 {
		return Reply{}, false
	}
	items, ok := locItemsOf(inv.args)
	if !ok {
		return Reply{}, false
	}
	for _, k := range inv.dropped {
		if k == "core.hookspath" && asksHooks(inv) {
			return Reply{}, false // the override changes the hooks path
		}
	}
	b := s.locBatchFor(ctx, inv.dir)
	if b == nil {
		return Reply{}, false
	}
	var out strings.Builder
	for _, it := range items {
		out.WriteString(b.lines[it])
		out.WriteByte('\n')
	}
	return Reply{Out: []byte(out.String())}, true
}

// locBatchFor is the folder's batch, asked of git once since the last
// write (concurrent askers wait for the one git); nil when git gave no
// usable answer, or a write ran meanwhile.
func (s *Session) locBatchFor(ctx context.Context, dir string) *locBatch {
	s.mu.Lock()
	b, ok := s.locs[dir]
	if !ok {
		if s.writing != 0 {
			s.mu.Unlock()
			return nil // a write runs now: its answer may be moving
		}
		b = &locBatch{gen: s.gen, done: make(chan struct{})}
		s.locs[dir] = b
		s.mu.Unlock()
		b.lines, b.failed = s.runLocBatch(ctx, dir)
		s.mu.Lock()
		if s.gen != b.gen || b.failed && ctx.Err() != nil {
			// a write ran while git answered (or the ask was cancelled):
			// not kept, and not given
			if s.locs[dir] == b {
				delete(s.locs, dir)
			}
			b.failed = true
		}
		s.mu.Unlock()
		close(b.done)
	} else {
		s.mu.Unlock()
		select {
		case <-b.done:
		case <-ctx.Done():
			return nil
		}
	}
	if b.failed {
		return nil
	}
	return b
}

// runLocBatch asks git the batch in dir; failed when git refused or
// printed another number of lines than asked.
func (s *Session) runLocBatch(ctx context.Context, dir string) (map[string]string, bool) {
	out, err := s.execGit(ctx, dir, locBatchArgs())
	if err != nil {
		return nil, true
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(got) != len(locBatchItems) {
		return nil, true
	}
	lines := make(map[string]string, len(got))
	for i, it := range locBatchItems {
		lines[it] = got[i]
	}
	return lines, false
}
