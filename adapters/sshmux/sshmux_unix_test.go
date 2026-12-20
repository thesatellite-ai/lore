//go:build unix

package sshmux_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/sshmux"
	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/tests/fakeexec"
)

// fakeSSH plays OpenSSH for the program: -G prints a config for the host
// (FAKE_SSH_OWN=1 adds the person's own ControlMaster; an alias "work-*"
// names its own key), and a connection logs "handshake <host>" (waiting
// FAKE_SSH_RTT, then leaving a file at its ControlPath as ssh leaves its
// socket) or "shared <host>" when that file is there, with the options it
// got, then runs the remote command here.
const fakeSSH = `#!/bin/sh
g=; cp=; opts=
while [ $# -gt 0 ]; do
	case "$1" in
	-G) g=1; shift ;;
	-o) opts="$opts $2"; case "$2" in ControlPath=*) cp=${2#ControlPath=} ;; esac; shift 2 ;;
	-p|-i|-F|-l) shift 2 ;;
	-*) shift ;;
	*) host=$1; shift; break ;;
	esac
done
if [ -n "$g" ]; then
	printf 'host %s\nhostname example.org\nuser git\nport 22\n' "$host"
	case "$host" in work-*) echo "identityfile ~/.ssh/work" ;; esac
	[ -n "$FAKE_SSH_OWN" ] && echo "controlmaster auto"
	exit 0
fi
if [ -n "$cp" ] && [ -e "$cp" ]; then
	echo "shared $host$opts" >> "$FAKE_SSH_LOG"
else
	echo "handshake $host$opts" >> "$FAKE_SSH_LOG"
	sleep "${FAKE_SSH_RTT:-0}"
	[ -n "$cp" ] && : > "$cp"
fi
exec sh -c "$*"
`

type rig struct {
	t      *testing.T
	prog   string
	log    string
	socket string
	env    []string
}

// newRig prepares lore's program in a run folder of its own, with the fake
// as the only ssh on PATH.
func newRig(t *testing.T, env map[string]string) rig {
	t.Helper()
	root := shortTemp(t)
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	ssh := fakeexec.Write(t, filepath.Join(bin, "ssh"), fakeSSH, 0o755)
	get := func(k string) string { return env[k] }
	look := func(name string) (string, error) {
		if name != "ssh" {
			return "", errors.New("not found")
		}
		return ssh, nil
	}
	plan, err := sshmux.Prepare(filepath.Join(root, "run"), sshmux.Deps{Getenv: get, LookPath: look})
	if err != nil || plan.Program == "" {
		t.Fatalf("Prepare: %+v %v", plan, err)
	}
	return rig{t: t, prog: plan.Program, log: filepath.Join(root, "log"), socket: filepath.Dir(plan.Program),
		env: append(os.Environ(), "FAKE_SSH_LOG="+filepath.Join(root, "log"))}
}

// shortTemp is a temp folder short enough for a socket path (t.TempDir
// under a long TMPDIR is not).
func shortTemp(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "sm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// connect runs the program as git does for one connection to host.
func (r rig) connect(host string, extra ...string) {
	r.t.Helper()
	c := exec.Command(r.prog, "-o", "SendEnv=GIT_PROTOCOL", host, "true")
	c.Env = append(slices.Clone(r.env), extra...)
	if out, err := c.CombinedOutput(); err != nil {
		r.t.Fatalf("connection to %s: %v\n%s", host, err, out)
	}
}

// lines is the fake's log, one connection per line.
func (r rig) lines() []string {
	b, _ := os.ReadFile(r.log) // no file: no connection
	return strings.FieldsFunc(string(b), func(c rune) bool { return c == '\n' })
}

// handshakes counts the connections that opened one.
func handshakes(lines []string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "handshake ") {
			n++
		}
	}
	return n
}

// TestOneHandshakePerHost is devco:D-1151 (bug hunt H-412): every git call
// of a lore command started its own ssh and paid its own handshake. Through
// lore's program the calls to one host share one connection, also when
// they start at the same moment; two aliases of one host with different
// keys never share.
func TestOneHandshakePerHost(t *testing.T) {
	r := newRig(t, nil)
	for range 3 {
		r.connect("gh-acme")
	}
	if got := r.lines(); handshakes(got) != 1 || len(got) != 3 {
		t.Fatalf("three calls to one host: want 1 handshake of 3 connections, got\n%s", strings.Join(got, "\n"))
	}
	if got := r.lines()[0]; !strings.Contains(got, "ControlMaster=auto") || !strings.Contains(got, "ControlPersist="+sshmux.Persist) {
		t.Errorf("the first connection got no sharing options: %s", got)
	}
	r.connect("work-acme")
	if got := r.lines(); handshakes(got) != 2 {
		t.Errorf("an alias with its own key shared another alias's connection:\n%s", strings.Join(got, "\n"))
	}
}

