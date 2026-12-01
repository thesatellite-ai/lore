// Package gitlock deals with a git lock file in the way of a git call
// (bug hunt H-311, devco:D-1048).
//
// Why: git takes a repository's index (and each ref it moves) by creating
// <name>.lock next to it and renaming it over the file when done. A git
// that is killed between the two (a closed terminal, an OOM kill, a
// machine that went to sleep mid-write) leaves the lock behind, and every
// later git that needs the same file fails with "Unable to create
// '…/index.lock': File exists". lore's writes commit through git, so one
// leftover lock in a store clone made every write to that store fail with
// a bare E_INTERNAL "git: commit the batch" that named neither the file
// nor what to do.
//
// Every git runner of lore (the store backend's, gitref.Exec, wire's)
// hands such a failure to Handle, so the rule is one:
//
//   - a lock a running git holds (a git process runs in that repository)
//     is waited on for Wait, then the call fails with E_STORE_LOCKED
//     naming the file, its age and the git that holds it;
//   - a lock no git holds that is empty and older than staleAfter was left
//     by a git that ended before writing it: it is removed, the person is
//     told in one line, and the call runs again;
//   - any other lock (one with content, or on a system where lore cannot
//     see which git processes run, one younger than staleBlind) is never
//     removed: the call fails with E_STORE_LOCKED naming the file and the
//     command that removes it;
//   - a lock held by a git this lore runs under (a hook of `git commit`)
//     is that git's own: the call's own error stands, untouched.
//
// The E_STORE_LOCKED error is marked KeepOnWrap, so a caller's
// Wrap(E_INTERNAL, "git: commit the batch", err) keeps its code and text.
package gitlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/lockholder"
	"github.com/thesatellite-ai/lore/model/errs"
)

// Wait is how long a call waits for a lock a running git holds before it
// gives up: a git add or commit in a clone takes well under it. A variable
// so a test can wait less.
var Wait = 5 * time.Second

// poll is how often a wait looks at the lock again.
const poll = 50 * time.Millisecond

// staleAfter is how old an empty lock must be before lore treats it
// as left behind, when it can see that no git runs in the repository: git
// writes a lock right after it creates it, so an empty one this old belongs
// to a git that ended.
const staleAfter = 2 * time.Second

// staleBlind is the same age where lore cannot list the git
// processes (gitsAlive answers unknown): long enough that no git add or
// commit of a clone still runs.
const staleBlind = 2 * time.Minute

// Tries is how many times a runner starts one call when Handle says to run
// it again (the lock went away, or was removed as left behind).
const Tries = 3

// lockExists matches git's message for a lock it could not take; the
// group is the lock file's path as git names it.
var lockExists = regexp.MustCompile(`Unable to create '([^']+\.lock)': File exists`)

