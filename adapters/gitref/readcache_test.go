package gitref

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingGit counts the invocations that reach the real git, by their
// first argument (the subcommand), so a test can tell a cache hit from a run.
type countingGit struct {
	inner Git
	mu    sync.Mutex
	runs  map[string]int
}

func newCountingGit() *countingGit { return &countingGit{inner: Exec{}, runs: map[string]int{}} }

func (g *countingGit) Run(ctx context.Context, inv Invocation) ([]byte, error) {
	g.mu.Lock()
	if len(inv.Args) > 0 {
		g.runs[inv.Args[0]]++
	}
	g.mu.Unlock()
	return g.inner.Run(ctx, inv)
}

func (g *countingGit) count(sub string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runs[sub]
}

// cachedRepo opens a fresh normal repository through a ReadCache over a
// countingGit.
func cachedRepo(t *testing.T) (*Repo, *ReadCache, *countingGit) {
	t.Helper()
	plain := newRepo(t, kindNormal)
	counter := newCountingGit()
	cache := NewReadCache(counter)
	r, err := Open(context.Background(), plain.Dir(), cache)
	if err != nil {
		t.Fatal(err)
	}
	return r, cache, counter
}

// TestReadCacheAnswersRepeatedReadsOnce: the same read asked again runs git
// once (the per-row storm a lore operation makes), for a found ref, a
// missing ref (a non-zero exit is an answer too), a tree read and a
// symbolic-ref read.
func TestReadCacheAnswersRepeatedReadsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, counter := cachedRepo(t)
	const asks = 5
	for range asks {
		if _, ok, err := r.ResolveRef(ctx, "refs/heads/main"); err != nil || !ok {
			t.Fatalf("ResolveRef main = %v %v", ok, err)
		}
		if _, ok, err := r.ResolveRef(ctx, "refs/lore/live"); err != nil || ok {
			t.Fatalf("ResolveRef missing = %v %v", ok, err)
		}
		if _, ok, err := r.ResolveCommit(ctx, "refs/lore/nothing"); err != nil || ok {
			t.Fatalf("ResolveCommit missing = %v %v", ok, err)
		}
		if b, ok, err := r.ReadFile(ctx, "HEAD", "seed.txt"); err != nil || !ok || string(b) != "seed\n" {
			t.Fatalf("ReadFile = %q %v %v", b, ok, err)
		}
		if out, err := r.Run(ctx, Invocation{Args: []string{"symbolic-ref", "--quiet", "--short", "HEAD"}}); err != nil || strings.TrimSpace(string(out)) != "main" {
			t.Fatalf("symbolic-ref = %q %v", out, err)
		}
	}
	// two names checked, two refs listed, two rev-parses per ReadFile
	// round plus the missing commit (once each), one ls-tree, one cat-file
	want := map[string]int{"check-ref-format": 2, "for-each-ref": 2, "ls-tree": 1, "cat-file": 1, "symbolic-ref": 1}
	for sub, n := range want {
		if got := counter.count(sub); got != n {
			t.Errorf("%s ran %d times for %d asks, want %d", sub, got, asks, n)
		}
	}
	// Open's rev-parse, the missing commit and ReadFile's HEAD^{commit}
	if got := counter.count("rev-parse"); got != 3 {
		t.Errorf("rev-parse ran %d times, want 3", got)
	}
}

// TestReadCacheWriteDropsReads: a write through the cache (WriteRef moves a
// ref) makes every later read see it: the ref's new tip, the new tree, and
// a ref that did not exist before. check-ref-format answers are kept.
func TestReadCacheWriteDropsReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, counter := cachedRepo(t)
	const ref = "refs/lore/live"
	if _, ok, err := r.ResolveRef(ctx, ref); err != nil || ok {
		t.Fatalf("before: %v %v", ok, err)
	}
	if _, ok, err := r.ReadFile(ctx, ref, "a.txt"); err == nil || ok {
		t.Fatalf("before: the ref has no tree yet, got %v %v", ok, err)
	}
	for i, body := range []string{"one\n", "two\n"} {
		res, err := r.WriteRef(ctx, WriteRequest{Ref: ref, Changes: Changes{Put: map[string][]byte{"a.txt": []byte(body)}}, Message: "w", Signature: testSig})
		if err != nil || !res.Changed {
			t.Fatalf("write %d: %+v %v", i, res, err)
		}
		oid, ok, err := r.ResolveRef(ctx, ref)
		if err != nil || !ok || oid != res.New {
			t.Fatalf("after write %d: ResolveRef = %s %v %v, want %s", i, oid, ok, err, res.New)
		}
		b, ok, err := r.ReadFile(ctx, ref, "a.txt")
		if err != nil || !ok || string(b) != body {
			t.Fatalf("after write %d: ReadFile = %q %v %v, want %q", i, b, ok, err, body)
		}
	}
	if got := counter.count("check-ref-format"); got != 1 {
		t.Errorf("check-ref-format ran %d times, want 1 (its answer never goes stale)", got)
	}
}

