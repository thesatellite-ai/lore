package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/adapters/gitlock"
	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/gitremote"
	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/model/errs"
)

// Environment every git call runs with (ported from
// saas/pkg/aicoder/gitref/git.go): a fixed locale so the messages this
// package reads are English, and no credential prompt, so a store that
// needs a login fails instead of hanging a command.
const (
	envLocale   = "LC_ALL=C"
	envNoPrompt = "GIT_TERMINAL_PROMPT=0"
)

// runner runs one git binary.
type runner struct {
	bin string
	// owned is true for the lore-owned store clone: commits there never
	// run hooks or signing configured for the person's own repos.
	owned bool
	// noHooks is a folder that does not exist, set as core.hooksPath in an
	// owned clone so no global hooks run inside it.
	noHooks string
	// routeArgs / routeEnv are the store clone's ssh route (WithRoute, Q5).
	routeArgs []string
	routeEnv  []string
	// accessNote is added to the error of a failed network call: the access
	// rule the remote is reached through (WithAccessNote); "" = none.
	accessNote string
	// remote is the store url origin points at (OpenClone), named in the
	// --trace line of a network call; "" when unknown.
	remote string
}

// tracedSubcommands are the git subcommands that reach the remote: the
// ones --trace prints (gitref.WithTracer, issue 15), so the host the call
// used (the setup's ssh alias) is visible. Local commands are not traced.
var tracedSubcommands = map[string]bool{"fetch": true, "push": true, "ls-remote": true, "clone": true, "pull": true}

// netRefusedExit is the exit status of a call the network switches refused
// (git's own status for a remote it could not reach).
const netRefusedExit = 128

// gitError is a git run that exited non-zero.
type gitError struct {
	cmd    string // the subcommand, never the arguments (they may hold a url)
	code   int
	stderr string
	// access names the access rule a network call went through ("" none).
	access string
}

// Error renders the subcommand, exit status and git's message, then the
// access rule the call went through.
func (e *gitError) Error() string {
	s := "git " + e.cmd + " exited " + strconv.Itoa(e.code) + ": " + strings.TrimSpace(e.stderr)
	if e.access != "" {
		s += " — " + e.access
	}
	return s
}

// exitCode returns the exit status of a failed git run; ok is false when
// git did not run at all (missing binary, cancelled context).
func exitCode(err error) (int, bool) {
	var ge *gitError
	if errors.As(err, &ge) {
		return ge.code, true
	}
	return 0, false
}

// stderrOf returns git's message of a failed run ("" otherwise).
func stderrOf(err error) string {
	var ge *gitError
	if errors.As(err, &ge) {
		return ge.stderr
	}
	return ""
}

// call is one git invocation.
type call struct {
	dir   string
	args  []string
	env   []string
	stdin []byte
	// bulk runs git itself, never gitfast, and keeps nothing of the
	// answer in gitfast's memo: a read of many objects at once (bulkBlobs),
	// which git's own delta cache answers many times faster than gitfast's
	// in-process inflate (bug hunt H-279, devco:D-1017: a first sync of a
	// 100k-commit store spent 92% of its CPU inflating row versions there)
	bulk bool
	// firstFetch is the first fetch of a clone that never fetched: it is
	// refused under LORE_OFFLINE and LORE_NO_FETCH but not under
	// LORE_NO_STORE_FETCH, which says the parent fetched the clones that
	// existed (devco:D-1104)
	firstFetch bool
}

// run runs git and returns stdout. A fetch, push or ls-remote whose
// connection never opened (gitremote.NeverConnected) is tried once more
// after gitremote.RetryPause (devco L-10 / L-12: one dropped ssh call on a
// flaky link made the store "offline" for the whole sync), unless the first
// try already took a connect timeout (gitremote.RetryAfter); the remote saw
// nothing, so the retry cannot apply a push twice.
//
// A call git refused because a lock file was in its way ("Unable to create
// '…/index.lock': File exists") goes to gitlock.Handle, which waits for a
// running git that holds it or removes one a git left behind, and the call
// runs again (bug hunt H-311): git fails such a call before it changes
// anything. A lock lore leaves in place fails the call with E_STORE_LOCKED
// naming the file.
func (r runner) run(ctx context.Context, c call) ([]byte, error) {
	for try := 1; ; try++ {
		out, err := r.runRetried(ctx, c)
		if err == nil || try >= gitlock.Tries {
			return out, err
		}
		retry, lerr := gitlock.Handle(ctx, c.dir, stderrOf(err), err)
		if lerr != nil {
			return out, lerr
		}
		if !retry {
			return out, err
		}
	}
}

