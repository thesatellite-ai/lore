package gitref

import (
	"context"
	"slices"
	"strings"
	"sync"
)

// ReadCache is a Git that remembers the answers of read-only git commands
// for one bounded scope (one lore operation on one repository), so code that
// asks the same question many times — "where is refs/lore/live?", "what is
// under .lore/data at HEAD?" — runs git once instead of once per row. One
// `lore resource import` of 40 rows asked those five questions about a
// thousand times each before this existed (~6000 git processes, ~18 s).
//
// What is cached, and for how long:
//
//   - check-ref-format: its answer depends on the name only, so it is kept
//     for the life of the cache.
//   - for-each-ref, ls-tree, rev-parse, cat-file, merge-base and the read
//     form of symbolic-ref (one name, no -d): kept until the next command
//     that is not one of these runs through the same cache (update-ref,
//     commit-tree, fetch, push, hash-object, config set, ...), or until
//     Invalidate. Anything not recognised as a read counts as a write, so a
//     new plumbing call can only make the cache drop more, never serve stale.
//   - log, rev-list, status, diff, ls-files, grep, check-ignore, ls-remote,
//     the read forms of remote (list, get-url) and of config (--get,
//     --get-all, --get-regexp, --list), also behind leading "-c name=value" overrides: run every
//     time and never kept, but they drop nothing either. Counting them as
//     writes made every identity or remote-url lookup and every
//     merged-check log wipe the cache mid-operation, so a 5,500-row list
//     re-ran its whole-tree ls-trees three times and doctor seventeen; a
//     `rev-list --count` or `status` in a doctor check dropped the live
//     ref's answer while other checks were still reading it (H-398).
//     A cache made with ForCheck keeps rev-list's answers too, and lets a
//     diff-tree run without dropping anything (see ForCheck).
//
// The same read asked by several goroutines at once runs git once: the
// later askers wait for the first one's answer (when no write moved the
// cache meanwhile). Without it, how many of a command's parallel readers
// missed together decided how many git processes ran, so the count
// depended on cores and scheduling: 7 for-each-ref on a 48-core machine,
// 22-24 on a 4-core CI runner for the same doctor (devco:D-1136).
//
// Invariant: after a write that went through this cache returns, no read
// answer from before it is served again. A read that overlapped a write
// is answered but not remembered. Writes made to the same repository by
// anything else (another process, another Git value, a hook) are not seen:
// the owner must call Invalidate at the points where those can happen (for
// lore: after taking the live lock), and must not keep a cache longer than
// one operation.
//
// Only answers from a git that ran to an exit status are kept (success or a
// plain non-zero exit such as "no such ref"); a missing git or a cancelled
// context is passed through and never remembered. Invocations with extra
// Env are neither cached nor treated as reads (they set identities, index
// files or dates, which writes do). Safe for concurrent use.
type ReadCache struct {
	inner Git
	// check: a cache made with ForCheck (see there).
	check bool

	mu sync.Mutex
	// pure holds answers that never go stale (check-ref-format).
	pure map[string]cachedAnswer
	// reads holds answers valid until the next write or Invalidate.
	reads map[string]cachedAnswer
	// gen moves on every write start, write end and Invalidate; a read
	// stores its answer only when gen did not move while it ran.
	gen uint64
	// writing counts writes in flight: no read is stored while one runs.
	writing int
	// flights are the reads running now, by key; a read asked again while
	// one runs at the same gen waits for its answer instead of starting a
	// second git (H-398).
	flights map[string]*flight
}

// flight is one read in progress: done closes once out/err are set and
// kept says whether they may be shared (git exited, no write overlapped).
type flight struct {
	gen  uint64
	done chan struct{}
	out  []byte
	err  error
	kept bool
}

// cachedAnswer is one remembered git result. out is never handed out
// directly (callers get a copy) so no caller can change another's answer.
type cachedAnswer struct {
	out []byte
	err error
}

// NewReadCache wraps inner (nil means Exec{}) with an empty cache. Make one
// per operation scope and pass it to Open; never share one across
// operations or keep it in a package variable.
func NewReadCache(inner Git, opts ...ReadCacheOption) *ReadCache {
	if inner == nil {
		inner = Exec{}
	}
	c := &ReadCache{inner: inner, pure: map[string]cachedAnswer{}, reads: map[string]cachedAnswer{}, flights: map[string]*flight{}}
	for _, o := range opts {
		o(c)
	}
	return c
}

// ReadCacheOption changes what a ReadCache keeps.
type ReadCacheOption func(*ReadCache)

