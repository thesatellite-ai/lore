package oldlore

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// compatScript is the release step's runner, from this package's folder.
const compatScript = "../lib/compat-v0117.sh"

// suites are the folders whose tests may reach the old binary.
var suites = []string{"../journeys", "../stories", "../teame2e"}

// oldLoreTests returns every top-level test of the suites that reaches
// oldlore.Bin, directly or through the suites' own helpers (matched by
// name across the folders, so story E's journeys.UseOldLore counts).
func oldLoreTests(t *testing.T) []string {
	t.Helper()
	calls := map[string]map[string]bool{} // function name → names it calls
	fset := token.NewFileSet()
	for _, dir := range suites {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range paths {
			f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				set := calls[fd.Name.Name]
				if set == nil {
					set = map[string]bool{}
					calls[fd.Name.Name] = set
				}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					if c, ok := n.(*ast.CallExpr); ok {
						switch fn := c.Fun.(type) {
						case *ast.Ident:
							set[fn.Name] = true
						case *ast.SelectorExpr:
							if x, ok := fn.X.(*ast.Ident); ok && x.Name == "oldlore" {
								set["oldlore."+fn.Sel.Name] = true
							} else {
								set[fn.Sel.Name] = true
							}
						}
					}
					return true
				})
			}
		}
	}
	reach := map[string]bool{"oldlore.Bin": true}
	for grew := true; grew; {
		grew = false
		for fn, set := range calls {
			if reach[fn] {
				continue
			}
			for c := range set {
				if reach[c] {
					reach[fn], grew = true, true
					break
				}
			}
		}
	}
	var tests []string
	for fn := range reach {
		if strings.HasPrefix(fn, "Test") {
			tests = append(tests, fn)
		}
	}
	slices.Sort(tests)
	return tests
}

// TestCompatListNamesEveryOldLoreTest (devco:D-1093): the release step
// tests/lib/compat-v0117.sh runs exactly the tests that need lore v0.1.17.
// They skip in a clone without the tag (the public one), so a test missing
// from its lists would run nowhere; a listed name that no longer reaches
// the old binary is stale.
func TestCompatListNamesEveryOldLoreTest(t *testing.T) {
	b, err := os.ReadFile(compatScript)
	if err != nil {
		t.Fatal(err)
	}
	listed := regexp.MustCompile(`(?m)^\s+(Test\w+)\s*$`).FindAllStringSubmatch(string(b), -1)
	have := map[string]bool{}
	for _, m := range listed {
		have[m[1]] = true
	}
	want := oldLoreTests(t)
	if len(want) < 20 {
		t.Fatalf("found only %d tests that reach oldlore.Bin (%v): the scan is broken", len(want), want)
	}
	for _, name := range want {
		if !have[name] {
			t.Errorf("%s reaches the v0.1.17 binary but %s does not list it: add it, or it runs nowhere once the tag is absent", name, compatScript)
		}
		delete(have, name)
	}
	for name := range have {
		t.Errorf("%s lists %s, which does not reach the v0.1.17 binary (renamed or no longer a compatibility test): remove it", compatScript, name)
	}
}