// TestReadCacheInvalidate: a write made outside the cache (another
// process) is not seen until Invalidate, and is seen right after it.
func TestReadCacheInvalidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, cache, _ := cachedRepo(t)
	before, _, err := r.ResolveRef(ctx, "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	git(t, r.Dir(), "commit", "-q", "--allow-empty", "-m", "elsewhere")
	after := git(t, r.Dir(), "rev-parse", "refs/heads/main")
	if got, _, _ := r.ResolveRef(ctx, "refs/heads/main"); got != before {
		t.Fatalf("without Invalidate the answer is the cached one: got %s want %s", got, before)
	}
	cache.Invalidate()
	if got, _, _ := r.ResolveRef(ctx, "refs/heads/main"); got != after {
		t.Fatalf("after Invalidate: got %s want %s", got, after)
	}
}

// TestReadCacheAnswersAreCopies: a caller that changes the bytes it got
// back cannot change what the next caller gets.
func TestReadCacheAnswersAreCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, _ := cachedRepo(t)
	args := Invocation{Args: []string{"rev-parse", "HEAD"}}
	first, err := r.Run(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	want := string(first)
	for i := range first {
		first[i] = 'x'
	}
	second, err := r.Run(ctx, args)
	if err != nil || string(second) != want {
		t.Fatalf("second answer = %q %v, want %q", second, err, want)
	}
}

// TestReadCacheKeepsNoCancelledAnswer: a run whose context was cancelled
// is passed through and not remembered.
func TestReadCacheKeepsNoCancelledAnswer(t *testing.T) {
	t.Parallel()
	r, _, counter := cachedRepo(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	inv := Invocation{Args: []string{"rev-parse", "HEAD"}}
	if _, err := r.Run(cancelled, inv); err == nil {
		t.Fatal("a cancelled run must fail")
	}
	before := counter.count("rev-parse")
	if _, err := r.Run(context.Background(), inv); err != nil {
		t.Fatalf("the next run must run git and succeed: %v", err)
	}
	if counter.count("rev-parse") != before+1 {
		t.Fatal("the failed cancelled run was remembered")
	}
}

// gateGit holds the answer of the first for-each-ref until release is
// closed: git has already answered (the old state), and a test can run a
// write before that answer reaches the cache.
type gateGit struct {
	inner   Git
	entered chan struct{}
	release chan struct{}
	first   atomic.Bool
}

func (g *gateGit) Run(ctx context.Context, inv Invocation) ([]byte, error) {
	out, err := g.inner.Run(ctx, inv)
	// Only the first for-each-ref waits; the write's own reads pass.
	if len(inv.Args) > 0 && inv.Args[0] == "for-each-ref" && g.first.CompareAndSwap(false, true) {
		close(g.entered)
		<-g.release
	}
	return out, err
}

// TestReadCacheOverlappingReadIsNotKept: a read that started before a write
// and finished after it may carry the old answer, so it is returned but
// never stored; the next read runs git and sees the write.
func TestReadCacheOverlappingReadIsNotKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	plain := newRepo(t, kindNormal)
	gate := &gateGit{inner: Exec{}, entered: make(chan struct{}), release: make(chan struct{})}
	r, err := Open(ctx, plain.Dir(), NewReadCache(gate))
	if err != nil {
		t.Fatal(err)
	}
	// The held read lists the namespace, not the ref itself: the write's
	// own question about the ref would join a held read of that ref (one
	// git per question, H-398), and here git is held until after the write.
	const ref, space = "refs/lore/live", "refs/lore/"
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.ListRefs(ctx, space) // answered before the write, returned after it
	}()
	<-gate.entered
	res, err := r.WriteRef(ctx, WriteRequest{Ref: ref, Changes: Changes{Put: map[string][]byte{"a.txt": []byte("a")}}, Message: "w", Signature: testSig})
	if err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	<-done
	refs, err := r.ListRefs(ctx, space)
	if err != nil || refs[ref] != res.New {
		t.Fatalf("after the overlapping read: %v %v, want %s at %s", refs, err, ref, res.New)
	}
}

