//go:build journeys && !windows

package journeys

// harness_oldlore.go — a real lore 0.1.17 beside the lore under test, for
// the upgrader journey: one machine keeps running the old binary while
// another runs the new one, both writing to the same repo.
//
// The binary comes from tests/oldlore (LORE_OLD_BIN, else built once from
// the v0.1.17 tag; without either the journey skips with one notice, and
// fails under the release step `task lore:test:compat-v0117`).
//
// An old machine has the old lore first on its PATH, so the git hooks 0.1.17
// installs (which run whatever `lore` is on PATH) run the old binary too. It
// is put to Sleep: the shared invariants run the NEW lore (doctor in every
// clone), which would rewrite the old machine's hooks and state, and a
// machine that only has 0.1.17 never runs the new lore. Its own checks are
// the old binary's, made by the journey. Upgrading it (OldMachine.Upgrade)
// puts the clean PATH back and wakes it.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/oldlore"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// OldMachine is a machine that runs lore 0.1.17.
type OldMachine struct {
	*Machine
	bin    string
	oldDir string // holds `lore` → the old binary, first on PATH
}

// UseOldLore turns m into a machine whose lore is 0.1.17 (see the file
// comment): the old binary first on PATH, and asleep for the invariants.
func UseOldLore(t testing.TB, m *Machine) *OldMachine {
	t.Helper()
	bin := oldlore.Bin(t)
	dir := filepath.Join(m.w.Root, "oldlore-"+m.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, filepath.Join(dir, "lore")); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	o := &OldMachine{Machine: m, bin: bin, oldDir: dir}
	m.SetEnv("PATH", dir+":"+filepath.Join(m.w.Root, "shim")+":/usr/bin:/bin")
	m.Sleep()
	return o
}

// Old runs lore 0.1.17 in clone c (nil: HOME) with the machine's environment.
func (o *OldMachine) Old(c *teamharness.Clone, args ...string) teamharness.Result {
	o.w.T.Helper()
	if c == nil {
		c = &teamharness.Clone{A: o.Actor, Dir: o.Home}
	}
	cmd := c.Command(args...)
	cmd.Path = o.bin
	cmd.Args[0] = o.bin
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	r := teamharness.Result{Args: args, Stdout: so.String(), Stderr: se.String()}
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			o.w.T.Fatalf("lore 0.1.17 %s: %v", strings.Join(args, " "), err)
		}
		r.Code = ee.ExitCode()
	}
	return r
}

// Upgrade is the person installing the new lore on this machine: the clean
// PATH (the lore under test) comes back and the invariants check it again.
func (o *OldMachine) Upgrade() *Machine {
	o.SetEnv("PATH", filepath.Join(o.w.Root, "shim")+":/usr/bin:/bin")
	o.Wake()
	return o.Machine
}
