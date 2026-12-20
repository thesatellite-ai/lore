// Package sshmux makes the git network calls of one lore command share one
// ssh connection per host (devco:D-1151, bug hunt H-412).
//
// Why: a lore command reaches its git hosts through several git calls (the
// org lookup's fetch of each store, the store syncs' pushes, the code
// repo's live fetch, the probes), and each git call starts its own ssh. On
// a laptop each ssh handshake took 1.3-3.9 s, so `lore sync` with nothing
// new took 16-26 s while the build server, whose remotes are local
// folders, never saw it.
//
// How: Prepare writes a small sh program named ssh under the lore home
// (<home>/run/ssh-share/ssh) and the caller puts its path in GIT_SSH for
// the command. git prefers GIT_SSH_COMMAND and core.sshCommand to GIT_SSH,
// so a person's own ssh command (a jump-host wrapper, a key script) and
// lore's own key route (GIT_SSH_COMMAND with -i) are left exactly as they
// were. For each connection the program asks ssh for the host's config
// (`ssh -G`, the person's ~/.ssh/config, an alias of the access rule
// included) and:
//
//   - when that config sets ControlMaster or ControlPath, runs ssh as it is
//     (the person's own sharing wins);
//   - else adds -o ControlMaster=auto, a ControlPath named by a checksum of
//     the host's whole resolved config (two aliases of one host with
//     different keys never share a connection: %C would hash only host,
//     port and user) and -o ControlPersist=60s.
//
// The first connection to a host opens the shared one; a connection to the
// same host started meanwhile (lore fetches its stores at once) waits for
// it, at most 15 s, then goes on by itself. A stale socket is ssh's to
// handle: it removes it and opens a new connection, or connects plainly.
// The shared connection is not closed when the command ends: it serves
// the next lore command or git hook within 60 s and then ends by itself
// (ControlPersist), so a commit's hooks right after a sync pay no
// handshake. LORE_SSH_SHARE=0 turns it off; on Windows it is off (its
// OpenSSH has no ControlMaster).
package sshmux

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/model/errs"
)

// EnvSwitch turns the shared connection off when it is "0", "off", "no"
// or "false" (any case).
const EnvSwitch = "LORE_SSH_SHARE"

// Persist is how long a shared connection outlives its last use.
const Persist = "60s"

// sockPathMax bounds a socket path: sun_path holds 104 bytes on darwin and
// 108 on linux; ssh binds "<path>.<16 random characters>" first and
// renames it, so the path itself stays 17 shorter.
const sockPathMax = 100 - 17

// sockNameMax is the longest socket name the program makes: cksum's
// "<crc>-<bytes>" (10 + 1 + up to 6 digits) and ".lock".
const sockNameMax = 10 + 1 + 6 + 5

// Plan is what Prepare decided: Program is the GIT_SSH value to set, or
// empty when lore leaves git's ssh as it is, and Why says which reason.
type Plan struct {
	Program string
	Why     string
}

// Reasons a Plan leaves git's ssh alone.
const (
	WhyOff         = "turned off (" + EnvSwitch + ")"
	WhyWindows     = "not on Windows"
	WhyOwnCommand  = "the person's own GIT_SSH_COMMAND"
	WhyOwnProgram  = "the person's own GIT_SSH"
	WhyNoSSH       = "no ssh on PATH"
	WhyNoSocketDir = "no folder short enough for a socket"
)

// Deps are Prepare's ways into the process (tests replace them).
type Deps struct {
	Getenv   func(string) string
	LookPath func(string) (string, error)
	// TempRoots are the folders, in order, a socket folder falls back to
	// when the lore home's path is too long for a socket (the system's
	// temp folder, then /tmp): the first one short enough is taken.
	TempRoots []string
}

// Prepare writes lore's ssh program under runDir (the lore home's run
// folder) and returns its path, or a Plan with no Program when git's ssh
// stays as it is. Only a failure to write the program is an error; the
// caller then runs without sharing.
func Prepare(runDir string, d Deps) (Plan, error) {
	switch {
	case off(d.Getenv(EnvSwitch)):
		return Plan{Why: WhyOff}, nil
	case runtime.GOOS == "windows":
		return Plan{Why: WhyWindows}, nil
	case strings.TrimSpace(d.Getenv("GIT_SSH_COMMAND")) != "":
		return Plan{Why: WhyOwnCommand}, nil
	}
	if v := strings.TrimSpace(d.Getenv(gitenv.EnvGitSSH)); v != "" && !gitenv.LoreSSH(v) {
		return Plan{Why: WhyOwnProgram}, nil
	}
	dir := filepath.Join(runDir, gitenv.SSHShareDir)
	real, err := realSSH(d.LookPath, dir)
	if err != nil {
		return Plan{Why: WhyNoSSH}, nil //nolint:nilerr // no ssh: git fails its own way, lore adds nothing
	}
	if err := ownDir(dir); err != nil {
		return Plan{}, err
	}
	sockDir, ok := socketDir(dir, d.TempRoots)
	if !ok {
		return Plan{Why: WhyNoSocketDir}, nil
	}
	prog := filepath.Join(dir, gitenv.SSHShareProgram)
	if err := writeIfChanged(prog, Script(real, sockDir)); err != nil {
		return Plan{}, err
	}
	return Plan{Program: prog}, nil
}