// TestReadCacheConcurrentUse: readers and writers on one cache at once
// (run with -race); every reader that starts after a write returned sees
// at least that write.
func TestReadCacheConcurrentUse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, _ := cachedRepo(t)
	const ref, writes, readers = "refs/lore/live", 6, 4
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, _, err := r.ResolveRef(ctx, ref); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for i := range writes {
		res, err := r.WriteRef(ctx, WriteRequest{Ref: ref, Changes: Changes{Put: map[string][]byte{"a.txt": []byte{byte('a' + i)}}}, Message: "w", Signature: testSig})
		if err != nil {
			t.Fatal(err)
		}
		if oid, _, err := r.ResolveRef(ctx, ref); err != nil || oid != res.New {
			t.Fatalf("write %d: read back %s %v, want %s", i, oid, err, res.New)
		}
	}
	close(stop)
	wg.Wait()
}

// TestReadCacheClassify pins which invocations are reads: anything not
// recognised is a write, so it can only make the cache drop answers.
func TestReadCacheClassify(t *testing.T) {
	t.Parallel()
	cases := []struct {
		inv  Invocation
		want readClass
	}{
		{Invocation{Args: []string{"check-ref-format", "refs/lore/live"}}, classPure},
		{Invocation{Args: []string{"for-each-ref", "--", "refs/lore/live"}}, classRead},
		{Invocation{Args: []string{"ls-tree", "-r", "HEAD"}}, classRead},
		{Invocation{Args: []string{"rev-parse", "--verify", "HEAD"}}, classRead},
		{Invocation{Args: []string{"cat-file", "--batch"}, Stdin: []byte("x\n")}, classRead},
		{Invocation{Args: []string{"merge-base", "a", "b"}}, classRead},
		{Invocation{Args: []string{"symbolic-ref", "--quiet", "--short", "HEAD"}}, classRead},
		{Invocation{Args: []string{"symbolic-ref", "HEAD", "refs/heads/x"}}, classWrite},
		{Invocation{Args: []string{"symbolic-ref", "-d", "HEAD"}}, classWrite},
		{Invocation{Args: []string{"symbolic-ref", "-m", "why", "HEAD", "refs/heads/x"}}, classWrite},
		{Invocation{Args: []string{"update-ref", "refs/lore/live", "x"}}, classWrite},
		{Invocation{Args: []string{"config", "--get", "user.email"}}, classPassthrough},
		{Invocation{Args: []string{"config", "--get-regexp", "^remote\\..*\\.url$"}}, classPassthrough},
		{Invocation{Args: []string{"config", "--global", "--get", "user.name"}}, classPassthrough},
		{Invocation{Args: []string{"config", "user.email", "a@example.test"}}, classWrite},
		{Invocation{Args: []string{"config", "--unset", "user.email"}}, classWrite},
		{Invocation{Args: []string{"config", "--add", "--get", "x.y", "z"}}, classWrite},
		{Invocation{Args: []string{"config", "--file", "other", "--get", "x.y"}}, classWrite},
		{Invocation{Args: []string{"log", "--format=%H", "HEAD"}}, classPassthrough},
		{Invocation{Args: []string{"log", "--output=f", "HEAD"}}, classWrite},
		{Invocation{Args: []string{"fetch", "origin"}}, classWrite},
		{Invocation{Args: []string{"rev-list", "--count", "refs/lore/live"}}, classPassthrough},
		{Invocation{Args: []string{"-c", "core.quotePath=false", "rev-list", "HEAD"}}, classPassthrough},
		{Invocation{Args: []string{"-c", "core.quotePath=false", "diff-tree", "--stdin", "-p"}}, classWrite},
		{Invocation{Args: []string{"diff-tree", "--output=f", "HEAD"}}, classWrite},
		{Invocation{Args: []string{"--no-optional-locks", "status", "--porcelain=v2"}}, classPassthrough},
		{Invocation{Args: []string{"--no-optional-locks", "for-each-ref", "refs/lore"}}, classRead},
		{Invocation{Args: []string{"--no-optional-locks", "update-ref", "refs/lore/live", "x"}}, classWrite},
		{Invocation{Args: []string{"--no-optional-locks"}}, classWrite},
		{Invocation{Args: []string{"remote", "get-url", "origin"}}, classPassthrough},
		{Invocation{Args: []string{"remote", "-v"}}, classPassthrough},
		{Invocation{Args: []string{"remote", "set-url", "origin", "x"}}, classWrite},
		{Invocation{Args: []string{"remote", "add", "origin", "x"}}, classWrite},
		{Invocation{Args: []string{"status", "--porcelain", "-z", "--", ".lore/data"}}, classPassthrough},
		{Invocation{Args: []string{"-c", "core.quotePath=false", "status", "--porcelain", "-z"}}, classPassthrough},
		{Invocation{Args: []string{"-c", "core.quotePath=false", "for-each-ref", "refs/lore"}}, classPassthrough},
		{Invocation{Args: []string{"-c", "core.quotePath=false", "update-ref", "refs/lore/live", "x"}}, classWrite},
		{Invocation{Args: []string{"-c", "core.quotePath=false"}}, classWrite},
		{Invocation{Args: []string{"diff", "--name-only", "-z", "--diff-filter=U"}}, classPassthrough},
		{Invocation{Args: []string{"diff", "--output=f", "HEAD"}}, classWrite},
		{Invocation{Args: []string{"ls-files", "-z", "--", ".lore/data"}}, classPassthrough},
		{Invocation{Args: []string{"check-ignore", "-q", "--", ".lore"}}, classPassthrough},
		{Invocation{Args: []string{"-C", "/elsewhere", "rev-parse", "HEAD"}}, classWrite},
		{Invocation{Args: []string{"rev-parse", "HEAD"}, Env: []string{"GIT_INDEX_FILE=x"}}, classWrite},
		{Invocation{}, classWrite},
	}
	for _, c := range cases {
		if got := classify(c.inv); got != c.want {
			t.Errorf("classify(%q env %q) = %d, want %d", c.inv.Args, c.inv.Env, got, c.want)
		}
	}
}

