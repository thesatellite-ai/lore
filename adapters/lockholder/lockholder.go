// Package lockholder records who holds a lore lock and tells a waiting
// command about it (devco:D-1043, issue #226 item 4).
//
// Why: with several agent sessions in one clone a command could wait up to
// 30 s on .git/lore/live.lock (or the store lock's timeout) with no output at
// all, which looks like a hang. The holder now writes one line into the
// lock file it holds:
//
//	<pid> <RFC3339Nano since> <command words>
//
// (the first two fields are the store lock's holder line since v0.1.20, so
// `lore doctor`'s lock probe reads both), and a command that waits longer
// than NoticeAfter prints once, on stderr:
//
//	lore: waiting for the live lock (.git/lore/live.lock) held by `lore rule approve`, pid 4242, since 12:30:01 (3s ago)
//	lore: got the live lock after 4.2s
//
// The OS lock (flock, LockFileEx) still decides who holds it; the line only
// describes. A line left in a lock file that is free belongs to a holder
// that ended without releasing (killed): the next holder says so once.
package lockholder

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// NoticeAfter is how long a command waits for a lock before it says whom it
// waits for. Shorter waits are the normal queue of a busy clone and stay
// quiet.
const NoticeAfter = time.Second

// maxWords is how many command words a holder line keeps: the noun and verb
// (`lore rule approve`), never flag values, which may hold row text.
const maxWords = 3

// commandWord is a word that may describe a command: a noun or verb, never
// a flag, an id-like value or free text.
var commandWord = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Holder is one holder line, parsed.
type Holder struct {
	PID     int
	Since   time.Time
	Command string
}

// Known reports whether the line named a holder (a pid).
func (h Holder) Known() bool { return h.PID > 0 }

// Line is the holder line of this process, taken at now.
func Line(now time.Time) string {
	return fmt.Sprintf("%d %s %s\n", os.Getpid(), now.UTC().Format(time.RFC3339Nano), Command())
}

// Command is this process's command for a holder line: the program's base
// name and its first plain words (`lore rule approve`, `lore hook
// post-commit`), never a flag or a value.
func Command() string {
	return commandOf(os.Args)
}

// commandOf is Command over args.
func commandOf(args []string) string {
	if len(args) == 0 {
		return "lore"
	}
	name := strings.TrimSuffix(filepath.Base(args[0]), ".exe")
	if !commandWord.MatchString(strings.ToLower(name)) {
		name = "lore"
	}
	words := []string{name}
	for _, a := range args[1:] {
		if len(words) > maxWords || !commandWord.MatchString(a) {
			break
		}
		words = append(words, a)
	}
	return strings.Join(words, " ")
}

// Parse reads a holder line; a line without a pid (an empty file, a
// v0.1.17 lock, a hand edit) is the zero Holder.
func Parse(b []byte) Holder {
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) == 0 {
		return Holder{}
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil || pid <= 0 {
		return Holder{}
	}
	h := Holder{PID: pid}
	if len(f) > 1 {
		if at, terr := time.Parse(time.RFC3339Nano, f[1]); terr == nil {
			h.Since = at
		}
	}
	if len(f) > 2 {
		h.Command = strings.Join(f[2:], " ")
	}
	return h
}

// Read is the holder line in the lock file at path (zero when unreadable).
func Read(path string) Holder {
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return Holder{}
	}
	return Parse(b)
}

// Describe names h for a person: "`lore rule approve`, pid 4242, since
// 12:30:01 (3s ago)", or "another lore process (it does not say which: an
// older lore)" for an unknown holder.
func Describe(h Holder, now time.Time) string {
	if !h.Known() {
		return "another lore process (it does not say which: an older lore, or one that just took it)"
	}
	cmd := h.Command
	if cmd == "" {
		cmd = "lore"
	}
	s := fmt.Sprintf("`%s`, pid %d", cmd, h.PID)
	if !h.Since.IsZero() {
		s += fmt.Sprintf(", since %s (%s ago)", h.Since.Local().Format("15:04:05"), Round(now.Sub(h.Since)))
	}
	return s
}

