// Package teamharness drives the real lore binary the way a team of people
// and agents would, for the LORE_TEAM_SPEC.md end-to-end suite
// (tests/teame2e/team_e2e_*_test.go, build tag teame2e).
//
// One World is one isolated universe:
//
//   - a fake "GitHub": bare repositories under <root>/hosts/<host>/<owner>/<repo>.git,
//     reached through real URLs (https://github.com/acme/app, git@github.com:acme/app.git)
//     because every actor's ~/.gitconfig rewrites those prefixes with url.<path>.insteadOf.
//     Lore therefore sees the same remote URLs a real user has, which matters for org
//     resolution (F10 normalises remotes to host/owner/repo);
//   - actors (people and agent sessions), each with its own HOME, ~/.gitconfig,
//     ~/.lore/config.yaml, clock (LORE_NOW) and network state (Offline/Online);
//   - a git wrapper placed first on lore's PATH that logs every git command lore runs
//     (to count pushes) and can SIGKILL lore at a chosen git step (crash injection).
//
// Nothing here is hidden state: every path lives under t.TempDir(), the binary
// path is passed in, and no package-level variable is mutated except the two
// probe caches (clockguard.go and caps.go: one result per binary path, this
// process only).
package teamharness

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/thesatellite-ai/lore/tests/e2eenv"
	"github.com/thesatellite-ai/lore/tests/fakeexec"
)

// Environment variables the git wrapper reads. They are set per lore run by
// Clone.With / Actor env; the wrapper is a POSIX sh script (see wrapperScript).
const (
	// EnvGitLog is the file the wrapper appends "<actor>\t<args>" to for every git call.
	EnvGitLog = "LORE_TEAM_GITLOG"
	// EnvActorName labels wrapper log lines so tests can count one actor's pushes.
	EnvActorName = "LORE_TEAM_ACTOR"
	// EnvKillOn is a substring of a git command line; when matched the wrapper
	// SIGKILLs its parent (lore) to simulate a crash between two steps.
	EnvKillOn = "LORE_TEAM_KILL_ON"
	// EnvKillWhen is "before" (kill instead of running git) or "after" (run git, then kill).
	EnvKillWhen = "LORE_TEAM_KILL_WHEN"
	// EnvKillNth makes the kill fire on the nth match only (default 1).
	EnvKillNth = "LORE_TEAM_KILL_NTH"
	// EnvKillCounter is the file the wrapper uses to count matches across git calls.
	EnvKillCounter = "LORE_TEAM_KILL_COUNTER"
	// EnvRealGit is the absolute path of the real git the wrapper execs.
	EnvRealGit = "LORE_TEAM_REAL_GIT"
	// EnvPushClaims is lore's standing go-ahead to push claims and holds to
	// a code repo's remote (wire envPushClaims, D-15).
	EnvPushClaims = "LORE_PUSH_CLAIMS"
	// EnvAdminPush lets a push through the protected-main pre-receive hook,
	// the way a repo admin (or GitHub's merge button) can update main.
	EnvAdminPush = "LORE_TEAM_ADMIN_PUSH"
	// EnvStrict turns PENDING skips (feature not built yet) into failures.
	EnvStrict = "LORE_TEAM_STRICT"
	// EnvForce skips the capability probe and runs every test as if its
	// commands existed: for a feature session whose command is only partly
	// wired (help text not final yet), and for checking fixtures end to end.
	EnvForce = "LORE_TEAM_FORCE"
)

// Kill modes for EnvKillWhen.
const (
	KillBefore = "before"
	KillAfter  = "after"
)

// fakeHost is the only host the fake GitHub serves; every remote slug starts with it.
const fakeHost = "github.com"

// wrapperScript is the git shim lore finds first on PATH. It must stay POSIX
// sh (dash on Linux, bash on macOS) and must never alter git's behaviour other
// than the documented kill: arguments pass through unchanged via "$@".
const wrapperScript = `#!/bin/sh
if [ -n "$LORE_TEAM_GITLOG" ]; then
  printf '%s\t%s\n' "${LORE_TEAM_ACTOR:-?}" "$*" >> "$LORE_TEAM_GITLOG"
fi
if [ -n "$LORE_TEAM_KILL_ON" ]; then
  case " $* " in
    *"$LORE_TEAM_KILL_ON"*)
      n=0
      if [ -f "$LORE_TEAM_KILL_COUNTER" ]; then n=$(cat "$LORE_TEAM_KILL_COUNTER"); fi
      n=$((n + 1))
      echo "$n" > "$LORE_TEAM_KILL_COUNTER"
      if [ "$n" -eq "${LORE_TEAM_KILL_NTH:-1}" ]; then
        if [ "$LORE_TEAM_KILL_WHEN" = "after" ]; then
          "$LORE_TEAM_REAL_GIT" "$@"
        fi
        if [ -n "$FAKEEXEC_PARENT_PID" ]; then
          taskkill /F /PID "$FAKEEXEC_PARENT_PID" >/dev/null 2>&1
        else
          kill -9 "$PPID"
        fi
        exit 137
      fi
      ;;
  esac
fi
exec "$LORE_TEAM_REAL_GIT" "$@"
`