// ForCheck makes a cache for a scope that only reads and ends with one
// check (lore's commit and push checks): rev-list answers are kept until
// the next write, like for-each-ref's, and a diff-tree that writes no file
// keeps what the cache holds. Each part of such a check asked the same
// `rev-list HEAD --not --remotes` or `cat-file -e` again, a diff-tree
// between them dropping the answers (bug hunt H-401). The default leaves
// rev-list live and lets a diff-tree drop everything: a revision range
// such as "HEAD --not --remotes" names no commit id, and a cache kept
// across a commit made outside it would answer with the old range.
func ForCheck() ReadCacheOption {
	return func(c *ReadCache) { c.check = true }
}

// Invalidate forgets every answer that depends on refs or objects, for a
// caller that knows the repository may have changed outside this cache
// (another process wrote while we waited for a lock).
func (c *ReadCache) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropReadsLocked()
}

// dropReadsLocked empties reads and moves gen; c.mu must be held.
func (c *ReadCache) dropReadsLocked() {
	c.gen++
	clear(c.reads)
}

// readClass says how long an invocation's answer may be kept.
type readClass int

const (
	// classWrite: not cached, and it drops every ref-dependent answer.
	classWrite readClass = iota
	// classPure: the answer depends on the arguments only.
	classPure
	// classRead: the answer depends on refs and objects; kept until the
	// next write.
	classRead
	// classPassthrough: a read whose answer is not kept (config can change
	// through a runner this cache never sees) but that writes nothing, so
	// it leaves every kept answer in place.
	classPassthrough
)

// genReads are the subcommands that only read refs, objects or repository
// paths whatever their flags.
var genReads = map[string]bool{
	"for-each-ref": true, "ls-tree": true, "rev-parse": true, "cat-file": true, "merge-base": true,
}

// passReads are the subcommands that never move a ref or write an object
// whatever their flags (status may refresh the index's stat data, which
// none of the kept answers depends on), so they leave kept answers in
// place; their own answers are not kept.
var passReads = map[string]bool{
	"rev-list": true, "status": true, "diff": true, "ls-files": true, "grep": true, "check-ignore": true, "ls-remote": true,
}

// classify sorts an invocation into classWrite, classPure, classRead or
// classPassthrough. Any Env and any global option before the subcommand
// other than "-c name=value" and "--no-optional-locks" (which only keeps a
// read from refreshing the index) make it a write ("-C" points git
// elsewhere).
// A read behind "-c" overrides is a passthrough: the override changes
// only how this one git prints, never what it writes, so it drops nothing,
// and its answer is not kept.
func classify(inv Invocation) readClass {
	return classifyIn(inv, false)
}

// classifyIn is classify; check is a cache made with ForCheck, where a
// plain rev-list is kept (classRead) and a diff-tree that writes no file
// runs without dropping anything (classPassthrough).
func classifyIn(inv Invocation, check bool) readClass {
	if len(inv.Args) == 0 || len(inv.Env) != 0 {
		return classWrite
	}
	args, overridden := inv.Args, false
	for len(args) > 0 && (args[0] == "--no-optional-locks" || len(args) >= 2 && args[0] == "-c") {
		if args[0] == "-c" {
			args, overridden = args[2:], true
			continue
		}
		args = args[1:]
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return classWrite
	}
	class := classifySub(args[0], args[1:])
	if check {
		switch {
		case args[0] == "rev-list" && class == classPassthrough && !overridden:
			class = classRead
		case args[0] == "diff-tree" && logReads(args[1:]):
			class = classPassthrough
		}
	}
	if overridden && class != classWrite {
		return classPassthrough
	}
	return class
}

// classifySub is classify for subcommand sub with arguments rest.
func classifySub(sub string, rest []string) readClass {
	switch {
	case sub == "check-ref-format":
		return classPure
	case genReads[sub]:
		return classRead
	case sub == "symbolic-ref" && symbolicRefReads(rest):
		return classRead
	case sub == "log" && logReads(rest), sub == "config" && configReads(rest), passReads[sub] && logReads(rest),
		sub == "remote" && remoteReads(rest):
		return classPassthrough
	}
	return classWrite
}

// logReads reports whether log's (or another printing command's)
// arguments only print (no --output file).
func logReads(args []string) bool {
	for _, a := range args {
		if a == "--output" || strings.HasPrefix(a, "--output=") {
			return false
		}
	}
	return true
}

// configReadFlags are the config options that only read; any other option
// (--unset, --add, --replace-all, --edit, ...) or a plain "key value" set
// leaves the call a write.
var configReadFlags = map[string]bool{
	"--get": true, "--get-all": true, "--get-regexp": true, "--get-urlmatch": true, "--list": true, "-l": true,
}

