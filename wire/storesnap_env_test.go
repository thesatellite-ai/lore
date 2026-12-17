package wire

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestSnapEnvListsEveryVariable (devco:D-1115): the config stamp of every
// kept hook answer hashes the LORE_* variables a read depends on
// (snapReadEnv) and leaves out the ones that only change how a command
// runs (snapRunEnv). Every LORE_* name lore's code reads is in one of the
// two lists, so a new variable is decided when it is added: left out of
// both it would never change the stamp, and a kept leak index would hold
// under a setting that changes what attaches.
func TestSnapEnvListsEveryVariable(t *testing.T) {
	root := filepath.Join("..")
	name := regexp.MustCompile(`"(LORE_[A-Z0-9_]+)"`)
	var missing []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "tests", ".git", "node_modules", "testdata", "docs":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		for _, m := range name.FindAllStringSubmatch(string(b), -1) {
			v := m[1]
			if snapReadEnv[v] || snapRunEnv[v] || strings.HasPrefix(v, snapTestEnvPrefix) {
				continue
			}
			missing = append(missing, v+" ("+p+")")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(missing)
	if missing = slices.Compact(missing); len(missing) > 0 {
		t.Errorf("LORE_* variables in neither snapReadEnv nor snapRunEnv (wire/storesnap_env.go): decide whether each changes what a read returns:\n  %s", strings.Join(missing, "\n  "))
	}
	for v := range snapReadEnv {
		if snapRunEnv[v] {
			t.Errorf("%s is in both snapReadEnv and snapRunEnv", v)
		}
	}
}