// protectedMainHook rejects pushes to refs/heads/main with GitHub's GH006
// wording (F5 treats that text as a protection refusal, not a race), unless
// EnvAdminPush is set by the pusher (the "merge button").
const protectedMainHook = `#!/bin/sh
if [ -n "$` + EnvAdminPush + `" ]; then exit 0; fi
while read old new ref; do
  if [ "$ref" = "refs/heads/main" ]; then
    echo "error: GH006: Protected branch update failed for refs/heads/main." >&2
    echo "error: Changes must be made through a pull request." >&2
    exit 1
  fi
done
exit 0
`

// World is one isolated team universe. Create it with New.
type World struct {
	// env are variables every actor of this world runs lore with (SetEnv),
	// before an actor's own overrides.
	env     []string
	T       testing.TB
	Root    string // everything lives under here
	Bin     string // the lore binary under test
	hosts   string // <Root>/hosts: the fake GitHub
	shimDir string // holds the git wrapper named "git"
	realGit string // absolute path of the real git
	gitLog  string // wrapper log file
	// lockTrace is the lock event file every lore process of the World
	// appends to (adapters/locktrace, loretest builds; lockrank.go reads it).
	lockTrace string
	// landDirect puts lore.landdirect true in every actor's ~/.gitconfig
	// (LandDirect).
	landDirect bool
}

// LandDirect makes every actor of this World opt in to landing straight
// on main (git config --global lore.landdirect true). The fake GitHub's
// remotes are network addresses, whose main lore otherwise lands through
// branch lore/land for a pull request (devco:D-1096); suites that test the
// landing itself on main (claims, ride-along, read-through) call it right
// after New, before any actor exists. Suites that test the route (stories
// O and H360) leave it off.
func (w *World) LandDirect() { w.landDirect = true }

// New creates a World for one test. bin is the lore binary to drive; an empty
// bin (the e2e binary is not built under -short) skips the test.
func New(t testing.TB, bin string) *World {
	t.Helper()
	if bin == "" {
		t.Skip("team e2e: no lore binary (skipped with -short)")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("team e2e needs git on PATH: %v", err)
	}
	if realGit, err = filepath.Abs(realGit); err != nil {
		t.Fatal(err)
	}
	if bin, err = filepath.Abs(bin); err != nil {
		t.Fatal(err)
	}
	// The temp folder with its links resolved, as lore and git report it:
	// macOS's /var is /private/var, and Windows names C:\Users\RUNNER~1
	// by its long name.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &World{
		T:         t,
		Root:      root,
		Bin:       bin,
		hosts:     filepath.Join(root, "hosts"),
		shimDir:   filepath.Join(root, "shim"),
		realGit:   realGit,
		gitLog:    filepath.Join(root, "git-calls.log"),
		lockTrace: filepath.Join(root, lockTraceName),
	}
	mustMkdir(t, w.hosts)
	mustMkdir(t, w.shimDir)
	WriteProgram(t, filepath.Join(w.shimDir, "git"), wrapperScript) // git.exe on Windows
	// Git hooks lore installs (pre-commit, post-commit, pre-push for the F6
	// ride-along) call plain `lore` from PATH; the binary under test is
	// built under another name (lore-team), so a `lore` link to it sits
	// first on PATH or hooks would run whatever lore the machine has.
	linkLore(t, bin, w.shimDir)
	return w
}

