package git

// hookread.go — a git hook's reads never replay a store's whole history
// (bug hunt H-384, devco:D-1122).
//
// Why: a saved replay (authoritydisk.go) is used only by a lore of the
// rules that made it (authorityRules, devco:D-1118; before that, the same
// executable), on purpose: a lore of other rules may judge commits
// differently (devco:D-797), so its first open replays every commit of
// every store clone it reads. When that first open after such an upgrade
// was a commit's hook (`lore check leaks`), the commit paid it: ~0.5 s
// here and ~4 s on a laptop for a store of ~10,600 commits, on top of the
// one-time leak index build.
//
//	hook read (WithHookRead)
//	  ─▶ the replay this process holds, or one saved by this lore (as any read)
//	  ─▶ else the replay a lore of other rules saved, carried over the
//	     commits after it: the verdicts the hook used before the upgrade,
//	     never written back (the file would name this lore's rules for
//	     verdicts it did not make) and never shared with the process's
//	     other reads
//	  ─▶ else (no saved replay at all, a rewritten history) the full
//	     replay, as before
//
// The leak index reads row files as the clone holds them (leak_fullread.go
// in wire), without verdicts, so a held note still counts as internal text;
// what a hook reads through the engine (the secret rules, the linked
// folder's allows) keeps verdicts, so a change lore holds back (a leaver's
// allow) never loosens the check.

import (
	"context"
	"sync"
)

// hookReadKey marks a context as a git hook's read.
type hookReadKey struct{}

// WithHookRead marks ctx as the read of a git hook (the commit and push
// leak checks). Why exported: wire's hook entry points set it, and wire
// skips the open's other replaying steps under it (HookRead).
func WithHookRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, hookReadKey{}, true)
}

// withoutHookRead is ctx for a read inside a git hook's that must be judged
// by this lore's rules, because what is made from it is saved.
func withoutHookRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, hookReadKey{}, false)
}

// HookRead reports whether ctx is a git hook's read (WithHookRead). Why
// exported: the open's org file refresh (wire) is left to later commands
// under it.
func HookRead(ctx context.Context) bool {
	on, _ := ctx.Value(hookReadKey{}).(bool)
	return on
}

// hookVerdicts keeps, per clone, the replay a hook read carried over from
// an earlier lore's saved one. Kept apart from authorityCache so a
// long-lived process never serves those verdicts to a read that is not a
// hook's.
var hookVerdicts = struct {
	sync.Mutex
	byWork map[string]*authority
}{byWork: map[string]*authority{}}

// fullReplays counts the whole-history replays this process ran
// (fullReplay). Why: the hook's tests assert a commit after an upgrade
// runs none.
var fullReplays struct {
	sync.Mutex
	n int
}

// FullReplays is how many whole-history replays this process ran. Why
// exported: wire's hook tests assert the count stays unchanged.
func FullReplays() int {
	fullReplays.Lock()
	defer fullReplays.Unlock()
	return fullReplays.n
}

// hookAuthority is authorityOf's step for a hook read (see the file
// comment): the replay a lore of other rules saved for b's clone, carried on to
// head, or nil when there is none it can use (a full replay is due).
func (b *Backend) hookAuthority(ctx context.Context, head, orgHead string) (*authority, error) {
	hookVerdicts.Lock()
	a := hookVerdicts.byWork[b.work]
	hookVerdicts.Unlock()
	if a != nil && a.head == head && a.orgHead == orgHead {
		return a, nil
	}
	saved := b.authorityReadPath()
	if saved == "" {
		return nil, nil
	}
	for _, p := range []string{saved, saved + authorityBaseSuffix} {
		a := b.loadAuthorityFrom(p, true)
		if a == nil || a.orgHead != orgHead {
			continue
		}
		if a.head != head {
			commits, ok := b.replayRangeAfter(ctx, a.head, head)
			if !ok {
				continue
			}
			if err := b.replayOver(ctx, a, commits); err != nil {
				return nil, err
			}
			a.head = head
		}
		hookVerdicts.Lock()
		hookVerdicts.byWork[b.work] = a
		hookVerdicts.Unlock()
		return a, nil
	}
	return nil, nil
}