// TestReadCacheReadOnlyCommandsKeepAnswers: config reads and log run every
// time (their answers are never kept) and drop nothing, so the tree read
// before them is still answered from the cache after them. Before, each
// identity lookup or merged-check log in an operation wiped the cache and a
// 5,500-row repo's whole-tree ls-trees ran again per table read.
func TestReadCacheReadOnlyCommandsKeepAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, counter := cachedRepo(t)
	tree := Invocation{Args: []string{"ls-tree", "-r", "HEAD"}}
	for range 3 {
		if _, err := r.Run(ctx, tree); err != nil {
			t.Fatalf("ls-tree: %v", err)
		}
		if _, err := r.Run(ctx, Invocation{Args: []string{"config", "--get", "user.email"}}); err != nil {
			if _, exited := ExitCode(err); !exited {
				t.Fatalf("config --get: %v", err)
			}
		}
		if _, err := r.Run(ctx, Invocation{Args: []string{"log", "--format=%H", "HEAD"}}); err != nil {
			t.Fatalf("log: %v", err)
		}
	}
	if got := counter.count("ls-tree"); got != 1 {
		t.Errorf("ls-tree ran %d times, want 1 (config and log reads must not drop it)", got)
	}
	if got, want := counter.count("config"), 3; got != want {
		t.Errorf("config ran %d times, want %d (never answered from the cache)", got, want)
	}
	if got, want := counter.count("log"), 3; got != want {
		t.Errorf("log ran %d times, want %d (never answered from the cache)", got, want)
	}
	if _, err := r.Run(ctx, Invocation{Args: []string{"config", "lore.test", "x"}}); err != nil {
		t.Fatalf("config set: %v", err)
	}
	if _, err := r.Run(ctx, tree); err != nil {
		t.Fatalf("ls-tree: %v", err)
	}
	if got := counter.count("ls-tree"); got != 2 {
		t.Errorf("ls-tree ran %d times after a config write, want 2 (a write still drops it)", got)
	}
}

