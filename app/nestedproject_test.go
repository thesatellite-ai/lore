package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
)

// TestProjectBelowArgsD1159: which command lines may run in the one lore
// project below their folder (devco:D-1159): project reads, writes, fix,
// doctor, render and sync do; the git and agent hooks, init and setup, the
// store and org commands, --store, --all and a relative path value keep
// the folder they run in.
func TestProjectBelowArgsD1159(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"fix"}, true},
		{[]string{"doctor"}, true},
		{[]string{"render"}, true},
		{[]string{"sync"}, true},
		{[]string{"search", "--query", "x"}, true},
		{[]string{"memory", "add", "--body", "x"}, true},
		{[]string{"memory", "add", "--file", "/abs/note.md"}, true},
		{[]string{"memory", "add", "--file", "note.md"}, false},
		{[]string{"render", "--out=docs/x.md"}, false},
		{[]string{"search", "--store", "me", "--query", "x"}, false},
		{[]string{"fix", "--all"}, false},
		{[]string{"sync", "hook", "pre-commit"}, false},
		{[]string{"context", "--hook-stdin"}, false},
		{[]string{"agent", "start", "--hook-stdin"}, false},
		{[]string{"init"}, false},
		{[]string{"setup"}, false},
		{[]string{"store", "list"}, false},
		{[]string{"org", "link", "--org", "acme"}, false},
		{[]string{"check", "leaks"}, false},
		{[]string{"merge-driver", "a", "b", "c"}, false},
		{[]string{"search", "--help"}, false},
		{[]string{"version"}, false},
		{nil, false},
	} {
		if got := projectBelowArgs(tc.args); got != tc.want {
			t.Errorf("projectBelowArgs(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// TestEnterProjectBelowD1159: at the top of a repo whose one lore project
// sits in notes/, a command runs in notes/ and says so; with a second
// project below it names both and the cd for each (E_AMBIGUOUS_PROJECT);
// a folder with its own project, or none up or down, stays where it is.
func TestEnterProjectBelowD1159(t *testing.T) {
	top := t.TempDir()
	if real, err := filepath.EvalSymlinks(top); err == nil {
		top = real
	}
	home := filepath.Join(t.TempDir(), "lorehome")
	if out, err := exec.Command("git", "init", "-q", top).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	project := func(rel string) string {
		d := filepath.Join(top, rel)
		if err := os.MkdirAll(filepath.Join(d, ".lore", "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, ".lore", "data", "_meta.json"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return d
	}
	ctx := context.Background()
	enter := func(dir string, args ...string) (string, string, error) {
		t.Chdir(dir)
		var out bytes.Buffer
		moved, err := enterProjectBelow(ctx, args, dir, home, &out)
		if moved != (out.Len() > 0 && err == nil && strings.Contains(out.String(), "using the one below it")) {
			t.Fatalf("enterProjectBelow(%s, %q) reported moved=%v with output %q", dir, args, moved, out.String())
		}
		wd, werr := os.Getwd()
		if werr != nil {
			t.Fatal(werr)
		}
		return wd, out.String(), err
	}

	if wd, out, err := enter(top, "fix"); err != nil || wd != top || out != "" {
		t.Fatalf("no project anywhere: wd %s out %q err %v, want the top unchanged", wd, out, err)
	}
	notes := project("notes")
	wd, out, err := enter(top, "fix")
	if err != nil || wd != notes || !strings.Contains(out, "using the one below it, notes") {
		t.Fatalf("one project below the top: wd %s out %q err %v, want %s and the line naming it", wd, out, err, notes)
	}
	if wd, out, err := enter(top, "sync", "hook", "pre-commit"); err != nil || wd != top || out != "" {
		t.Fatalf("a git hook at the top: wd %s out %q err %v, want the top unchanged", wd, out, err)
	}
	inner := filepath.Join(notes, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if wd, out, err := enter(inner, "search", "--query", "x"); err != nil || wd != inner || out != "" {
		t.Fatalf("inside the project: wd %s out %q err %v, want it unchanged", wd, out, err)
	}
	project("svc/api")
	_, _, err = enter(top, "search", "--query", "x")
	if code := errs.CodeOf(err); code != errs.AmbiguousProject {
		t.Fatalf("two projects below: err %v (code %q), want E_AMBIGUOUS_PROJECT", err, code)
	}
	var le *errs.Error
	if !errors.As(err, &le) || !strings.Contains(err.Error(), "2 below it: notes, svc/api") || !strings.Contains(le.Hint, "cd notes or cd svc/api") {
		t.Fatalf("two projects below: %v, want both named with a cd for each", err)
	}
	if wd, _, err := enter(filepath.Join(top, "svc"), "fix"); err != nil || wd != filepath.Join(top, "svc", "api") {
		t.Fatalf("svc above svc/api: wd %s err %v, want svc/api", wd, err)
	}
}
