package gitfast

// outmemo.go — git's own answers to location and config reads, kept for
// the rest of the command until the next write (bug hunt H-395,
// devco:D-1133).
//
// Why: with git itself reading (LORE_GIT_FAST=0, or a repository layout
// only git reads) every layer asked git again where the work tree is
// (`rev-parse --show-toplevel`, `--show-prefix`, `--git-path …`) and what
// the remotes and settings are (`config --get …`): a lore doctor of a
// 19-folder store started ~150 git processes, ~50 of them repeats. The
// in-process reader answers the same questions from its repository and
// config snapshots, kept for the command and dropped on any write; this
// gives git's answers the same life.
//
// What is kept: a location read (rev-parse with only repository options,
// needsRepo) that succeeded, and a config read (configReads) that answered
// (a value, or the quiet "unset" exit 1), run with no extra environment
// and no input. Ref and object reads are never kept here (refs are read
// live in both modes; objects have their own memo). Any write (anything
// not known to leave config as it was: init, clone, worktree, config set,
// …) drops every kept answer before and after it runs, and a read that
// ran while a write did is not kept.

import (
	"strings"
)

// outMemoKey is the key of inv's kept answer: the folder git runs in and
// the invocation without its -C options (so `git -C dir x` and x run in
// dir share it). ok is false for a read whose answer is not kept.
func outMemoKey(inv invocation, args, env []string, stdin []byte) (string, bool) {
	if len(env) != 0 || len(stdin) != 0 {
		return "", false
	}
	switch inv.sub {
	case "rev-parse":
		if !needsRepo(inv.args) {
			return "", false
		}
	case "config":
		if !configReads(inv.args) {
			return "", false
		}
	default:
		return "", false
	}
	var b strings.Builder
	b.WriteString(inv.dir)
	for i := 0; i < len(args); i++ {
		if args[i] == "-C" && i+1 < len(args) {
			i++
			continue
		}
		b.WriteByte(0)
		b.WriteString(args[i])
	}
	return b.String(), true
}

// outMemoKeeps reports whether an answer with exit status code is kept:
// a location read only when it succeeded (a folder that is not a
// repository yet may become one), a config read when it gave a value or
// said the key is unset.
func outMemoKeeps(inv invocation, code int) bool {
	if inv.sub == "config" {
		return code == 0 || code == 1
	}
	return code == 0
}

// outMemoAnswer is the kept answer of inv, if any. On a miss it notes the
// generation the read starts in, so outMemoKeep keeps its answer only
// when no write ran meanwhile.
func (s *Session) outMemoAnswer(inv invocation, args, env []string, stdin []byte) (Reply, bool) {
	key, ok := outMemoKey(inv, args, env, stdin)
	if !ok {
		return Reply{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rep, hit := s.outs[key]; hit {
		return clone(rep), true
	}
	if _, waiting := s.outsStarted[key]; !waiting && s.writing == 0 {
		s.outsStarted[key] = s.gen
	}
	return Reply{}, false
}

// outMemoKeep keeps git's answer to inv (out, exit status code) when its
// read started after the last write and none runs now.
func (s *Session) outMemoKeep(inv invocation, args, env []string, stdin, out []byte, code int) {
	key, ok := outMemoKey(inv, args, env, stdin)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	gen, started := s.outsStarted[key]
	delete(s.outsStarted, key)
	if !started || gen != s.gen || s.writing != 0 || !outMemoKeeps(inv, code) {
		return
	}
	s.outs[key] = clone(Reply{Out: out, Code: code})
}
