//go:build unix

package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/logic/gitenv"
)

// TestSSHShareNeverMakesTheLoreHome is devco:D-1151: lore's ssh program
// goes into a lore home that is there, and a command on a machine with no
// lore home (lore --version, lore help) makes none for it.
func TestSSHShareNeverMakesTheLoreHome(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, ".lore")
	look := func(string) (string, error) { return "/usr/bin/ssh", nil }
	none := func(string) string { return "" }
	if plan := prepareSSHShare(home, none, look); plan.Program != "" {
		t.Fatalf("a plan with no lore home: %+v", plan)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("the lore home was made for the ssh program: %v", err)
	}
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	plan := prepareSSHShare(home, none, look)
	if want := filepath.Join(home, readServerDir, gitenv.SSHShareDir, gitenv.SSHShareProgram); plan.Program != want {
		t.Fatalf("program %q, want %q", plan.Program, want)
	}
	if fi, err := os.Stat(plan.Program); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("program not written: %v %v", fi, err)
	}
}

// TestSSHShareSkipsCallsThatReachNoRemote: a help, version or dry run
// call writes nothing under the lore home, so it never prepares the ssh
// program; a command that may reach a remote does.
func TestSSHShareSkipsCallsThatReachNoRemote(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"sync", "--help"}, {"-h"}, {"--version"}, {"help", "sync"}, {"version"}, {"completion", "zsh"}, {"fix", "--dry-run"}} {
		if !sshShareSkips(args) {
			t.Errorf("lore %q prepares the ssh program", args)
		}
	}
	for _, args := range [][]string{{"sync"}, {"doctor"}, {"memory", "add", "--body", "x"}, {"sync", "--", "--help"}} {
		if sshShareSkips(args) {
			t.Errorf("lore %q shares no ssh connection", args)
		}
	}
}