// off reports whether v turns the sharing off.
func off(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "off", "no", "false":
		return true
	}
	return false
}

// realSSH is the ssh lore's program runs: the first ssh on PATH that is not
// lore's own program (a lore started by lore has it first on no PATH, but a
// person may have put the run folder there).
func realSSH(lookPath func(string) (string, error), own string) (string, error) {
	p, err := lookPath("ssh")
	if err != nil {
		return "", err
	}
	if filepath.Dir(p) == own {
		return "", errs.New(errs.NotFound, "sshmux: the only ssh on PATH is lore's own program")
	}
	return p, nil
}

// socketDir is the folder the shared sockets live in: the program's own
// folder when a socket path in it fits, else <root>/lore-ssh-<uid> in the
// first of roots where it fits (checked to be this account's own, mode
// 0700). A folder with white
// space, a quote, a backslash or a percent sign is never used: ssh reads
// -o ControlPath=<path> as a config line and expands % in it.
func socketDir(dir string, roots []string) (string, bool) {
	if fits(dir) {
		return dir, true
	}
	for _, root := range roots {
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		alt := filepath.Join(root, fmt.Sprintf("lore-ssh-%d", os.Getuid()))
		if fits(alt) && ownDir(alt) == nil {
			return alt, true
		}
	}
	return "", false
}

// fits reports whether a socket in dir stays under sockPathMax and dir is
// safe to name in an ssh config line.
func fits(dir string) bool {
	return len(dir)+1+sockNameMax <= sockPathMax && !strings.ContainsAny(dir, " \t\n\"'\\%#")
}

// writeIfChanged writes text to path (mode 0700) unless it holds it already,
// through a temporary file and a rename, so a lore starting git at the
// same moment never runs half a program.
func writeIfChanged(path, text string) error {
	if b, err := os.ReadFile(path); err == nil && bytes.Equal(b, []byte(text)) {
		return nil
	}
	// no fork of this process may inherit the open file: a later exec of
	// the program would fail "text file busy" (tests/fakeexec says how)
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ssh-*")
	if err != nil {
		return errs.FileIO("write", path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone after the rename; left only by a failure
	if _, err := tmp.WriteString(text); err != nil {
		_ = tmp.Close()
		return errs.FileIO("write", path, err)
	}
	if err := tmp.Chmod(0o700); err != nil {
		_ = tmp.Close()
		return errs.FileIO("write", path, err)
	}
	if err := tmp.Close(); err != nil {
		return errs.FileIO("write", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return errs.FileIO("write", path, err)
	}
	return nil
}

// Script is the sh program for real (the ssh it runs) and sockDir (where
// the shared sockets live). Exported for the tests that run it against a
// fake ssh.
func Script(real, sockDir string) string {
	return `#!/bin/sh
# Written by lore: the ssh of lore's own git calls. It shares one ssh
# connection per host (ControlMaster) unless your ssh config sets
# ControlMaster or ControlPath for the host. Safe to delete: lore writes it
# again. LORE_SSH_SHARE=0 turns it off.
ssh=` + shQuote(real) + `
dir=` + shQuote(sockDir) + `
# ssh -G with git's options and host only: never the command git asks the
# host to run, and no input (an ssh that is no OpenSSH, with no -G, must
# not run git's command twice)
config() {
	host= val=
	for a do
		shift
		[ -n "$host" ] && continue
		if [ -n "$val" ]; then
			val=
		else
			case "$a" in
			-[BbcDEeFIiJLlmOoPpQRSWw]) val=1 ;;
			-?*) ;;
			*) host=$a ;;
			esac
		fi
		set -- "$@" "$a"
	done
	[ -n "$host" ] && "$ssh" -G "$@" </dev/null 2>/dev/null
}
cfg=$(config "$@") || exec "$ssh" "$@"
case "$cfg" in
*"controlpath "* | *"controlmaster true"* | *"controlmaster yes"* | *"controlmaster auto"* | *"controlmaster ask"*)
	exec "$ssh" "$@" ;;
esac
# one socket per resolved config: an alias with its own key never shares
# another alias's connection
sock="$dir/$(printf '%s\n' "$cfg" | cksum | tr ' ' '-')"
if [ ! -e "$sock" ]; then
	# a lock left by a connection that died more than a minute ago (a
	# folder: the lock of a program written by an older lore)
	find "$sock.lock" -prune -mmin +1 \( -type d -exec rmdir {} \; -o -exec rm -f {} \; \) 2>/dev/null
	# the lock is a file the shell itself creates with noclobber (one
	# exclusive open): mkdir is no lock, uutils' mkdir tells two callers
	# racing for one name that both made it (bug hunt H-437)
	if (set -C && : >"$sock.lock") 2>/dev/null; then
		"$ssh" -o ControlMaster=auto -o "ControlPath=$sock" -o ControlPersist=` + Persist + ` "$@"
		rc=$?
		rm -f "$sock.lock"
		exit $rc
	fi
	# another connection to this host is opening the shared one: wait for
	# it (at most 15 s), then go on either way
	n=0
	while [ ! -e "$sock" ] && [ -e "$sock.lock" ] && [ "$n" -lt 300 ]; do
		sleep 0.05
		n=$((n + 1))
	done
fi
exec "$ssh" -o ControlMaster=auto -o "ControlPath=$sock" -o ControlPersist=` + Persist + ` "$@"
`
}

// shQuote single-quotes s for sh.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
