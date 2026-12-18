package wire

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/adapters/gitlock"
	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/model/errs"
)

// gitRun is one git invocation of this package (live-ref reads, marker and
// migration commits). Why wire runs git itself instead of through the git
// backend: these are repo-level reads of refs/lore/live and one-off commits
// of files the backend does not own (store markers, lore-org.yaml).
type gitRun struct {
	dir   string   // working directory ("" = the process's)
	env   []string // extra KEY=VALUE entries on top of the process's environment (see gitEnv)
	args  []string // git arguments, one argv entry each
	stdin []byte   // fed to git's standard input (nil: none)
	// outInErr adds git's trimmed stdout to a failure's text, for a
	// command whose verdict is on stdout: `git push --porcelain` prints
	// "[rejected] (fetch first)" there and only "failed to push some refs"
	// on stderr, so a caller reading the error would miss the rejection.
	outInErr bool
}

// output runs g and returns its stdout. A failure is E_INTERNAL carrying
// git's first argument and trimmed stderr (never the whole argv, which may
// hold a commit subject or paths the caller already names).
//
// The Cmd is built directly rather than through exec.CommandContext: the
// binary is the absolute path exec.LookPath resolved, every argument is a
// separate argv entry built by this package (no shell parses them), and
// runCancellable kills the process when ctx ends.
//
// A git refused because a lock file was in its way goes to gitlock.Handle
// (bug hunt H-311): a lock a git left behind is removed and git runs
// again; one lore leaves in place fails E_STORE_LOCKED naming the file.
func (g gitRun) output(ctx context.Context) ([]byte, error) {
	if c, ok := ctx.Value(gitReadsKey{}).(*gitref.ReadCache); ok {
		return g.throughReads(ctx, c)
	}
	return g.run(ctx)
}

// run is output without a scope's read cache: one git, retried past a
// lock file git left behind.
func (g gitRun) run(ctx context.Context) ([]byte, error) {
	for try := 1; ; try++ {
		out, err := g.outputOnce(ctx)
		if err == nil || try >= gitlock.Tries {
			return out, err
		}
		retry, lerr := gitlock.Handle(ctx, g.dir, err.Error(), err)
		if lerr != nil {
			return out, lerr
		}
		if !retry {
			return out, err
		}
	}
}

// outputOnce is one run of output.
func (g gitRun) outputOnce(ctx context.Context) ([]byte, error) {
	bin, err := exec.LookPath(git.DefaultBinary)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "wire: git is not installed", err)
	}
	if why, refused := gitenv.NetRefused(os.Environ(), g.args); refused {
		return nil, errs.New(errs.Offline, why) // LORE_OFFLINE / LORE_NO_FETCH: not run
	}
	cmd := &exec.Cmd{Path: bin, Args: append([]string{bin}, g.args...), Dir: g.dir, Env: gitEnv(g.env)}
	if g.stdin != nil {
		cmd.Stdin = bytes.NewReader(g.stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// gitfast (devco:D-418): a read the Session answers starts no git; a
	// non-zero status is a quiet "no" (git printed nothing either)
	if rep, ok := gitfast.Try(ctx, g.dir, g.args, g.env, g.stdin); ok {
		if rep.Code != 0 {
			return nil, errs.Wrap(errs.Internal, "wire: git "+gitfast.FirstArg(g.args)+": "+rep.Stderr, &gitfast.ExitError{Code: rep.Code})
		}
		return rep.Out, nil
	}
	rerr := runCancellable(ctx, cmd)
	code, exited := 0, rerr == nil
	var ee *exec.ExitError
	if errors.As(rerr, &ee) && ctx.Err() == nil {
		code, exited = ee.ExitCode(), true
	}
	gitfast.Note(ctx, g.dir, g.args, g.env, g.stdin, stdout.Bytes(), code, exited)
	if rerr != nil {
		sub := ""
		if len(g.args) > 0 {
			sub = g.args[0]
		}
		msg := strings.TrimSpace(stderr.String())
		if g.outInErr {
			msg = strings.TrimSpace(msg + "\n" + strings.TrimSpace(stdout.String()))
		}
		return nil, errs.Wrap(errs.Internal, "wire: git "+sub+": "+msg, rerr)
	}
	return stdout.Bytes(), nil
}

// gitReadsKey is the context key of withGitReads.
type gitReadsKey struct{}

// withGitReads is ctx with one gitref.ReadCache for every gitRun under it
// (kept until ctx ends: the caller's scope). A leak check (lore check
// leaks, the commit-msg and pre-commit checks, the pre-push check) asks
// the client repo the same questions from several parts: the commits it
// counts as history (historyBases: HEAD, the remote refs, two rev-lists)
// for the secret history, the added lines and the known text, each part
// asking git again (bug hunt H-401: 6 of a pre-commit check's 40 git
// processes with LORE_GIT_FAST=0 were repeats). Only a scope that does
// not change the repository behind gitRun's back may carry it: every
// write that runs through gitRun goes through the cache and drops what it
// kept, but a write made any other way (the git backend, another process)
// is not seen. A ctx already carrying one is returned as it is.
func withGitReads(ctx context.Context) context.Context {
	if _, ok := ctx.Value(gitReadsKey{}).(*gitref.ReadCache); ok {
		return ctx
	}
	return context.WithValue(ctx, gitReadsKey{}, gitref.NewReadCache(gitRunGit{}, gitref.ForCheck()))
}

// throughReads runs g through the scope's read cache c. A leading
// "-C <dir>" with no dir is moved into the directory (the same git), so
// liveGit's reads are kept too instead of counting as writes. outInErr
// changes the error text a result is given with, so such a call bypasses
// the cache and, as it may write (git push), drops what it kept.
func (g gitRun) throughReads(ctx context.Context, c *gitref.ReadCache) ([]byte, error) {
	if g.outInErr {
		c.Invalidate()
		defer c.Invalidate()
		return g.run(ctx)
	}
	dir, args := g.dir, g.args
	if dir == "" && len(args) >= 2 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	return c.Run(ctx, gitref.Invocation{Dir: dir, Args: args, Env: g.env, Stdin: g.stdin})
}

// gitRunGit is gitRun as a gitref.Git: the git a scope's read cache runs
// on a miss and for every write.
type gitRunGit struct{}

// Run implements gitref.Git.
func (gitRunGit) Run(ctx context.Context, inv gitref.Invocation) ([]byte, error) {
	return gitRun{dir: inv.Dir, args: inv.Args, env: inv.Env, stdin: inv.Stdin}.run(ctx)
}

// runCancellable starts cmd and kills it when ctx ends first; it returns
// ctx's error in that case, else cmd's.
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
			// A failed kill means the process already exited; Wait reports it.
			_ = cmd.Process.Kill()
		case <-done:
		}
	}()
	err := cmd.Wait()
	close(done)
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	return err
}

// gitEnv is the child environment of a gitRun: this process's environment
// without the repository-locating variables a git hook exports, so g.dir
// alone names the repository (logic/gitenv, issue #6), then extra. extra is
// appended after the clean, so a caller that means one of those variables
// (a temporary GIT_INDEX_FILE) still gets it.
func gitEnv(extra []string) []string {
	return append(gitenv.Clean(os.Environ()), extra...)
}