// Round is a wait as a person reads it: whole seconds from 10 s on, one
// decimal below.
func Round(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	if d >= 10*time.Second {
		return d.Round(time.Second)
	}
	return d.Round(100 * time.Millisecond)
}

// Write replaces the content of f, a lock file this process holds, with its
// holder line.
func Write(f *os.File, now time.Time) error {
	return replace(f, Line(now))
}

// Clear empties f before the holder lets go of the lock, so a line left in
// a free lock file means its holder ended without releasing.
func Clear(f *os.File) error { return replace(f, "") }

// replace writes s as the whole content of f.
func replace(f *os.File, s string) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	if s == "" {
		return nil
	}
	_, err := f.WriteString(s)
	return err
}

// LeftBy reads the holder line of f, a lock file this process just took,
// before it writes its own: a known holder there ended without releasing.
func LeftBy(f *os.File) Holder {
	if _, err := f.Seek(0, 0); err != nil {
		return Holder{}
	}
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	return Parse(buf[:n])
}

// noticeKey carries a run's notice function on its context.
type noticeKey struct{}

// WithNotice returns ctx whose lock waits say what they wait for through
// say (one line, without a "lore:" prefix).
func WithNotice(ctx context.Context, say func(string)) context.Context {
	return context.WithValue(ctx, noticeKey{}, say)
}

// noticeFrom is ctx's notice function (nil: waits stay quiet, as in a
// library use with no person to tell).
func noticeFrom(ctx context.Context) func(string) {
	f, _ := ctx.Value(noticeKey{}).(func(string))
	return f
}

// Say tells the person line through ctx's notice function and reports
// whether there was one: a caller with a fact the person must hear (a lock
// it removed, bug hunt H-311) prints it some other way when there was none.
func Say(ctx context.Context, line string) bool {
	say := noticeFrom(ctx)
	if say == nil {
		return false
	}
	say(line)
	return true
}

// Wait follows one wait for a lock named what ("the live lock") at path:
// Tick once per poll says, once NoticeAfter has passed, whom it waits for;
// Got says how long it took when Tick said anything.
type Wait struct {
	say   func(string)
	what  string
	path  string
	start time.Time
	said  bool
	// Ahead, when set, counts the commands queued before this one.
	Ahead func() int
}

// Begin starts following a wait that began at start.
func Begin(ctx context.Context, what, path string, start time.Time) *Wait {
	return &Wait{say: noticeFrom(ctx), what: what, path: path, start: start}
}

// Tick says once, after NoticeAfter, who holds the lock.
func (w *Wait) Tick(now time.Time) {
	if w == nil || w.said || w.say == nil || now.Sub(w.start) < NoticeAfter {
		return
	}
	w.said = true
	line := fmt.Sprintf("waiting for %s (%s) held by %s", w.what, w.path, Describe(Read(w.path), now))
	if w.Ahead != nil {
		if n := w.Ahead(); n > 0 {
			line += fmt.Sprintf("; %d more %s before this one", n, plural(n, "command waits", "commands wait"))
		}
	}
	w.say(line)
}

// Got says how long the wait took, when Tick said it was waiting.
func (w *Wait) Got(now time.Time) {
	if w == nil || !w.said || w.say == nil {
		return
	}
	w.say(fmt.Sprintf("got %s after %s", w.what, Round(now.Sub(w.start))))
}

// SayLeft says once that the lock at path was left by h, a holder that
// ended without releasing it, and that this command took it over.
func SayLeft(ctx context.Context, what, path string, h Holder, now time.Time) {
	say := noticeFrom(ctx)
	// a line without command words is an older lore's ("<pid> <time>"),
	// which never cleared it on release: not a sign of a crash
	if say == nil || !h.Known() || h.Command == "" || h.PID == os.Getpid() {
		return
	}
	say(fmt.Sprintf("%s (%s) was left by %s, which ended without releasing it; taken over", what, path, Describe(h, now)))
}

// Held is the error text of a wait that ran out: who kept the lock.
func Held(what, path string, wait time.Duration, now time.Time) string {
	return fmt.Sprintf("%s (%s) is still held by %s after %s", what, path, Describe(Read(path), now), Round(wait))
}

// plural is one when n is 1, else many.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
