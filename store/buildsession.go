package store

import (
	"context"
	"errors"
	"sync"
)

// A BuildSession spans the refresh of several sources in one go (the
// engine's RefreshAll: a cache built from nothing, lore search rebuild).
// A cache that is filled from nothing inside a session may leave work
// that only pays off once, at the end, instead of after each source: the
// secondary indexes are built once over the filled tables instead of
// being kept up to date row by row, and the task closure is computed once
// instead of after each store folder. It registers itself with OnFinish,
// and the session's owner runs every registered FinishBuild with Finish
// when the last source is applied. A cache must also record such work in its own file,
// so a build that never reaches Finish (a crash, a cancel) is completed
// the next time the file is opened.
//
// Why (bug hunt H-294, devco:D-1119): keeping a typed table's five to nine
// indexes current row by row took about as long as writing the rows
// themselves, while building them once over the finished table takes a
// fraction of that.
type BuildSession struct {
	mu   sync.Mutex
	left []BuildFinisher
	done bool
}

// BuildFinisher is what keeps work for the end of a BuildSession (a cache
// file filled from nothing): FinishBuild does that work.
type BuildFinisher interface {
	FinishBuild(ctx context.Context) error
}

type buildSessionKey struct{}

// WithBuildSession returns ctx carrying a new BuildSession, and the
// session, whose Finish the caller must run once its refreshes are done.
func WithBuildSession(ctx context.Context) (context.Context, *BuildSession) {
	s := &BuildSession{}
	return context.WithValue(ctx, buildSessionKey{}, s), s
}

// BuildSessionOf is ctx's BuildSession, or nil when ctx carries none (or
// its session has finished).
func BuildSessionOf(ctx context.Context) *BuildSession {
	s, _ := ctx.Value(buildSessionKey{}).(*BuildSession)
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return nil
	}
	return s
}

// OnFinish registers f's FinishBuild to run at Finish, once: a second
// call with the same f (the same cache file applying its next source) is
// ignored.
func (s *BuildSession) OnFinish(f BuildFinisher) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.left {
		if k == f {
			return
		}
	}
	s.left = append(s.left, f)
}

// Finish runs the registered work in the order it was registered and
// returns every failure joined; it runs once.
func (s *BuildSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	left := s.left
	s.left, s.done = nil, true
	s.mu.Unlock()
	var all []error
	for _, f := range left {
		if err := f.FinishBuild(ctx); err != nil {
			all = append(all, err)
		}
	}
	return errors.Join(all...)
}
