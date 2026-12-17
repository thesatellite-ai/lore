package gitfast

import (
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestPackReadsRunAtOnce is devco:D-1129 (bug hunt H-391): the object
// store's lock was held for the whole read of an object, inflate and pack
// reads included, so the readers of a cache built from nothing (several
// goroutines reading one clone's row files) inflated one object at a time.
// Two reads of different packed objects must be inside an inflate at the
// same time, and every read still returns git's bytes.
func TestPackReadsRunAtOnce(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir())
	gitT(t, root, "init", "-q", "-b", "main", work)
	gitT(t, work, "config", "user.name", "Alice Example")
	gitT(t, work, "config", "user.email", "alice@example.com")
	const files = 8
	want := map[string]string{}
	for i := range files {
		body := "{\"id\": \"widget-" + strconv.Itoa(i) + "\", \"title\": \"a widget of demo-app\"}\n"
		name := "row" + strconv.Itoa(i) + ".json"
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		gitT(t, work, "add", name)
		want[name] = body
	}
	gitT(t, work, "commit", "-q", "-m", "widgets")
	gitT(t, work, "repack", "-a", "-d", "-q")
	ids := map[string]string{}
	for name := range want {
		ids[name] = gitT(t, work, "rev-parse", "HEAD:"+name)
	}
	s := New()
	defer s.Close()
	r := s.repoFor(work)
	if r == nil {
		t.Fatal("no repository read")
	}
	objs, err := r.objects()
	if err != nil {
		t.Fatal(err)
	}
	// every inflate waits (up to a bound) until two are inside at once
	var inside, most atomic.Int32
	both := make(chan struct{})
	var once sync.Once
	inflateHook = func() {
		n := inside.Add(1)
		defer inside.Add(-1)
		if n > most.Load() {
			most.Store(n)
		}
		if n >= 2 {
			once.Do(func() { close(both) })
		}
		select {
		case <-both:
		case <-time.After(2 * time.Second):
		}
	}
	defer func() { inflateHook = nil }()
	var wg sync.WaitGroup
	errc := make(chan string, files)
	for name, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o, err := objs.read(id)
			if err != nil {
				errc <- name + ": " + err.Error()
				return
			}
			if string(o.data) != want[name] {
				errc <- name + ": read " + strconv.Quote(string(o.data)) + ", git has " + strconv.Quote(want[name])
			}
		}()
	}
	wg.Wait()
	close(errc)
	for e := range errc {
		t.Error(e)
	}
	if most.Load() < 2 {
		t.Fatalf("reads of %d packed objects from %d goroutines inflated one at a time (most at once: %d): the store's lock is held across the inflate", files, files, most.Load())
	}
}