// runRetried is run without the lock handling: one call, and its network
// retry.
func (r runner) runRetried(ctx context.Context, c call) ([]byte, error) {
	start := time.Now()
	out, err := r.runOnce(ctx, c)
	if err == nil || !retriedSubcommands[subcommand(c.args)] {
		return out, err
	}
	var ge *gitError
	if !errors.As(err, &ge) || ge.code == netRefusedExit || !gitremote.NeverConnected(ge.stderr) {
		return out, err
	}
	if !gitremote.RetryAfter(time.Since(start)) {
		return out, err // it already waited out a connect timeout (devco:U-6)
	}
	select {
	case <-ctx.Done():
		return out, err
	case <-time.After(gitremote.RetryPause):
	}
	return r.runOnce(ctx, c)
}

// retriedSubcommands are the network calls run retries once.
var retriedSubcommands = map[string]bool{"fetch": true, "push": true, "ls-remote": true}

// argsOf is the full git argument list of c: an owned clone's fixed
// config and the ssh route before the call's own arguments (runOnce and
// stream run the same command line for the same call).
func (r runner) argsOf(c call) []string {
	args := c.args
	if r.owned && subcommand(c.args) == "fetch" && partialCloneAt(c.dir) {
		// a blobless clone (devco:D-1001): new history comes with every
		// blob, so only blobs older than the clone are ever fetched on
		// demand (blobless.go)
		args = withNoFilter(args)
	}
	if r.owned {
		// core.autocrlf=false: row files are bytes lore hashes and
		// compares, never text to convert. Git for Windows defaults to
		// autocrlf=true, which checked rows out with CRLF, so a second
		// clone read other bytes than the first wrote.
		//
		// gc.auto=0 and maintenance.auto=false (devco:D-996): lore packs
		// its clones in its own pass (maintain.go), never git's detached
		// auto gc in the middle of a write; clones made before the clone
		// config held both get them here.
		args = append([]string{"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + r.noHooks, "-c", "core.autocrlf=false", "-c", ownDriverOff, "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)
	}
	if len(r.routeArgs) > 0 && r.routed(c) {
		args = append(append([]string(nil), r.routeArgs...), args...)
	}
	return args
}

// routed reports whether c goes through the store's ssh route (WithRoute):
// only a call that may reach the remote does. Why (devco:D-1112, bug hunt
// H-376): the route's options (`-c url.<alias>.insteadOf`, a credential
// helper, GIT_SSH_COMMAND) change nothing a local read prints, but a call
// carrying them is never answered by gitfast, so on a machine whose setup
// routes the team store every listing, blob read and ref read of every
// folder of it started its own git: ~400 processes for one leak check
// with an empty leak index, 15.7 s on a laptop.
func (r runner) routed(c call) bool {
	if len(r.routeArgs) == 0 && len(r.routeEnv) == 0 {
		return false
	}
	return reachesRemote(c)
}

// reachesRemote reports whether c may talk to the remote (or read the
// route's own options back): a network command, a config read that is
// not one plain key outside the route's keys, and in a blobless clone
// every command that may read a blob the clone lacks (git fetches it from
// the remote on its own) unless the call forbids that fetch.
func reachesRemote(c call) bool {
	sub := subcommand(c.args)
	switch {
	case localSubcommands[sub]:
		return false
	case sub == "config":
		return !plainConfigGet(c.args)
	case remoteSubcommands[sub]:
		return true
	}
	return partialCloneAt(c.dir) && !slices.Contains(c.env, noLazyFetchEnv)
}

// localSubcommands read refs, trees or the index only: no remote, and no
// blob a blobless clone could lack.
var localSubcommands = map[string]bool{
	"rev-parse": true, "symbolic-ref": true, "for-each-ref": true, "show-ref": true, "check-ref-format": true,
	"ls-tree": true, "ls-files": true, "merge-base": true, "update-ref": true,
}

// remoteSubcommands may reach the remote whatever the clone holds.
var remoteSubcommands = map[string]bool{
	"fetch": true, "push": true, "ls-remote": true, "clone": true, "pull": true,
	"remote": true, "submodule": true, "archive": true, "maintenance": true,
}

// plainConfigGet reports whether args read one config key with --get that
// no route option sets (url.*, credential.*, http.*, core.sshCommand): the
// answer is the same with the route or without it.
func plainConfigGet(args []string) bool {
	get, key := false, ""
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-c" || a == "-C":
			i++
		case a == "config":
		case a == "--get":
			get = true
		case a == "--local" || a == "--global" || a == "--show-scope" || a == "--includes":
		case strings.HasPrefix(a, "-"):
			return false
		case key != "":
			return false // a value or a second key
		default:
			key = strings.ToLower(a)
		}
	}
	if !get || key == "" {
		return false
	}
	for _, p := range []string{"url.", "credential.", "http.", "core.sshcommand"} {
		if strings.HasPrefix(key, p) {
			return false
		}
	}
	return true
}