// looseMkdir is a mkdir that never refuses a name that is there: uutils
// coreutils' mkdir (the default on newer Linux systems) answers two calls
// racing for one name with success for both, this one does it every time.
const looseMkdir = `#!/bin/sh
for a do
	case "$a" in -*) ;; *) [ -d "$a" ] || /bin/mkdir "$a" 2>/dev/null ;; esac
done
exit 0
`

// TestCallsStartedTogetherShareOne: lore fetches its stores at once, so
// the first calls to a host start together; they wait for the first one's
// connection instead of each opening one. The lock is the shell's own
// exclusive create, so a mkdir that does not refuse an existing folder
// (devco:D-1176, bug hunt H-437: uutils' mkdir gave two of four racing
// calls the lock, two handshakes) changes nothing.
func TestCallsStartedTogetherShareOne(t *testing.T) {
	loose := filepath.Join(shortTemp(t), "bin")
	if err := os.Mkdir(loose, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeexec.Write(t, filepath.Join(loose, "mkdir"), looseMkdir, 0o755)
	for name, path := range map[string]string{
		"system tools":               os.Getenv("PATH"),
		"a mkdir that never refuses": loose + string(os.PathListSeparator) + os.Getenv("PATH"),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			var wg sync.WaitGroup
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					r.connect("gh-acme", "FAKE_SSH_RTT=0.3", "PATH="+path)
				}()
			}
			wg.Wait()
			if got := r.lines(); handshakes(got) != 1 || len(got) != 4 {
				t.Fatalf("four calls at once: want 1 handshake of 4 connections, got\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

// TestPersonsOwnControlMasterWins: when the person's ssh config sets
// ControlMaster for the host, ssh runs with their settings only.
func TestPersonsOwnControlMasterWins(t *testing.T) {
	r := newRig(t, nil)
	r.connect("gh-acme", "FAKE_SSH_OWN=1")
	got := r.lines()
	if len(got) != 1 || strings.Contains(got[0], "Control") {
		t.Fatalf("the person's ControlMaster was overridden: %q", got)
	}
}

// TestStaleLockFallsThrough: after the shared connection died, a lock
// left by a killed connection more than a minute ago holds nobody: the
// next call opens a new shared connection at once. The lock is a file; a
// folder is the lock an older lore's program left.
func TestStaleLockFallsThrough(t *testing.T) {
	for _, kind := range []string{"file", "folder of an older lore"} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t, nil)
			r.connect("gh-acme")
			sockets, _ := filepath.Glob(filepath.Join(r.socket, "*-*"))
			if len(sockets) != 1 {
				t.Fatalf("want one socket, got %q", sockets)
			}
			if err := os.Remove(sockets[0]); err != nil { // the master is gone
				t.Fatal(err)
			}
			lock := sockets[0] + ".lock"
			var err error
			if kind == "file" {
				err = os.WriteFile(lock, nil, 0o600)
			} else {
				err = os.Mkdir(lock, 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-2 * time.Minute)
			if err := os.Chtimes(lock, old, old); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			r.connect("gh-acme")
			if took := time.Since(start); took > testtime.SpeedBar(5*time.Second) {
				t.Errorf("a stale lock held the call %s", took)
			}
			if got := r.lines(); handshakes(got) != 2 {
				t.Fatalf("after the master died the next call must open a new one:\n%s", strings.Join(got, "\n"))
			}
			if _, err := os.Stat(lock); !os.IsNotExist(err) {
				t.Errorf("the stale lock is still there: %v", err)
			}
		})
	}
}

// TestPrepareLeavesThePersonsSSH: a person's GIT_SSH_COMMAND or GIT_SSH,
// LORE_SSH_SHARE=0 and a missing ssh leave git's ssh as it is; lore's own
// program in GIT_SSH (a lore started by lore) is taken again.
func TestPrepareLeavesThePersonsSSH(t *testing.T) {
	root := shortTemp(t)
	run := filepath.Join(root, "run")
	ssh := fakeexec.Write(t, filepath.Join(root, "ssh"), fakeSSH, 0o755)
	look := func(string) (string, error) { return ssh, nil }
	own := filepath.Join(run, gitenv.SSHShareDir, gitenv.SSHShareProgram)
	for _, c := range []struct {
		env  map[string]string
		want string // the Why; "" = the program
	}{
		{map[string]string{"GIT_SSH_COMMAND": "ssh -i k"}, sshmux.WhyOwnCommand},
		{map[string]string{"GIT_SSH": "/opt/jump/ssh"}, sshmux.WhyOwnProgram},
		{map[string]string{sshmux.EnvSwitch: "0"}, sshmux.WhyOff},
		{map[string]string{sshmux.EnvSwitch: "off"}, sshmux.WhyOff},
		{map[string]string{"GIT_SSH": own}, ""},
		{nil, ""},
	} {
		plan, err := sshmux.Prepare(run, sshmux.Deps{Getenv: func(k string) string { return c.env[k] }, LookPath: look})
		if err != nil {
			t.Fatal(err)
		}
		if c.want == "" && plan.Program != own || c.want != "" && (plan.Program != "" || plan.Why != c.want) {
			t.Errorf("env %v: got %+v, want why %q", c.env, plan, c.want)
		}
	}
	nossh := func(string) (string, error) { return "", exec.ErrNotFound }
	if plan, _ := sshmux.Prepare(run, sshmux.Deps{Getenv: func(string) string { return "" }, LookPath: nossh}); plan.Program != "" {
		t.Errorf("no ssh on PATH: got %+v", plan)
	}
	if fi, err := os.Stat(filepath.Dir(own)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the program's folder must be private: %v %v", fi.Mode(), err)
	}
}