// linkLore puts a `lore` for bin in dir: a symlink, or on Windows a hard
// link named lore.exe (PATH finds only .exe names there; a fake program's
// shim finds its script by its own name, so the script is copied too). A
// hard link, not a copy: lore treats the `lore` PATH finds as itself only
// when it is the same file (os.SameFile), so with a copy every git hook's
// lore wrote another merge-driver program and fingerprint than the binary
// under test, and each run re-wired the clone.
func linkLore(t testing.TB, bin, dir string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		if err := os.Symlink(bin, filepath.Join(dir, loreName)); err != nil {
			t.Fatalf("link lore into the shim dir: %v", err)
		}
		return
	}
	base := strings.TrimSuffix(bin, filepath.Ext(bin))
	for _, ext := range []string{filepath.Ext(bin), ".sh", ".shell"} {
		if ext == filepath.Ext(bin) {
			if err := os.Link(bin, filepath.Join(dir, loreName+ext)); err == nil {
				parkLinkOnCleanup(t, bin, filepath.Join(dir, loreName+ext))
				continue
			}
		}
		b, err := os.ReadFile(base + ext)
		if err != nil {
			if ext == filepath.Ext(bin) {
				t.Fatalf("copy lore into the shim dir: %v", err)
			}
			continue // a real lore build has no script beside it
		}
		if err = os.WriteFile(filepath.Join(dir, loreName+ext), b, harnessExecMode); err != nil {
			t.Fatalf("copy lore into the shim dir: %v", err)
		}
	}
}

// parkLinkOnCleanup moves the hard link out of the test's folder before
// its TempDir is removed (cleanups run last-registered first). Windows
// refuses to delete any name of a program image that is running, and
// parallel tests run bin (the same file) all the time, so deleting the
// link failed every test's cleanup with "Access is denied"; renaming a
// running image is allowed. The link lands beside bin, on the same volume,
// and goes when bin's folder does.
func parkLinkOnCleanup(t testing.TB, bin, link string) {
	t.Cleanup(func() {
		trash := filepath.Join(filepath.Dir(bin), "parked-links")
		if err := os.MkdirAll(trash, 0o755); err != nil {
			t.Logf("park the lore link: %v", err)
			return
		}
		f, err := os.CreateTemp(trash, "lore-*"+filepath.Ext(link))
		if err != nil {
			t.Logf("park the lore link: %v", err)
			return
		}
		name := f.Name()
		_ = f.Close()
		if err := os.Rename(link, name); err != nil {
			t.Logf("park the lore link: %v", err)
		}
	})
}

// developerCredentials are the parent's variables that would let a test
// process act as the developer on a real host: the ssh agent (a git or
// ssh call to github.com would log in with the developer's keys) and the
// GitHub tokens gh and the API client read. A World never inherits them.
var developerCredentials = []string{"SSH_AUTH_SOCK", "SSH_AGENT_PID", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_CONFIG_DIR"}

// OSUser is the OS user name ($USER, %USERNAME%) of every simulated
// machine: the last step of lore's identity chain (`OS user` in whoami)
// names a person nothing else names by it. The World sets it instead of
// passing the parent's on, because a Go test binary drops the USER it
// inherited (wire, devco:D-908) and a bare shell (env -i, a service) has
// none: a journey of the OS-user fallback then saw the machine-id step
// instead, depending on the shell that ran it (H-173, devco:D-915). One
// name for every machine keeps what the parent's single USER gave before.
const OSUser = "tester"

// osUserEnv are the variables lore's OS-user step reads
// (identity.OSUserEnv); the World sets each to OSUser.
var osUserEnv = []string{"USER", "USERNAME"}

// baseEnv is the environment every process in the World starts from: the
// parent's environment minus anything that would leak the developer's own
// lore or git state (LORE_*, GIT_*, CI) or credentials (developerCredentials)
// into the test, plus fixed settings (HOME, PATH, the OS user OSUser).
func (w *World) baseEnv(home, actorName string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "LORE_") || strings.HasPrefix(k, "GIT_") || isCIMarker(k) || k == "HOME" || k == "PATH" || slices.Contains(developerCredentials, k) || slices.Contains(osUserEnv, k) {
			continue
		}
		env = append(env, kv)
	}
	// The gate's Go runtime settings for lore processes (LORE_E2E_GOENV, package e2eenv; the
	// variable itself is dropped above with every LORE_ one): they change what a lore process
	// costs, never what it does.
	env = append(env, e2eenv.LoreGoEnv()...)
	return append(append(env,
		"HOME="+home,
		"USERPROFILE="+home, // os.UserHomeDir on Windows
		"USER="+OSUser,
		"USERNAME="+OSUser,
		"PATH="+w.shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"NO_COLOR=1",
		"LORE_SYNC_QUIET=0",
		// Every simulated person is a human at a terminal unless the test
		// says otherwise (LORE_ACTOR, which wins over this, or an actor env
		// override, which comes later). Without it, a suite started from a
		// coding-agent session inherits that agent through agent detection
		// (the ancestor-process walk, AGENT_IDENTITY 6.1) and every write is
		// attributed to "alice via <tool>" instead of alice.
		"LORE_HUMAN=1",
		// LORE_NO_DETECT=1 (loretest builds only): agent detection sees
		// nothing, so whoami's agent line does not depend on where the run
		// starts either.
		"LORE_NO_DETECT=1",
		// LORE_PUSH_CLAIMS=1: every simulated person and agent has given the
		// standing go-ahead to push claims and holds to a code repo's
		// remote, as the suites written before D-15 expect (a claim there
		// otherwise needs --push). A test of the refusal unsets it with
		// Actor.SetEnv(EnvPushClaims, "0").
		EnvPushClaims+"=1",
		EnvRealGit+"="+w.realGit,
		EnvGitLog+"="+w.gitLog,
		EnvLockTrace+"="+w.lockTrace,
		EnvActorName+"="+actorName,
	), w.env...)
}

