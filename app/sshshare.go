package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/adapters/sshmux"
	"github.com/thesatellite-ai/lore/logic/gitenv"
)

// sshTempRoot is the last folder a socket folder may go to when the lore
// home's path is too long for a socket address (adapters/sshmux), after
// the system's temp folder.
const sshTempRoot = "/tmp"

// shareSSH makes every git network call of this command share one ssh
// connection per host (devco:D-1151, bug hunt H-412: a laptop paid a 1.3 to
// 3.9 s ssh handshake per git call, lore sync with nothing new took 16 to
// 26 s): it puts lore's ssh program (sshmux.Prepare) in GIT_SSH for the
// command, which git uses only when the person has no GIT_SSH_COMMAND or
// core.sshCommand of their own. The returned func puts GIT_SSH back (the
// read server runs one command after another in one process).
//
// Left out: a test binary (it runs many commands at once in one process,
// as keepDryRunInMemory says), the calls sshShareSkips names and an
// offline run (they reach no remote), and any failure to write the
// program (the command then runs as before).
func shareSSH(args []string) (restore func()) {
	restore = func() {}
	if testing.Testing() || sshShareSkips(args) || gitenv.Offline(os.Environ()) {
		return restore
	}
	home, err := lorehome.Resolve()
	if err != nil {
		return restore
	}
	plan := prepareSSHShare(home.Dir, os.Getenv, exec.LookPath)
	if plan.Program == "" {
		return restore
	}
	prev, had := os.LookupEnv(gitenv.EnvGitSSH)
	if os.Setenv(gitenv.EnvGitSSH, plan.Program) != nil {
		return restore
	}
	return func() {
		if had {
			_ = os.Setenv(gitenv.EnvGitSSH, prev) // only an invalid name fails
			return
		}
		_ = os.Unsetenv(gitenv.EnvGitSSH)
	}
}

// prepareSSHShare is shareSSH's plan for the lore home homeDir. It writes
// lore's ssh program only into a lore home that is there already: `lore
// --version`, `lore help` or any command on a machine where lore never ran
// must not make ~/.lore for it (the gate's real-home guard caught a first
// version that did); the command that makes the home shares from the next
// command on.
func prepareSSHShare(homeDir string, getenv func(string) string, lookPath func(string) (string, error)) sshmux.Plan {
	if fi, err := os.Stat(homeDir); err != nil || !fi.IsDir() {
		return sshmux.Plan{}
	}
	plan, err := sshmux.Prepare(filepath.Join(homeDir, readServerDir), sshmux.Deps{Getenv: getenv, LookPath: lookPath, TempRoots: []string{os.TempDir(), sshTempRoot}})
	if err != nil {
		return sshmux.Plan{}
	}
	return plan
}

// sshShareSkips reports a call that reaches no git remote and must write
// nothing under the lore home: a dry run (H-407), a help or version call
// (isHelpOrVersionCall: cobra prints the text and runs nothing), bare
// `lore`, `lore help`, `lore version` and `lore completion`.
func sshShareSkips(args []string) bool {
	if len(args) == 0 || dryRunArgs(args) || isHelpOrVersionCall(args) {
		return true
	}
	switch args[0] {
	case "help", "version", "completion", "__complete":
		return true
	}
	return false
}