// runOnce is one try of run.
func (r runner) runOnce(ctx context.Context, c call) ([]byte, error) {
	args := r.argsOf(c)
	// LORE_OFFLINE / LORE_NO_FETCH / LORE_NO_STORE_FETCH (gitenv.StoreNetRefused): the call is not
	// run, and answers as git does when the remote is not there
	refuse := gitenv.StoreNetRefused
	if c.firstFetch {
		refuse = gitenv.NetRefused
	}
	if why, refused := refuse(os.Environ(), c.args); refused {
		return nil, &gitError{cmd: gitenv.Subcommand(c.args), code: netRefusedExit, stderr: why}
	}
	// gitfast (devco:D-418): a read the process's Session answers from the
	// clone's files starts no git
	routed := r.routed(c)
	if !routed && !c.bulk {
		if rep, ok := gitfast.Try(ctx, c.dir, args, c.env, c.stdin); ok {
			if rep.Code != 0 {
				return rep.Out, &gitError{cmd: subcommand(c.args), code: rep.Code, stderr: rep.Stderr}
			}
			return rep.Out, nil
		}
	}
	// The Cmd is built directly rather than through exec.CommandContext:
	// r.bin is an absolute path resolved once by exec.LookPath (lookGit),
	// every argument is a separate argv entry built by this package (no
	// shell ever parses them), and cancellation is wired below.
	cmd := &exec.Cmd{Path: r.bin, Args: append([]string{r.bin}, args...), Dir: c.dir}
	cmd.Env = append(gitenv.Clean(os.Environ()), envLocale, envNoPrompt)
	if routed {
		cmd.Env = append(cmd.Env, r.routeEnv...)
	}
	cmd.Env = append(cmd.Env, c.env...)
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := runCancellable(ctx, cmd)
	if trace := gitref.TracerFrom(ctx); trace != nil && tracedSubcommands[subcommand(c.args)] {
		trace(gitref.TraceCall{Args: args, Remote: r.remote, Env: append(append([]string(nil), r.routeEnv...), c.env...), Took: time.Since(start), Err: err})
	}
	if !routed && !c.bulk {
		code, exited := 0, err == nil
		var ee *exec.ExitError
		if errors.As(err, &ee) && ctx.Err() == nil {
			code, exited = ee.ExitCode(), true
		}
		gitfast.Note(ctx, c.dir, args, c.env, c.stdin, stdout.Bytes(), code, exited)
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ctx.Err() == nil {
			ge := &gitError{cmd: subcommand(c.args), code: ee.ExitCode(), stderr: stderr.String()}
			if tracedSubcommands[ge.cmd] {
				ge.access = r.accessNote
			}
			return stdout.Bytes(), ge
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// runCancellable runs cmd and kills it when ctx ends first.
func runCancellable(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			// The kill can only fail when the process already exited, which
			// Wait below reports; there is nothing else to do with it.
			if kerr := cmd.Process.Kill(); kerr != nil {
				return
			}
		case <-done:
		}
	}()
	err := cmd.Wait()
	close(done)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// lookGit resolves the git program once, so every run uses one absolute
// path and a missing git fails clearly at open, not in the middle of a
// write.
func lookGit(bin string) (string, error) {
	p, err := exec.LookPath(bin)
	if err != nil {
		return "", GitMissingErr(err)
	}
	return p, nil
}

// GitMissingErr is the error of a git program that is not on PATH
// (devco:U-5): E_GIT_MISSING naming the folders searched, with the two
// fixes that exist. Before, it was E_INTERNAL "install git or pass its
// path", and no flag or variable takes a path.
func GitMissingErr(cause error) error {
	where := os.Getenv("PATH")
	if where == "" {
		where = "an empty PATH"
	}
	return errs.Wrap(errs.GitMissing, "lore needs git, and there is no git program on PATH (searched: "+where+")", cause).
		WithHint("install git, or put the folder that holds it on PATH, then run the command again")
}

// subcommand is the first non-option argument, for error messages.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-C" || args[i] == "-c":
			i++
		case !strings.HasPrefix(args[i], "-"):
			return args[i]
		}
	}
	return "?"
}

// trimmed is stdout without the trailing newline.
func trimmed(b []byte) string { return strings.TrimSpace(string(b)) }

// splitZ splits NUL-separated git output, dropping empty entries.
func splitZ(b []byte) []string {
	var out []string
	for p := range bytes.SplitSeq(b, []byte{0}) {
		if len(p) > 0 {
			out = append(out, string(p))
		}
	}
	return out
}
