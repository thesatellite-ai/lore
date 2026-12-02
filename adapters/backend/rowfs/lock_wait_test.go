package rowfs

// lock_wait_test.go — a writer waiting for the store lock says whom it
// waits for, and a wait that runs out names the holder (devco:D-1043).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/lockholder"
	"github.com/thesatellite-ai/lore/model/errs"
)

func TestStoreLockWaitNamesTheHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	holder, err := acquireFile(context.Background(), path, time.Second, lockQueue{})
	if err != nil {
		t.Fatal(err)
	}
	h := lockholder.Read(path)
	if h.PID != os.Getpid() || h.Command == "" {
		t.Fatalf("the store lock's holder line = %+v, want this process's pid and command", h)
	}
	var mu sync.Mutex
	var lines []string
	ctx := lockholder.WithNotice(context.Background(), func(s string) { mu.Lock(); lines = append(lines, s); mu.Unlock() })

	// a wait that runs out names the holder
	_, err = acquireFile(ctx, path, lockholder.NoticeAfter+300*time.Millisecond, lockQueue{})
	if !errs.Has(err, errs.StoreLocked) || !strings.Contains(err.Error(), fmt.Sprintf("held by `%s`, pid %d", h.Command, os.Getpid())) {
		t.Fatalf("the timed-out wait: %v", err)
	}
	// a wait that ends says how long it took
	done := make(chan error, 1)
	go func() {
		l, err := acquireFile(ctx, path, 10*time.Second, lockQueue{})
		if err == nil {
			err = l.release()
		}
		done <- err
	}()
	time.Sleep(lockholder.NoticeAfter + 300*time.Millisecond)
	if err := holder.release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	out := strings.Join(lines, "\n")
	mu.Unlock()
	if n := strings.Count(out, "waiting for the store lock ("+path+") held by `"+h.Command+"`"); n != 2 {
		t.Errorf("want one waiting line per wait (2), got %d:\n%s", n, out)
	}
	if !strings.Contains(out, "got the store lock after ") {
		t.Errorf("no 'got the store lock after' line:\n%s", out)
	}
}
