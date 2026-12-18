package gitenv

import "path/filepath"

// EnvGitSSH is git's ssh program variable: a path git runs directly (no
// shell). git prefers GIT_SSH_COMMAND and core.sshCommand to it, so a
// GIT_SSH lore sets never replaces a person's own ssh command.
const EnvGitSSH = "GIT_SSH"

// SSHShareDir and SSHShareProgram name lore's own ssh program for git
// (adapters/sshmux): <lore home>/run/ssh-share/ssh. Named ssh so git
// passes it the OpenSSH options (-p, -o SendEnv) without asking it first.
const (
	SSHShareDir     = "ssh-share"
	SSHShareProgram = "ssh"
)

// LoreSSH reports whether v, a GIT_SSH value, is lore's own shared
// connection program rather than a person's own ssh (devco:D-1151). Why:
// a probe that sees a person's GIT_SSH leaves their ssh alone and skips
// lore's BatchMode line; lore's own program must not count as theirs, and
// a lore started by lore must not take its parent's program for theirs.
func LoreSSH(v string) bool {
	return v != "" && filepath.Base(v) == SSHShareProgram && filepath.Base(filepath.Dir(v)) == SSHShareDir
}
