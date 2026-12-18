package repoguard

// testhome_test.go — devco:D-1140 (bug hunt H-402): every shell script of
// the repo that runs lore sources tests/lib/testhome.sh, directly or through
// the lib it sources, so each lore it starts carries LORE_REFUSE_REAL_HOME=1
// and stops before touching the account's own home when the script forgot
// to give it one. A script that is only ever sourced by a runner (a docs
// section, a trial step) is covered by that runner.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// testHomeLib is the guard every lore-running script sources.
const testHomeLib = "testhome.sh"

// scriptRoots are the folders whose *.sh files the lint reads.
var scriptRoots = []string{"tests", "scripts"}

// fragmentRunners: a folder of fragments (sourced or run only by one
// runner, never on their own) and the runner that covers them.
var fragmentRunners = map[string]string{
	"tests/docs/sections":    "tests/docs/run-examples.sh",
	"tests/team/trial/steps": "tests/team/trial/run.sh",
}

// runsLoreRE is a lore run on a line: the word lore or a $LORE / $LORE_BIN
// variable in command position, followed by a subcommand or flag (so
// `task lore:check`, `.lore/data` and `lore_go` are not runs).
var runsLoreRE = regexp.MustCompile(`(^|[\s;&|(` + "`" + `"'])(lore|\$LORE|\$\{LORE\}|\$LORE_BIN|\$\{LORE_BIN\}|"\$LORE"|"\$LORE_BIN")\s+-{0,2}[a-z]`)

// sourceRE is a line that sources another script; the last *.sh path on it
// is the file.
var (
	sourceRE    = regexp.MustCompile(`^\s*(source|\.)\s+`)
	shellPathRE = regexp.MustCompile(`[A-Za-z0-9_./-]+\.sh`)
)

// codeLines are the lines of a script that are not comments.
func codeLines(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			out = append(out, l)
		}
	}
	return out
}

// messageRE is a line that only prints text ("echo \"lore home\"").
var messageRE = regexp.MustCompile(`^\s*(echo|printf)\s`)

// runsLore reports whether a script starts lore.
func runsLore(text string) bool {
	return slices.ContainsFunc(codeLines(text), func(l string) bool {
		return !messageRE.MatchString(l) && runsLoreRE.MatchString(l)
	})
}

// sourcedFiles are the scripts path sources, resolved beside it (then from
// root); "" entries are sources the lint cannot resolve.
func sourcedFiles(root, path, text string) []string {
	var out []string
	for _, l := range codeLines(text) {
		if !sourceRE.MatchString(l) {
			continue
		}
		m := shellPathRE.FindAllString(l, -1)
		if len(m) == 0 {
			continue
		}
		// "$HERE/lib.sh", "$REPO/tests/lib/x.sh": the variable's name is
		// matched as a folder, so try each tail of the path in turn
		parts := strings.Split(strings.TrimPrefix(m[len(m)-1], "/"), "/")
	tails:
		for i := range parts {
			rel := filepath.Join(parts[i:]...)
			for _, cand := range []string{filepath.Join(filepath.Dir(path), rel), filepath.Join(root, rel)} {
				if st, err := os.Stat(cand); err == nil && !st.IsDir() {
					out = append(out, cand)
					break tails
				}
			}
		}
	}
	return out
}

// guardedScript reports whether path sources testhome.sh itself or through
// the scripts it sources (seen breaks cycles).
func guardedScript(root, path string, seen map[string]bool) bool {
	if filepath.Base(path) == testHomeLib {
		return true
	}
	if seen[path] {
		return false
	}
	seen[path] = true
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, l := range codeLines(string(b)) {
		if sourceRE.MatchString(l) && strings.Contains(l, testHomeLib) {
			return true
		}
	}
	for _, s := range sourcedFiles(root, path, string(b)) {
		if guardedScript(root, s, seen) {
			return true
		}
	}
	return false
}

// unguardedScripts lists the scripts under root's script folders that run
// lore and are covered neither by testhome.sh nor by their runner.
func unguardedScripts(t *testing.T, root string, runners map[string]string) []string {
	t.Helper()
	var bad []string
	for _, top := range scriptRoots {
		dir := filepath.Join(root, top)
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, ".sh") || filepath.Base(p) == testHomeLib {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if !runsLore(string(b)) {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if runner, ok := runners[filepath.ToSlash(filepath.Dir(rel))]; ok {
				rb, rerr := os.ReadFile(filepath.Join(root, runner))
				if rerr == nil && strings.Contains(string(rb), filepath.Base(filepath.Dir(rel))) && guardedScript(root, filepath.Join(root, runner), map[string]bool{}) {
					return nil
				}
			}
			if !guardedScript(root, p, map[string]bool{}) {
				bad = append(bad, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return bad
}

// TestScriptsSourceTestHome: no script of this repo runs lore without the
// real-home guard. Break-verified: with the source line removed from
// tests/lib/common.sh every SC-*/CH-* script is named.
func TestScriptsSourceTestHome(t *testing.T) {
	t.Parallel()
	if bad := unguardedScripts(t, repoRoot, fragmentRunners); len(bad) > 0 {
		t.Errorf("these scripts run lore without tests/lib/testhome.sh (source it, or source a lib that does, so each lore they start carries LORE_REFUSE_REAL_HOME=1; devco:D-1140):\n  %s", strings.Join(bad, "\n  "))
	}
}

// TestScriptsSourceTestHomeShapes: the lint names a lore-running script
// that sources nothing or an unguarded lib, and passes one that sources the
// guard directly, through a lib, or is a fragment of a guarded runner.
func TestScriptsSourceTestHomeShapes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"tests/lib/testhome.sh":         "export LORE_REFUSE_REAL_HOME=1\n",
		"tests/lib/common.sh":           "source \"$(dirname \"${BASH_SOURCE[0]}\")/testhome.sh\"\n",
		"tests/lib/plain.sh":            "set -u\n",
		"tests/sc/direct.sh":            "source \"$(dirname \"$0\")/../lib/testhome.sh\"\nlore init --non-interactive\n",
		"tests/sc/vialib.sh":            "source \"$(dirname \"$0\")/../lib/common.sh\"\n$LORE memory add --body x\n",
		"tests/sc/bare.sh":              "export HOME=$(mktemp -d)\nlore sync\n",
		"tests/sc/plainlib.sh":          ". \"$(dirname \"$0\")/../lib/plain.sh\"\n\"$LORE_BIN\" doctor\n",
		"tests/sc/commented.sh":         "# source ../lib/testhome.sh\nlore fix --all\n",
		"tests/sc/noloreword.sh":        "task lore:check\nls .lore/data\necho \"lore home changed\"\n",
		"tests/runner/run.sh":           "source \"$(dirname \"$0\")/../lib/common.sh\"\nfor s in steps/*.sh; do source \"$s\"; done\n",
		"tests/runner/steps/01-init.sh": "lore init --non-interactive\n",
		"tests/orphan/steps/01-init.sh": "lore init --non-interactive\n",
		"scripts/world.sh":              "source ./env.sh\nlore sync\n",
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runners := map[string]string{"tests/runner/steps": "tests/runner/run.sh", "tests/orphan/steps": "tests/orphan/run.sh"}
	got := unguardedScripts(t, root, runners)
	slices.Sort(got)
	want := []string{"scripts/world.sh", "tests/orphan/steps/01-init.sh", "tests/sc/bare.sh", "tests/sc/commented.sh", "tests/sc/plainlib.sh"}
	if !slices.Equal(got, want) {
		t.Errorf("unguarded scripts:\n got %v\nwant %v", got, want)
	}
}
