package app

import (
	"slices"
	"testing"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
)

// keepDryRunInMemory makes a command run with --dry-run keep every answer
// its reads keep across commands (git status, the authority replay, the
// scans) in memory only, for the whole process (bug hunt H-407,
// devco:D-1144): the run's own ctx carries git.WithKeepInMemory
// (host.Runner), and this switch reaches the stores the org link lookups
// and doctor checks open on contexts of their own. A false match (a value
// spelled --dry-run) only costs the next command a git status. The
// returned func lifts the switch when the command ends.
func keepDryRunInMemory(args []string) func() {
	if testing.Testing() || !dryRunArgs(args) {
		// a test binary runs many commands at once in one process: the
		// switch would reach its other commands (fixoffline.go)
		return func() {}
	}
	return gitbackend.KeepAnswersInMemory()
}

// dryRunArgs reports whether the command line asks for a dry run
// (--dry-run, or --dry-run=true, anywhere in it).
func dryRunArgs(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return a == fixDryRunFlag || a == fixDryRunFlag+"=true" })
}