// TestLongHomeTakesAShortSocketFolder: a lore home too deep for a socket
// address puts the sockets in a private folder under the temp root, and
// with none short enough lore shares nothing (ssh would refuse the path).
func TestLongHomeTakesAShortSocketFolder(t *testing.T) {
	root := shortTemp(t)
	deep := filepath.Join(root, strings.Repeat("d", 90), "run")
	ssh := fakeexec.Write(t, filepath.Join(root, "ssh"), fakeSSH, 0o755)
	d := sshmux.Deps{Getenv: func(string) string { return "" }, LookPath: func(string) (string, error) { return ssh, nil }, TempRoots: []string{root}}
	plan, err := sshmux.Prepare(deep, d)
	if err != nil || plan.Program == "" {
		t.Fatalf("Prepare: %+v %v", plan, err)
	}
	b, _ := os.ReadFile(plan.Program)
	if !strings.Contains(string(b), "dir='"+root+"/lore-ssh-") {
		t.Errorf("sockets not under the temp root:\n%s", b)
	}
	d.TempRoots = []string{filepath.Join(root, strings.Repeat("t", 90)), "relative"}
	if plan, err := sshmux.Prepare(deep, d); err != nil || plan.Program != "" || plan.Why != sshmux.WhyNoSocketDir {
		t.Errorf("no short folder: got %+v %v", plan, err)
	}
}

// TestLoreSSHNamesOnlyLoresProgram: a probe counts every other GIT_SSH as
// the person's own.
func TestLoreSSHNamesOnlyLoresProgram(t *testing.T) {
	for v, want := range map[string]bool{
		"/home/alice/.lore/run/ssh-share/ssh": true,
		"/usr/bin/ssh":                        false,
		"/opt/ssh-share/plink":                false,
		"":                                    false,
	} {
		if got := gitenv.LoreSSH(v); got != want {
			t.Errorf("LoreSSH(%q) = %v, want %v", v, got, want)
		}
	}
}

// plainSSH is an ssh that is no OpenSSH: it knows no -G, takes it for any
// option, and runs whatever command follows the host.
const plainSSH = `#!/bin/sh
echo "args $*" >> "$FAKE_SSH_LOG"
while [ $# -gt 0 ]; do
	case "$1" in
	-o|-p) shift 2 ;;
	-*) shift ;;
	*) shift; break ;;
	esac
done
[ $# -gt 0 ] && exec sh -c "$*"
exit 255
`

// TestNoOpenSSHRunsTheCommandOnce: the program asks ssh -G with git's
// options and host only and no input, so an ssh without -G never runs
// git's command for the question (setupe2e's fake GitHub ran
// git-upload-pack on git's own input there), and the real call runs it
// once.
func TestNoOpenSSHRunsTheCommandOnce(t *testing.T) {
	root := shortTemp(t)
	ssh := fakeexec.Write(t, filepath.Join(root, "ssh"), plainSSH, 0o755)
	plan, err := sshmux.Prepare(filepath.Join(root, "run"), sshmux.Deps{Getenv: func(string) string { return "" }, LookPath: func(string) (string, error) { return ssh, nil }})
	if err != nil || plan.Program == "" {
		t.Fatalf("Prepare: %+v %v", plan, err)
	}
	log := filepath.Join(root, "log")
	ran := filepath.Join(root, "ran")
	c := exec.Command(plan.Program, "-o", "SendEnv=GIT_PROTOCOL", "-p", "2222", "git@gh-acme", "echo once >> "+ran)
	c.Env = append(os.Environ(), "FAKE_SSH_LOG="+log)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if b, _ := os.ReadFile(ran); string(b) != "once\n" {
		t.Errorf("git's command ran %q, want once", b)
	}
	b, _ := os.ReadFile(log)
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.Contains(l, "-G") && strings.Contains(l, "echo once") {
			t.Errorf("the -G question carried git's command: %s", l)
		}
		if strings.Contains(l, "-G") && !strings.HasSuffix(l, "-p 2222 git@gh-acme") {
			t.Errorf("the -G question lost git's options or host: %s", l)
		}
	}
}