// configReadScopes are the options that only pick which file a read looks
// at or how it prints, allowed beside a read flag.
var configReadScopes = map[string]bool{
	"--global": true, "--system": true, "--local": true, "--worktree": true, "--null": true, "-z": true,
	"--name-only": true, "--show-origin": true, "--show-scope": true, "--includes": true, "--no-includes": true,
	"--bool": true, "--int": true, "--path": true, "--type=bool": true, "--type=int": true, "--type=path": true,
}

// configReads reports whether config's arguments are one read flag plus
// read-only options and names (no write option, no -f/--file whose name a
// later argument would carry).
func configReads(args []string) bool {
	read := false
	for _, a := range args {
		switch {
		case configReadFlags[a]:
			read = true
		case configReadScopes[a]:
		case strings.HasPrefix(a, "-"):
			return false
		}
	}
	return read
}

// remoteReads reports whether `git remote` with args only prints: the
// list (no arguments, -v) or a url (get-url); add, set-url, remove and the
// rest change config or refs (H-401).
func remoteReads(args []string) bool {
	switch {
	case len(args) == 0:
		return true
	case len(args) == 1 && (args[0] == "-v" || args[0] == "--verbose"):
		return true
	}
	return args[0] == "get-url"
}

// symbolicRefReads reports whether symbolic-ref's arguments ask a question
// (one name, no delete) rather than set or delete a symbolic ref.
func symbolicRefReads(args []string) bool {
	names := 0
	for _, a := range args {
		switch {
		case a == "-d" || a == "--delete" || a == "-m":
			return false
		case strings.HasPrefix(a, "-"):
		default:
			names++
		}
	}
	return names == 1
}

// cacheKey identifies an invocation: directory, arguments and stdin, each
// separated by a byte git never puts in an argument.
func cacheKey(inv Invocation) string {
	var b strings.Builder
	b.WriteString(inv.Dir)
	for _, a := range inv.Args {
		b.WriteByte(0)
		b.WriteString(a)
	}
	b.WriteByte(0)
	b.WriteByte(0)
	b.Write(inv.Stdin)
	return b.String()
}

// Run implements Git.
func (c *ReadCache) Run(ctx context.Context, inv Invocation) ([]byte, error) {
	class := classifyIn(inv, c.check)
	switch class {
	case classWrite:
		return c.runWrite(ctx, inv)
	case classPassthrough:
		return c.inner.Run(ctx, inv)
	}
	key := cacheKey(inv)
	c.mu.Lock()
	table := c.reads
	if class == classPure {
		table = c.pure
	}
	if a, ok := table[key]; ok {
		c.mu.Unlock()
		return slices.Clone(a.out), a.err
	}
	gen, writing := c.gen, c.writing
	if f, ok := c.flights[key]; ok && writing == 0 && (class == classPure || f.gen == gen) {
		c.mu.Unlock()
		if out, shared, err := f.wait(ctx); shared || ctx.Err() != nil {
			return out, err
		}
		// the first asker's answer could not be shared: ask git ourselves
		return c.inner.Run(ctx, inv)
	}
	f := &flight{gen: gen, done: make(chan struct{})}
	if writing == 0 {
		c.flights[key] = f
	}
	c.mu.Unlock()

	out, err := c.inner.Run(ctx, inv)
	keep := rememberable(ctx, err)
	c.mu.Lock()
	if keep && (class == classPure || (writing == 0 && c.writing == 0 && c.gen == gen)) {
		table[key] = cachedAnswer{out: slices.Clone(out), err: err}
		f.out, f.err, f.kept = slices.Clone(out), err, true
	}
	if c.flights[key] == f {
		delete(c.flights, key)
	}
	c.mu.Unlock()
	close(f.done)
	return out, err
}

// wait returns the flight's answer once it is in, a copy for this caller.
// shared is false when the answer may not be handed on (git did not run
// to an exit, or a write overlapped it); a ctx that ends first returns its
// error.
func (f *flight) wait(ctx context.Context) (out []byte, shared bool, err error) {
	select {
	case <-f.done:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	if !f.kept {
		return nil, false, nil
	}
	return slices.Clone(f.out), true, f.err
}

// runWrite runs a write and drops the ref-dependent answers both before it
// starts (no read stored meanwhile can predate it) and after it ends.
func (c *ReadCache) runWrite(ctx context.Context, inv Invocation) ([]byte, error) {
	c.mu.Lock()
	c.writing++
	c.dropReadsLocked()
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.writing--
		c.dropReadsLocked()
		c.mu.Unlock()
	}()
	return c.inner.Run(ctx, inv)
}

// rememberable reports whether a result may be kept: git ran and exited
// (zero or not) and the context was not cancelled meanwhile.
func rememberable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if err == nil {
		return true
	}
	_, exited := ExitCode(err)
	return exited
}