// SetEnv makes every actor of the world run lore with key=value (an
// actor's own SetEnv still wins): a suite-wide switch, such as the team
// suite's LORE_LAYER=off.
func (w *World) SetEnv(key, value string) { w.env = append(w.env, key+"="+value) }

// Git runs the real git (not the wrapper) for harness bookkeeping, with an
// isolated environment, and fails the test on error.
func (w *World) Git(dir string, args ...string) string {
	w.T.Helper()
	r := w.run(dir, w.baseEnv(w.Root, "harness"), w.realGit, args...)
	if r.Code != 0 {
		w.T.Fatalf("git %v in %s: exit %d\n%s%s", args, dir, r.Code, r.Stdout, r.Stderr)
	}
	return strings.TrimSpace(r.Stdout)
}

// TryGit runs the real git and returns its result without failing.
func (w *World) TryGit(dir string, args ...string) Result {
	w.T.Helper()
	return w.run(dir, w.baseEnv(w.Root, "harness"), w.realGit, args...)
}

// run executes one process and captures everything. A failure to start is a
// harness bug and fails the test; a non-zero exit is data.
func (w *World) run(dir string, env []string, name string, args ...string) Result {
	w.T.Helper()
	return w.runStdin(dir, env, nil, name, args...)
}

// runStdin is run with stdin fed to the process (nil: none).
func (w *World) runStdin(dir string, env []string, stdin io.Reader, name string, args ...string) Result {
	w.T.Helper()
	cmd := binCmd(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if name != w.Bin {
		err := cmd.Run()
		return w.finish(name, args, err, out.String(), errb.String(), cmd.ProcessState)
	}
	d := cmdTimeout()
	timedOut, err := runWithDeadline(cmd, d)
	if timedOut {
		// deadline.go: the dump names where this lore was stuck.
		w.T.Errorf("lore %s (in %s) ran over %s and was stopped; its goroutines:\n%s", strings.Join(args, " "), dir, d, errb.String())
	}
	return w.finish(name, args, err, out.String(), errb.String(), cmd.ProcessState)
}

// finish turns a process outcome into a Result; ps (nil when the process
// never ran) gives its CPU time.
func (w *World) finish(name string, args []string, err error, stdout, stderr string, ps *os.ProcessState) Result {
	w.T.Helper()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			w.T.Fatalf("start %s %v: %v", name, args, err)
		}
		code = ee.ExitCode()
	}
	r := Result{Args: args, Stdout: stdout, Stderr: stderr, Code: code}
	if ps != nil {
		r.CPU = ps.UserTime() + ps.SystemTime()
	}
	if name == w.Bin && code == 0 {
		r.Unbuilt = unbuiltCommand(args, stdout)
	}
	return r
}

// GitCalls returns the git command lines the wrapper saw from lore, optionally
// filtered to one actor ("" = all) and to lines containing every substring.
func (w *World) GitCalls(actor string, contains ...string) []string {
	w.T.Helper()
	b, err := os.ReadFile(w.gitLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		w.T.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		who, cmdline, ok := strings.Cut(line, "\t")
		if !ok || (actor != "" && who != actor) {
			continue
		}
		match := true
		for _, c := range contains {
			if !strings.Contains(cmdline, c) {
				match = false
				break
			}
		}
		if match {
			out = append(out, cmdline)
		}
	}
	return out
}

