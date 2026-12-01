package host

// live_lockwait_test.go — a command waiting for the live lock says whom it
// waits for, and a read holds the lock only for its fetch and integration
// (devco:D-1043, issue #226 item 4: silent 30 s waits on live.lock with
// several agent sessions in one clone).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/lockholder"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/store/memstore"
)

// lockLines collects the notice lines of a lock wait.
type lockLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *lockLines) say(s string) { l.mu.Lock(); l.lines = append(l.lines, s); l.mu.Unlock() }

func (l *lockLines) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// TestLiveLockWaitNamesTheHolder: a command that waits more than a second
// for the live lock says once which command holds it (its words, its pid,
// since when), then how long it waited; the holder's line is in the lock
// file while it holds it and gone once it lets go. Before, the wait was
// silent for up to 30 s.
func TestLiveLockWaitNamesTheHolder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, liveLockFile)
	holder, err := acquireLiveLock(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	h := lockholder.Read(path)
	if h.PID != os.Getpid() || h.Command == "" || h.Since.IsZero() {
		t.Fatalf("the holder's line in %s = %+v, want this process's pid, command and time", path, h)
	}
	var got lockLines
	ctx := lockholder.WithNotice(context.Background(), got.say)
	done := make(chan error, 1)
	go func() {
		l, err := acquireLiveLock(ctx, dir)
		if err == nil {
			err = l.release()
		}
		done <- err
	}()
	time.Sleep(lockholder.NoticeAfter + 500*time.Millisecond)
	if err := holder.release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	out := got.text()
	for _, want := range []string{
		"waiting for the live lock (" + path + ") held by `" + h.Command + "`, pid " + fmt.Sprint(os.Getpid()) + ", since ",
		"got the live lock after ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the wait said:\n%s\nwant a line with %q", out, want)
		}
	}
	if n := strings.Count(out, "waiting for"); n != 1 {
		t.Errorf("the waiting line came %d times, want once:\n%s", n, out)
	}
	if b, err := os.ReadFile(filepath.Clean(path)); err != nil || len(b) != 0 {
		t.Errorf("after the last release the lock file holds %q (%v), want it empty", b, err)
	}
}

// TestLiveLockShortWaitIsQuiet: a wait shorter than NoticeAfter (the normal
// queue of a busy clone) prints nothing.
func TestLiveLockShortWaitIsQuiet(t *testing.T) {
	dir := t.TempDir()
	holder, err := acquireLiveLock(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var got lockLines
	ctx := lockholder.WithNotice(context.Background(), got.say)
	done := make(chan error, 1)
	go func() {
		l, err := acquireLiveLock(ctx, dir)
		if err == nil {
			err = l.release()
		}
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := holder.release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if out := got.text(); out != "" {
		t.Errorf("a short wait said:\n%s", out)
	}
}

// TestLiveLockLeftByEndedHolder: a holder line in a free lock file belongs
// to a command that ended without letting go (killed): the next command
// takes the lock (the OS dropped it) and says whose it was; an older lore's
// "<pid> <time>" line, which it never cleared, says nothing.
func TestLiveLockLeftByEndedHolder(t *testing.T) {
	cases := map[string]struct {
		content string
		want    string
	}{
		"killed holder": {content: "4242 2026-01-02T03:04:05Z lore task add\n", want: "the live lock (%s) was left by `lore task add`, pid 4242, since "},
		"older lore":    {content: "9999999 2026-01-01T00:00:00Z\n"},
		"empty":         {},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, liveLockFile)
			if err := os.WriteFile(path, []byte(c.content), liveLockMode); err != nil {
				t.Fatal(err)
			}
			var got lockLines
			l, err := acquireLiveLock(lockholder.WithNotice(context.Background(), got.say), dir)
			if err != nil {
				t.Fatalf("a free lock with a leftover line was not taken: %v", err)
			}
			if h := lockholder.Read(path); h.PID != os.Getpid() {
				t.Errorf("after the take the lock file names %+v, want this process", h)
			}
			if err := l.release(); err != nil {
				t.Fatal(err)
			}
			out := got.text()
			if c.want == "" {
				if out != "" {
					t.Errorf("said %q, want nothing", out)
				}
				return
			}
			if want := fmt.Sprintf(c.want, path); !strings.Contains(out, want) || !strings.HasSuffix(out, "taken over") {
				t.Errorf("said %q, want %q … taken over", out, want)
			}
		})
	}
}

// TestLiveLockTimeoutNamesTheHolder: a wait that runs out names the command
// that kept the lock, not "another lore process".
func TestLiveLockTimeoutNamesTheHolder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, liveLockFile)
	if err := os.WriteFile(path, []byte("4242 2026-01-02T03:04:05Z lore rule approve\n"), liveLockMode); err != nil {
		t.Fatal(err)
	}
	other, err := tryLiveLock(path) // a holder that does not rewrite the line (a probe)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.release() }()
	msg := lockholder.Held("the live lock", path, liveLockTimeout, time.Now())
	if !strings.Contains(msg, "held by `lore rule approve`, pid 4242") || !strings.Contains(msg, "after 30s") {
		t.Errorf("the timeout says %q", msg)
	}
}

// TestReadLetsTheLiveLockGoAfterPrepare: a read holds the live lock for its
// fetch and integration only, so a command queued behind it waits for
// those, not for the read's whole run; a write keeps it to its finish (its
// push). A write a read run makes after all takes it back first.
func TestReadLetsTheLiveLockGoAfterPrepare(t *testing.T) {
	f := newLiveFixture(t)
	path := filepath.Join(f.s.stateDir, liveLockFile)
	if l, err := tryLiveLock(path); !errors.Is(err, errLiveLockBusy) {
		if l != nil {
			_ = l.release()
		}
		t.Fatalf("a write's session must hold the live lock until finish: %v", err)
	}
	f.s.release()

	h := f.s.h
	run := &liveRun{h: h, sessions: map[string]*liveSession{}, read: true}
	ctx := withRun(context.Background(), run)
	b := &liveBackend{inner: memstore.NewData().Open(store.OpenOptions{}), top: f.s.top, folder: f.b.folder}
	s := b.session(ctx)
	if s == nil || !s.read {
		t.Fatalf("no read session: %+v", s)
	}
	t.Cleanup(s.release)
	if s.lock != nil || !s.readUnlocked {
		t.Fatal("a read's session still holds the live lock after prepare")
	}
	l, err := tryLiveLock(path)
	if err != nil {
		t.Fatalf("another command cannot take the live lock while the read runs on: %v", err)
	}
	if err := l.release(); err != nil {
		t.Fatal(err)
	}
	if err := b.Write(ctx, []store.Change{{Row: ltRow(t, schema.TableTasks, ltTaskA, 1, "open work", false)}}); err != nil {
		t.Fatal(err)
	}
	if s.lock == nil {
		t.Fatal("a live write of a read run went to the ref without the live lock")
	}
	s.finish(ctx)
	if s.lock != nil {
		t.Fatal("finish kept the live lock")
	}
}