// Path returns the lock file a failed git call could not create, from
// git's stderr, made absolute against the call's folder dir; "" when the
// failure is not that.
func Path(stderr, dir string) string {
	m := lockExists.FindStringSubmatch(stderr)
	if m == nil {
		return ""
	}
	p := m[1]
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

// Handle deals with a git call that failed with stderr in folder dir (see
// the package comment). retry: run the call again. err: fail the call with
// it instead of git's own error (it wraps cause). Neither: not a lock
// failure, or the lock of a git this lore runs under; keep git's error.
func Handle(ctx context.Context, dir, stderr string, cause error) (retry bool, err error) {
	path := Path(stderr, dir)
	if path == "" {
		return false, nil
	}
	retry, lerr := take(ctx, path)
	var e *errs.Error
	if errors.As(lerr, &e) && e.Cause == nil {
		e.Cause = cause // git's own error stays readable under it
	}
	return retry, lerr
}

// lockState is what lore knows about one lock file.
type lockState struct {
	path string
	gone bool
	// fi is the lock as it was looked at: removeStaleLock removes only
	// that same file, never one a git created after it.
	fi   os.FileInfo
	size int64
	age  time.Duration
	// holder is a git process running in the lock's repository, when
	// gitsAlive could list them; known reports whether it could.
	holder gitProcess
	known  bool
}

// stale reports whether no git holds the lock: empty, old enough, and no
// git runs in its repository (or, where lore cannot tell, much older).
func (s lockState) stale() bool {
	if s.gone || s.size != 0 || s.holder.pid != 0 {
		return false
	}
	if s.known {
		return s.age >= staleAfter
	}
	return s.age >= staleBlind
}

// readLock looks at the lock at path now.
func readLock(path string, now time.Time) lockState {
	st := lockState{path: path}
	fi, err := os.Stat(path)
	if err != nil {
		st.gone = errors.Is(err, os.ErrNotExist)
		return st
	}
	st.fi, st.size, st.age = fi, fi.Size(), now.Sub(fi.ModTime())
	st.holder, st.known = gitsAlive(repoOfLock(path))
	return st
}

// repoOfLock is the repository folder a lock file belongs to: the folder
// above its .git (or the bare repository holding it).
func repoOfLock(path string) string {
	dir := filepath.Dir(path)
	for d := dir; ; d = filepath.Dir(d) {
		if filepath.Base(d) == ".git" {
			return filepath.Dir(d)
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// take deals with the lock a call could not create: retry when the call
// may run again (the lock went away or was removed as left behind), the
// E_STORE_LOCKED error to fail with, or neither for the lock of a git this
// lore runs under.
func take(ctx context.Context, path string) (bool, error) {
	deadline := time.Now().Add(Wait)
	for {
		now := time.Now()
		st := readLock(path, now)
		switch {
		case st.gone:
			return true, nil
		case st.holder.pid != 0 && ancestor(st.holder.pid):
			return false, nil
		case st.stale():
			removed, err := removeStaleLock(st)
			if err != nil {
				return false, lockErr(st, err)
			}
			if !removed {
				continue // it went or changed meanwhile: look again
			}
			say(ctx, fmt.Sprintf("removed %s: a git that ended without releasing it left it there (empty, %s old, no git runs in %s)", path, lockholder.Round(st.age), repoOfLock(path)))
			return true, nil
		case st.holder.pid == 0 || now.After(deadline):
			// no live holder to wait for: a lock with content, or one
			// lore cannot judge, stays for the person to look at
			return false, lockErr(st, nil)
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// removeStaleLock removes the lock st looked at, if it is still that same
// empty file with the same time; removed is false when it went or changed
// meanwhile (its git let go, or a new git took it), so nothing is said.
func removeStaleLock(st lockState) (removed bool, err error) {
	fi, err := os.Stat(st.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fi.Size() != 0 || !os.SameFile(fi, st.fi) || !fi.ModTime().Equal(st.fi.ModTime()) {
		return false, nil
	}
	if err := os.Remove(st.path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// lockErr is the error of a lock lore leaves in place: the file, its
// age and holder, and what the person does about it.
func lockErr(st lockState, cause error) *errs.Error {
	repo := repoOfLock(st.path)
	msg := fmt.Sprintf("git's lock file %s (%s old", st.path, lockholder.Round(st.age))
	if st.size == 0 {
		msg += ", empty"
	}
	msg += ")"
	var hint string
	switch {
	case st.holder.pid != 0:
		msg += fmt.Sprintf(" is held by `%s`, pid %d, still running after %s", st.holder.command, st.holder.pid, lockholder.Round(Wait))
		hint = fmt.Sprintf("wait for that git to end and run the command again; if it hangs, stop it (kill %d)", st.holder.pid)
	default:
		msg += " is in the way: git found it when it went to change " + repo
		hint = fmt.Sprintf("if no git command runs in %s, the lock was left by one that was stopped: remove it (rm %s) and run the command again", repo, shellQuote(st.path))
	}
	e := &errs.Error{Code: errs.StoreLocked, Message: msg, Hint: hint, KeepOnWrap: true}
	if cause != nil {
		e.Message += " and could not be removed"
		e.Cause = cause
	}
	return e
}

// say tells the person one line about a lock lore took over: through
// the run's notice when it has one (lockholder.WithNotice), else on stderr.
func say(ctx context.Context, line string) {
	if lockholder.Say(ctx, line) {
		return
	}
	_, _ = fmt.Fprintln(os.Stderr, "lore: "+line)
}

// shellQuote quotes p for a shell when it holds anything but plain path
// characters.
func shellQuote(p string) string {
	if strings.IndexFunc(p, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == '\\' || r == ':' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'))
	}) < 0 {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}