// holdGit holds every for-each-ref until release is closed, counting the
// ones that reached it, so a test can ask the same read from many
// goroutines while the first one is still running.
type holdGit struct {
	inner   Git
	release chan struct{}
	runs    atomic.Int32
}

func (g *holdGit) Run(ctx context.Context, inv Invocation) ([]byte, error) {
	if len(inv.Args) > 0 && inv.Args[0] == "for-each-ref" {
		g.runs.Add(1)
		<-g.release
	}
	return g.inner.Run(ctx, inv)
}

// holdLong is how long a test lets its goroutines reach git before it lets
// the held read finish: without the shared flight each of them is counted
// at once, with it they wait, so a slow machine can only make the test
// pass for the right reason.
const holdLong = 150 * time.Millisecond

// TestReadCacheSameReadAtOnceRunsGitOnce: a read asked by many goroutines
// while the first ask is still running starts one git, not one per asker.
// Before (H-398), how many of doctor's parallel readers missed together
// decided how many git processes ran: 7 for-each-ref on a 48-core machine,
// 22-24 on a 4-core runner for the same command, and its budget flaked.
func TestReadCacheSameReadAtOnceRunsGitOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	plain := newRepo(t, kindNormal)
	hold := &holdGit{inner: Exec{}, release: make(chan struct{})}
	r, err := Open(ctx, plain.Dir(), NewReadCache(hold))
	if err != nil {
		t.Fatal(err)
	}
	const askers = 8
	var wg sync.WaitGroup
	answers := make([]string, askers)
	for i := range askers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			oid, ok, err := r.ResolveRef(ctx, "refs/heads/main")
			if err != nil || !ok {
				t.Errorf("asker %d: %v %v", i, ok, err)
			}
			answers[i] = oid
		}()
	}
	time.Sleep(holdLong)
	close(hold.release)
	wg.Wait()
	if got := hold.runs.Load(); got != 1 {
		t.Errorf("for-each-ref ran %d times for %d askers at once, want 1", got, askers)
	}
	for i, a := range answers {
		if a != answers[0] || a == "" {
			t.Errorf("asker %d got %q, asker 0 %q", i, a, answers[0])
		}
	}
}

// TestReadCacheWaiterAsksAgainAfterInvalidate: an asker that joined a read
// still running when Invalidate came (another process moved a ref) is not
// handed that read's answer; it runs git itself and sees the new state.
func TestReadCacheWaiterAsksAgainAfterInvalidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	plain := newRepo(t, kindNormal)
	hold := &holdGit{inner: Exec{}, release: make(chan struct{})}
	cache := NewReadCache(hold)
	r, err := Open(ctx, plain.Dir(), cache)
	if err != nil {
		t.Fatal(err)
	}
	const ref = "refs/lore/live"
	leader := make(chan string, 1)
	go func() {
		oid, _, _ := r.ResolveRef(ctx, ref)
		leader <- oid
	}()
	for hold.runs.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	waiter := make(chan string, 1)
	go func() {
		oid, _, _ := r.ResolveRef(ctx, ref)
		waiter <- oid
	}()
	time.Sleep(holdLong)
	// the leader's git already answered "no such ref"; another process
	// writes the ref meanwhile and the owner invalidates
	res, err := plain.WriteRef(ctx, WriteRequest{Ref: ref, Changes: Changes{Put: map[string][]byte{"a.txt": []byte("a")}}, Message: "w", Signature: testSig})
	if err != nil {
		t.Fatal(err)
	}
	cache.Invalidate()
	close(hold.release)
	<-leader
	if got := <-waiter; got != res.New {
		t.Errorf("waiter got %q after the invalidate, want %s", got, res.New)
	}
}