// CIMarkers are the environment variables that mark a CI run (coordinator
// answer 15:05, Q-stores-3): lore hides internal ids, store names and folders
// in its output when ANY of them is set. The harness strips them all from the
// parent environment so a suite run on a CI host behaves like a developer's
// terminal unless a test sets one on purpose.
var CIMarkers = []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "BUILDKITE", "CIRCLECI", "JENKINS_URL", "TF_BUILD", "BITBUCKET_BUILD_NUMBER"}

func isCIMarker(k string) bool {
	for _, m := range CIMarkers {
		if k == m {
			return true
		}
	}
	return false
}

// loreName is the command name lore's git hooks call through PATH.
const loreName = "lore"

// gitOptsWithValue are git's global options that take their value as the
// next word; the subcommand is the first word after them that is not an
// option. Kept to the ones lore and git itself pass.
var gitOptsWithValue = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
	"--namespace": true, "--config-env": true, "--exec-path": true,
}

// GitSubcommand returns the git subcommand of a logged command line
// ("-C /x push --porcelain origin" → "push"), or "" when there is none.
// Matching the subcommand, not a substring, keeps `remote get-url --push`
// and `config --get-regexp …pushurl` from counting as pushes.
func GitSubcommand(cmdline string) string {
	f := strings.Fields(cmdline)
	for i := 0; i < len(f); i++ {
		switch {
		case gitOptsWithValue[f[i]]:
			i++
		case strings.HasPrefix(f[i], "-"):
		default:
			return f[i]
		}
	}
	return ""
}

// GitSubcommandCalls returns actor's logged git command lines whose
// subcommand is sub ("push", "fetch", …); actor "" means every actor.
func (w *World) GitSubcommandCalls(actor, sub string) []string {
	w.T.Helper()
	var out []string
	for _, c := range w.GitCalls(actor) {
		if GitSubcommand(c) == sub {
			out = append(out, c)
		}
	}
	return out
}

// GitPushes is GitSubcommandCalls(actor, "push"): real pushes only.
func (w *World) GitPushes(actor string) []string {
	w.T.Helper()
	return w.GitSubcommandCalls(actor, "push")
}

// Modes of what the harness writes into its temp world: owner-only, since
// only the test process reads them; scripts also need the owner exec bit
// (git and the PATH shims exec them).
const (
	harnessDirMode  fs.FileMode = 0o750
	harnessFileMode fs.FileMode = 0o600
	harnessExecMode fs.FileMode = 0o700
)

func mustMkdir(t testing.TB, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, harnessDirMode); err != nil {
		t.Fatal(err)
	}
}

func writeExec(t testing.TB, path, body string) {
	t.Helper()
	WriteExecutable(t, path, body)
}

// WriteExecutable writes a script the test will exec (a git shim, a hook,
// a stand-in program), owner-only with the exec bit. The open-write-close
// holds syscall.ForkLock for reading, which every fork takes for writing:
// otherwise a child forked by a parallel test while the file is open for
// writing inherits that descriptor until its own exec, and running the
// script in that window fails with ETXTBSY ("text file busy"). Every
// parallel test that writes and then runs a script goes through here.
func WriteExecutable(t testing.TB, path, body string) {
	t.Helper()
	syscall.ForkLock.RLock()
	err := os.WriteFile(path, []byte(body), harnessExecMode)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
}

// WriteProgram writes a stand-in program (a git shim, a fake lore) that a
// test or lore runs by path or finds on PATH, and returns the path to run.
// On Unix it is WriteExecutable; on Windows, which runs no script as a
// program, tests/fakeexec writes path.exe beside the script. A git hook
// is not a program here: git runs hooks through its own sh, so hooks keep
// WriteExecutable.
func WriteProgram(t testing.TB, path, body string) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		WriteExecutable(t, path, body)
		return path
	}
	return fakeexec.Write(t, path, body, harnessExecMode)
}

func writeFile(t testing.TB, path, body string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(body), harnessFileMode); err != nil {
		t.Fatal(err)
	}
}

// binCmd builds the Cmd for one program run: name is the built lore binary
// (an absolute path) or a bare program name looked up on PATH, as
// exec.Command does; every argument is one argv entry and no shell parses
// them (P2-LINT-4). A failed lookup is left in Cmd.Err, so Start reports it.
func binCmd(name string, args ...string) *exec.Cmd {
	path := name
	var lookErr error
	if !strings.ContainsRune(name, filepath.Separator) {
		path, lookErr = exec.LookPath(name)
	}
	return &exec.Cmd{Path: path, Args: append([]string{name}, args...), Err: lookErr}
}
