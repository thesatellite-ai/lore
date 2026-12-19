package app

// nestedproject.go — a command run above the lore project of its repo
// (devco:D-1159, public #53). A repo may keep its lore project in a
// subfolder (mono/notes/.lore). A command finds its project at the nearest
// .lore/ from the folder up to the top of the work tree; run at the top
// (or any folder above notes/) it found none and said "no lore project
// here" (`lore fix`: "no lore data ... nothing to fix"), though the repo
// holds one. Now:
//
//	no .lore/ from the folder up ──▶ projects below it (git.ProjectsBelow)
//	   one  ──▶ the command runs in that folder, as `cd notes && lore …`,
//	            and says so on stderr
//	   more ──▶ E_AMBIGUOUS_PROJECT listing them: cd into the one you mean
//	            (doctor, where and whoami run where they are and list them)
//	   none ──▶ as before (a store link by the remote, the personal store,
//	            or "no lore project")
//
// Commands that are not about one project keep the folder they run in: the
// git and agent hooks (run at the top on every commit and edit), init and
// setup (they make a project where they run), the machine, store, org and
// team commands, and any command naming its place with --store or giving a
// relative path value (a path the person typed from here stays theirs).

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/errs"
)

// aboveProjectKeeps are the first words of commands that run where they
// are, whatever projects lie below: they set a project up, act on the
// machine, a store or an org, or run inside git and the agent tools.
var aboveProjectKeeps = map[string]bool{
	"": true, initCmdName: true, "setup": true, "onboard": true, "help": true, "version": true,
	"completion": true, "__complete": true, "__completeNoDesc": true, "merge-driver": true,
	"agent": true, "session": true, "check": true, "leaks": true, "org": true, "store": true,
	"team": true, "member": true, "actor": true, "config": true, "identity": true, "machine": true,
	"api": true, "spec": true, "upgrade": true, "cache": true, "support-bundle": true, "skill": true,
	"directive": true, "docs": true, "live": true, "land": true,
}

// aboveSeveralRunsHere are the commands that check or show the machine as
// well as a project: above several projects they run where they are (with
// a line naming the projects) instead of refusing, as before D-1159.
var aboveSeveralRunsHere = map[string]bool{"doctor": true, "where": true, "files": true, "whoami": true}

// aboveProjectPathFlags are flags whose value is a path the person typed
// from their folder; a relative one keeps the command where it runs.
var aboveProjectPathFlags = []string{"file", "files", "out", "dir", "path", "template", "patch", "input"}

// projectBelowArgs reports whether args name a command that may run in the
// one project below the folder (see aboveProjectKeeps).
func projectBelowArgs(args []string) bool {
	if aboveProjectKeeps[commandName(args)] || isHelpOrVersionCall(args) || isSessionStartHook(args) || isSessionEndHook(args) {
		return false
	}
	if slices.Contains(args, "--all") && commandName(args) == "fix" { // lore fix --all runs each repo in its own process
		return false
	}
	if commandName(args) == syncCommand && slices.Contains(args, syncHookWord) { // the git hooks: `lore sync hook <name>`
		return false
	}
	for i, a := range args {
		if a == "--" {
			return false
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "--") {
			continue
		}
		if name == "store" || strings.HasPrefix(name, "hook") {
			return false
		}
		if !slices.Contains(aboveProjectPathFlags, name) {
			continue
		}
		if !hasVal && i+1 < len(args) {
			val = args[i+1]
		}
		if val != "" && !filepath.IsAbs(val) {
			return false
		}
	}
	return true
}

// enterProjectBelow runs the command in the one lore project below wd when
// wd has none of its own on the way up to the top of its work tree (see
// the file comment): it changes the process's folder there and prints one
// line naming it to out, and reports true. Several projects below are
// E_AMBIGUOUS_PROJECT; none, a folder outside git or a command that keeps
// its folder change nothing. Nothing here starts a git process beyond the
// work tree top every command reads (ProjectsBelow walks the folders in
// process), so a repo with no .lore/ keeps its devco:D-418 git budgets.
func enterProjectBelow(ctx context.Context, args []string, wd, home string, out io.Writer) (bool, error) {
	if !projectBelowArgs(args) {
		return false, nil
	}
	root, err := gitbackend.RepoRoot(ctx, wd, home)
	if err != nil {
		return false, nil // not a work tree: the command says so itself
	}
	if fi, serr := os.Stat(filepath.Join(root, rowfs.LoreDir)); serr == nil && fi.IsDir() {
		return false, nil // a project on the way up (or at the top): the command's own
	}
	below, err := gitbackend.ProjectsBelow(ctx, wd, home)
	if err != nil || len(below) == 0 {
		return false, nil
	}
	if len(below) > 1 {
		if aboveSeveralRunsHere[commandName(args)] {
			_, _ = fmt.Fprintf(out, "lore: no lore project in %s, and %d below it: %s (cd into one to run this for it)\n", wd, len(below), strings.Join(shownAll(wd, below), ", "))
			return false, nil
		}
		return false, severalProjectsBelowErr(wd, below)
	}
	if err := os.Chdir(below[0]); err != nil {
		return false, nil // as before: the command answers for wd
	}
	_, _ = fmt.Fprintf(out, "lore: no lore project in %s; using the one below it, %s (cd there to skip this line)\n", wd, shownBelow(wd, below[0]))
	return true, nil
}

// severalProjectsBelowErr names the projects below wd and the cd that picks
// one: lore never guesses which project a command was meant for.
func severalProjectsBelowErr(wd string, below []string) error {
	shown := shownAll(wd, below)
	cds := make([]string, len(shown))
	for i, s := range shown {
		cds[i] = "cd " + s
	}
	return errs.New(errs.AmbiguousProject, fmt.Sprintf("no lore project in %s, and %d below it: %s", wd, len(below), strings.Join(shown, ", "))).
		WithHint("run the command in the project you mean: " + strings.Join(cds, " or "))
}

// shownAll is shownBelow of each folder.
func shownAll(wd string, dirs []string) []string {
	shown := make([]string, len(dirs))
	for i, d := range dirs {
		shown[i] = shownBelow(wd, d)
	}
	return shown
}

// shownBelow is dir as the person types it from wd (relative when below).
func shownBelow(wd, dir string) string {
	base := wd
	if real, err := filepath.EvalSymlinks(wd); err == nil {
		base = real
	}
	if rel, err := filepath.Rel(base, dir); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return dir
}