// TestReadCacheStatusAndRevListKeepAnswers: rev-list and status (also
// behind -c overrides) run every time and drop nothing. Before (H-398), a
// doctor check's `rev-list --count` or `status` emptied the cache while
// other checks still read the live ref, so it was asked again.
func TestReadCacheStatusAndRevListKeepAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, counter := cachedRepo(t)
	for range 3 {
		if _, _, err := r.ResolveRef(ctx, "refs/heads/main"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Run(ctx, Invocation{Args: []string{"rev-list", "--count", "HEAD"}}); err != nil {
			t.Fatalf("rev-list: %v", err)
		}
		if _, err := r.Run(ctx, Invocation{Args: []string{"-c", "core.quotePath=false", "status", "--porcelain", "-z"}}); err != nil {
			t.Fatalf("status: %v", err)
		}
	}
	if got := counter.count("for-each-ref"); got != 1 {
		t.Errorf("for-each-ref ran %d times, want 1 (rev-list and status must not drop it)", got)
	}
	if got := counter.count("rev-list"); got != 3 {
		t.Errorf("rev-list ran %d times, want 3 (never answered from the cache)", got)
	}
}

// TestReadCacheForCheck: a cache made with ForCheck (a commit or push
// check) keeps plain rev-list answers until a write, as for-each-ref's
// (behind a -c override it still runs every time), and a diff-tree that
// writes no file drops nothing (H-401: each part of a commit or push check
// asked `rev-list HEAD --not --remotes` or `cat-file -e` again). Without
// ForCheck both stay as they were.
func TestReadCacheForCheck(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		inv          Invocation
		plain, check readClass
	}{
		{Invocation{Args: []string{"rev-list", "HEAD", "--not", "--remotes"}}, classPassthrough, classRead},
		{Invocation{Args: []string{"-c", "core.quotePath=false", "rev-list", "HEAD"}}, classPassthrough, classPassthrough},
		{Invocation{Args: []string{"diff-tree", "-r", "-z", "--name-only", "a", "b"}}, classWrite, classPassthrough},
		{Invocation{Args: []string{"-c", "core.quotePath=false", "diff-tree", "--stdin", "-p"}}, classWrite, classPassthrough},
		{Invocation{Args: []string{"diff-tree", "--output=f", "HEAD"}}, classWrite, classWrite},
		{Invocation{Args: []string{"update-ref", "refs/heads/x", "HEAD"}}, classWrite, classWrite},
	} {
		if got := classifyIn(c.inv, false); got != c.plain {
			t.Errorf("classify(%q) = %v, want %v", c.inv.Args, got, c.plain)
		}
		if got := classifyIn(c.inv, true); got != c.check {
			t.Errorf("classify(%q) for a check = %v, want %v", c.inv.Args, got, c.check)
		}
	}
	ctx := context.Background()
	plain := newRepo(t, kindNormal)
	counter := newCountingGit()
	r, err := Open(ctx, plain.Dir(), NewReadCache(counter, ForCheck()))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := r.Run(ctx, Invocation{Args: []string{"rev-list", "--count", "HEAD"}}); err != nil {
			t.Fatalf("rev-list: %v", err)
		}
		if _, err := r.Run(ctx, Invocation{Args: []string{"-c", "core.quotePath=false", "rev-list", "HEAD"}}); err != nil {
			t.Fatalf("rev-list behind -c: %v", err)
		}
	}
	if got := counter.count("rev-list"); got != 1 {
		t.Errorf("rev-list ran %d times, want 1 (kept until a write)", got)
	}
	if got := counter.count("-c"); got != 3 {
		t.Errorf("rev-list behind -c ran %d times, want 3 (never kept)", got)
	}
	head, _, err := r.ResolveRef(ctx, "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(ctx, Invocation{Args: []string{"update-ref", "refs/heads/other", head}}); err != nil {
		t.Fatalf("update-ref: %v", err)
	}
	if _, err := r.Run(ctx, Invocation{Args: []string{"rev-list", "--count", "HEAD"}}); err != nil {
		t.Fatalf("rev-list: %v", err)
	}
	if got := counter.count("rev-list"); got != 2 {
		t.Errorf("rev-list ran %d times after a write, want 2 (a write drops its kept answer)", got)
	}
}
