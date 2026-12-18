package repoguard

// hermeticenv_test.go — devco:D-1153 (bug hunt H-414): every Go test
// package starts from a clean lore environment. Each package folder with
// tests has a hermetic_test.go that imports internal/testenv/hermetic,
// whose init drops the caller's lore, git and XDG settings; and every
// LORE_* name lore's code reads is classified there, dropped or kept, so a
// new setting cannot reach the tests from the caller's shell again (a
// caller's LORE_HOME made three ops/stores tests print it instead of
// ~/.lore).

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/internal/testenv/hermetic"
)

// hermeticPkg is the package every test package imports for its effect.
const hermeticPkg = "github.com/thesatellite-ai/lore/internal/testenv/hermetic"

// hermeticFile is the file of each test package that imports it.
const hermeticFile = "hermetic_test.go"

// hermeticImportRE is the blank import of hermeticPkg.
var hermeticImportRE = regexp.MustCompile(`(?m)^import _ "` + regexp.QuoteMeta(hermeticPkg) + `"$`)

// skipDir reports the folders the walks leave out: hidden ones, testdata
// (fixtures, not packages) and _-prefixed ones (the go tool skips both).
func skipDir(name string) bool {
	return name != "." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "node_modules")
}

// testPackageDirs are the folders under root holding *_test.go files,
// relative to root.
func testPackageDirs(t *testing.T, root string) []string {
	t.Helper()
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), "_test.go") {
			rel, _ := filepath.Rel(root, filepath.Dir(p))
			seen[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// unhermeticPackages lists the test package folders under root without a
// hermeticFile that imports hermeticPkg (the hermetic package itself runs
// its init through its own tests).
func unhermeticPackages(t *testing.T, root string) []string {
	t.Helper()
	var bad []string
	for _, d := range testPackageDirs(t, root) {
		if d == "internal/testenv/hermetic" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, d, hermeticFile))
		if err != nil || !hermeticImportRE.Match(b) {
			bad = append(bad, d)
		}
	}
	return bad
}

// TestEveryTestPackageIsHermetic: each package with tests imports the
// hermetic package, so its tests never see the caller's LORE_HOME, setup,
// git hook variables or XDG folders.
func TestEveryTestPackageIsHermetic(t *testing.T) {
	if bad := unhermeticPackages(t, repoRoot); len(bad) > 0 {
		t.Errorf("these test packages have no %s importing %s (copy one from ops/stores: same package clause as the folder's tests, and the build line they all share; devco:D-1153):\n  %s", hermeticFile, hermeticPkg, strings.Join(bad, "\n  "))
	}
}

// TestUnhermeticPackagesFindsAMissingImport (break-verify of the lint): a
// test package without the file, or with a file that does not import the
// package, is named; one with the import is not.
func TestUnhermeticPackagesFindsAMissingImport(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"good/x_test.go":                      "package good\n",
		"good/" + hermeticFile:                "package good\n\nimport _ \"" + hermeticPkg + "\"\n",
		"missing/x_test.go":                   "package missing\n",
		"wrong/x_test.go":                     "package wrong\n",
		"wrong/" + hermeticFile:               "package wrong\n\n// import _ \"" + hermeticPkg + "\"\n",
		"nogo/x.go":                           "package nogo\n",
		"testdata/a/x_test.go":                "package a\n",
		"internal/testenv/hermetic/h_test.go": "package hermetic\n",
	}
	for p, body := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := unhermeticPackages(t, root)
	if want := []string{"missing", "wrong"}; !slices.Equal(got, want) {
		t.Errorf("unhermeticPackages = %v, want %v", got, want)
	}
}

// loreEnvRE is a LORE_* name in a Go string literal.
var loreEnvRE = regexp.MustCompile(`"(LORE_[A-Z0-9_]*[A-Z0-9])"`)

// loreCodeEnvNames are the LORE_* names in the Go code lore is built from:
// every .go file but tests, the test harnesses (tests/) and the test
// helpers (internal/). The loretest seams (*_loretest.go) count: a binary
// built for tests reads them.
func loreCodeEnvNames(t *testing.T, root string) map[string]string {
	t.Helper()
	names := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if p != root && (skipDir(d.Name()) || rel == "tests" || rel == "internal") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range loreEnvRE.FindAllSubmatch(b, -1) {
			if _, ok := names[string(m[1])]; !ok {
				names[string(m[1])] = rel
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// TestEveryLoreEnvIsClassified: each LORE_* name lore's code reads is in
// hermetic.Dropped (a caller's value never reaches a test) or hermetic.Kept
// or starts with hermetic.KeptPrefix (a safety switch or a test seam the
// caller may set on purpose); and each Dropped name is still read, so the
// list stays the code's.
func TestEveryLoreEnvIsClassified(t *testing.T) {
	names := loreCodeEnvNames(t, repoRoot)
	var unclassified []string
	for n, file := range names {
		if !slices.Contains(hermetic.Dropped, n) && !slices.Contains(hermetic.Kept, n) && !strings.HasPrefix(n, hermetic.KeptPrefix) {
			unclassified = append(unclassified, n+" ("+file+")")
		}
	}
	sort.Strings(unclassified)
	if len(unclassified) > 0 {
		t.Errorf("lore reads these LORE_* variables, but internal/testenv/hermetic neither drops nor keeps them: add each to hermetic.Dropped (a setting a caller's shell must not pass to the tests) or hermetic.Kept (devco:D-1153):\n  %s", strings.Join(unclassified, "\n  "))
	}
	for _, n := range hermetic.Dropped {
		if _, ok := names[n]; !ok {
			t.Errorf("hermetic.Dropped names %s, which lore's code no longer reads: remove it", n)
		}
	}
}
