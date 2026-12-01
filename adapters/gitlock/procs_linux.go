//go:build linux

package gitlock

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// gitsAlive finds a git process whose working folder is repo or a folder
// in it (git runs in the folder it works on, `-C` included), from /proc;
// one this lore runs under comes first.
// known is false when /proc cannot be read: the caller then cannot tell
// a held lock from a left one.
func gitsAlive(repo string) (gitProcess, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return gitProcess{}, false
	}
	repo = filepath.Clean(repo)
	var found gitProcess
	for _, e := range entries {
		pid, perr := strconv.Atoi(e.Name())
		if perr != nil || pid == os.Getpid() {
			continue
		}
		dir := filepath.Join("/proc", e.Name())
		comm, cerr := os.ReadFile(filepath.Join(dir, "comm")) // #nosec G304 -- a /proc entry
		if cerr != nil || !strings.HasPrefix(strings.TrimSpace(string(comm)), "git") {
			continue
		}
		cwd, lerr := os.Readlink(filepath.Join(dir, "cwd"))
		if lerr != nil || (cwd != repo && !strings.HasPrefix(cwd, repo+string(filepath.Separator))) {
			continue
		}
		cmd := procCommand(dir)
		if readOnlyGit[strings.TrimPrefix(cmd, "git ")] {
			continue // a reader (a read server's long-lived cat-file) takes no lock
		}
		if ancestor(pid) {
			// the git whose hook runs this lore: its lock is its own, and
			// it decides (take leaves it), whatever other git also runs
			return gitProcess{pid: pid, command: cmd}, true
		}
		if found.pid == 0 {
			found = gitProcess{pid: pid, command: cmd}
		}
	}
	return found, true
}

// ancestor reports whether pid is this process or one of its parents: a
// git whose hook runs this lore (a pre-commit hook inside `git commit`)
// holds the index for its own commit, which lore must neither wait for nor
// report as in the way.
func ancestor(pid int) bool {
	for p, n := os.Getpid(), 0; p > 1 && n < 64; n++ {
		if p == pid {
			return true
		}
		raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(p), "stat")) // #nosec G304 -- a /proc entry
		if err != nil {
			return false
		}
		// "pid (comm) state ppid ...": comm may hold spaces, so read after the last ')'
		s := string(raw)
		f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(f) < 2 {
			return false
		}
		if p, err = strconv.Atoi(f[1]); err != nil {
			return false
		}
	}
	return false
}

// procCommand is "git <subcommand>" of the process at dir, from its
// command line, skipping git's own options (`-c x=y`, `-C dir`).
func procCommand(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "cmdline")) // #nosec G304 -- a /proc entry
	if err != nil {
		return "git"
	}
	args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	if len(args) < 2 {
		return "git"
	}
	if sub := subcommand(args[1:]); sub != "" {
		return "git " + sub
	}
	return "git"
}
