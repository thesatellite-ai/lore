package reposync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installAt installs the workflow for the project at dir with v0.1.11 and
// returns the file path.
func installAt(t *testing.T, dir string, o syncActionOptions) string {
	t.Helper()
	if o.loreVersion == "" {
		o.loreVersion = "v0.1.11"
	}
	if len(o.branches) == 0 {
		o.branches = []string{"main"}
	}
	res, err := installSyncAction(context.Background(), dir, o)
	if err != nil {
		t.Fatal(err)
	}
	return res.Path
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func refresh(t *testing.T, dir, own string) PinRefresh {
	t.Helper()
	top, err := toplevel(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := refreshSyncActionPin(context.Background(), top, dir, own, true)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The main path: an auto-pinned file follows a newer lore release, keeps
// every other setting, and carries a valid checksum afterwards.
func TestRefreshUpgradesAutoPin(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	file := installAt(t, dir, syncActionOptions{auto: true, branches: []string{"main", "staging"}})
	r := refresh(t, dir, "0.1.12")
	if r.From != "v0.1.11" || r.To != "v0.1.12" || r.Path != file || r.Note != "" {
		t.Fatalf("refresh = %+v", r)
	}
	s, err := parseSyncAction(readFile(t, file))
	if err != nil {
		t.Fatal(err)
	}
	if s.version != "v0.1.12" || s.pin != syncActionPinAuto || strings.Join(s.branches, ",") != "main,staging" || s.manual {
		t.Fatalf("settings after refresh: %+v", s)
	}
	if syncActionChecksum(readFile(t, file)) != s.sum {
		t.Fatal("refreshed file carries a stale checksum")
	}
	if again := refresh(t, dir, "0.1.12"); again != (PinRefresh{}) {
		t.Fatalf("second run must be a no-op: %+v", again)
	}
}

// Cases where the file must stay exactly as it is.
func TestRefreshLeavesAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		o    syncActionOptions
		own  string
	}{
		{"older lore never downgrades", syncActionOptions{}, "0.1.10"},
		{"same version", syncActionOptions{}, "v0.1.11"},
		{"development build", syncActionOptions{}, "0.1.0-dev"},
		{"git-describe build", syncActionOptions{}, "v0.1.12-3-gabc1234-dirty"},
		{"fixed pin", syncActionOptions{pin: syncActionPinFixed}, "0.1.12"},
		{"fixed latest", syncActionOptions{loreVersion: loreVersionLatest, pin: syncActionPinFixed}, "0.1.12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := gitInitRepo(t)
			file := installAt(t, dir, tc.o)
			before := readFile(t, file)
			if r := refresh(t, dir, tc.own); r != (PinRefresh{}) {
				t.Fatalf("refresh = %+v", r)
			}
			if readFile(t, file) != before {
				t.Fatal("file changed")
			}
		})
	}
}

// An auto pin that was installed as "latest" (from a development build)
// moves to the first release a developer runs.
func TestRefreshAutoLatestPinsToRelease(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	installAt(t, dir, syncActionOptions{loreVersion: loreVersionLatest})
	if r := refresh(t, dir, "0.1.12"); r.From != loreVersionLatest || r.To != "v0.1.12" {
		t.Fatalf("refresh = %+v", r)
	}
}

func TestRefreshSkipsHandEditedFile(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	file := installAt(t, dir, syncActionOptions{})
	edited := strings.Replace(readFile(t, file), "timeout-minutes: 10", "timeout-minutes: 20", 1)
	if err := os.WriteFile(file, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	r := refresh(t, dir, "0.1.12")
	if r.Note == "" || r.To != "" || !strings.Contains(r.Note, "edited by hand") {
		t.Fatalf("refresh = %+v", r)
	}
	if readFile(t, file) != edited {
		t.Fatal("hand edit overwritten")
	}
}

// A Windows checkout converts the file to CRLF: not a hand edit.
func TestRefreshToleratesCRLF(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	file := installAt(t, dir, syncActionOptions{})
	crlf := strings.ReplaceAll(readFile(t, file), "\n", "\r\n")
	if err := os.WriteFile(file, []byte(crlf), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := refresh(t, dir, "0.1.12"); r.To != "v0.1.12" {
		t.Fatalf("CRLF file must still refresh: %+v", r)
	}
}

func TestRefreshNeverCreatesOrTouchesForeignFiles(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	file := filepath.Join(dir, filepath.FromSlash(syncActionFileRel("")))
	if r := refresh(t, dir, "0.1.12"); r != (PinRefresh{}) {
		t.Fatalf("not installed: %+v", r)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("refresh created the workflow")
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("name: theirs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := refresh(t, dir, "0.1.12"); r != (PinRefresh{}) || readFile(t, file) != "name: theirs\n" {
		t.Fatalf("foreign file touched: %+v", r)
	}
}

func TestRefreshKeepsManualWorkflowManual(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	file := installAt(t, dir, syncActionOptions{manualSet: true, branches: []string{"develop"}})
	if r := refresh(t, dir, "0.1.12"); r.To != "v0.1.12" {
		t.Fatalf("refresh = %+v", r)
	}
	s, err := parseSyncAction(readFile(t, file))
	if err != nil || !s.manual || strings.Join(s.branches, ",") != "develop" {
		t.Fatalf("manual settings lost: %+v %v", s, err)
	}
}

// Two lore projects in one repository each get their own workflow; refreshing
// one never touches the other.
func TestSyncActionPerProjectFiles(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	api, web := filepath.Join(dir, "services", "api"), filepath.Join(dir, "web")
	for _, d := range []string{api, web} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	rootFile := installAt(t, dir, syncActionOptions{})
	apiFile := installAt(t, api, syncActionOptions{})
	webFile := installAt(t, web, syncActionOptions{pin: syncActionPinFixed})
	if filepath.Base(apiFile) != "lore-sync-merge-services-api.yml" || filepath.Base(webFile) != "lore-sync-merge-web.yml" {
		t.Fatalf("names: %s %s", apiFile, webFile)
	}
	for _, f := range []string{apiFile, webFile} {
		if !strings.Contains(readFile(t, f), "group: lore-sync-merge-") {
			t.Fatal("missing concurrency group")
		}
	}
	if !strings.Contains(readFile(t, apiFile), "group: lore-sync-merge-services-api-") {
		t.Fatal("concurrency group must be per project")
	}
	webBefore, rootBefore := readFile(t, webFile), readFile(t, rootFile)
	if r := refresh(t, api, "0.1.12"); r.Path != apiFile || r.To != "v0.1.12" {
		t.Fatalf("api refresh = %+v", r)
	}
	if readFile(t, webFile) != webBefore || readFile(t, rootFile) != rootBefore {
		t.Fatal("refreshing one project touched another")
	}
	// The per-project uninstall check went with `lore sync uninstall-action`
	// (dropped, p3/dropped.md).
}

// legacyFile turns a freshly rendered file into what lore v0.1.11 wrote: no
// pin line and no checksum line.
func legacyFile(content string) string {
	var kept []string
	for _, l := range strings.Split(content, "\n") {
		if !strings.HasPrefix(l, syncActionPinPrefix) && !strings.HasPrefix(l, syncActionSumPrefix) {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}

func TestRefreshLegacyFile(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	file := installAt(t, dir, syncActionOptions{})
	if err := os.WriteFile(file, []byte(legacyFile(readFile(t, file))), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := refresh(t, dir, "0.1.12"); r.To != "v0.1.12" {
		t.Fatalf("legacy file must refresh: %+v", r)
	}
	s, err := parseSyncAction(readFile(t, file))
	if err != nil || s.sum == "" || s.pin != syncActionPinAuto {
		t.Fatalf("refreshed legacy file lacks the new header: %+v %v", s, err)
	}

	edited := gitInitRepo(t)
	f2 := installAt(t, edited, syncActionOptions{})
	legacy := strings.Replace(legacyFile(readFile(t, f2)), "timeout-minutes: 10", "timeout-minutes: 30", 1)
	if err := os.WriteFile(f2, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := refresh(t, edited, "0.1.12"); r.Note == "" || r.To != "" {
		t.Fatalf("hand-edited legacy file must be left alone: %+v", r)
	}
}

// lore v0.1.11 wrote every project's workflow to the root name; a subfolder
// project's file moves to its own name on refresh (and on install).
func TestRefreshMovesLegacySubfolderFile(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	api := filepath.Join(dir, "api")
	if err := os.MkdirAll(api, 0o750); err != nil {
		t.Fatal(err)
	}
	own := installAt(t, api, syncActionOptions{})
	root := filepath.Join(dir, filepath.FromSlash(syncActionFileRel("")))
	if err := os.Rename(own, root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root, []byte(legacyFile(readFile(t, root))), 0o600); err != nil {
		t.Fatal(err)
	}
	r := refresh(t, api, "0.1.12")
	if r.Path != own || r.To != "v0.1.12" {
		t.Fatalf("refresh = %+v", r)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("legacy root-named file left behind")
	}
	// A root-named file of the ROOT project is never taken by a subfolder.
	other := gitInitRepo(t)
	rootFile := installAt(t, other, syncActionOptions{})
	sub := filepath.Join(other, "api")
	if err := os.MkdirAll(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	if r := refresh(t, sub, "0.1.12"); r != (PinRefresh{}) {
		t.Fatalf("subfolder took the root project's workflow: %+v", r)
	}
	if _, err := os.Stat(rootFile); err != nil {
		t.Fatal("root project's workflow removed")
	}
}

func TestReleaseLess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"v0.1.9", "v0.1.10", true},
		{"v0.1.10", "v0.1.9", false},
		{"v0.1.11", "v0.1.11", false},
		{"v0.9.0", "v1.0.0", true},
		{"v1.2.3", "v1.10.0", true},
		// the first three-digit patch (devco:D-1143)
		{"v0.1.99", "v0.1.100", true},
		{"v0.1.100", "v0.1.99", false},
		{"v0.1.100", "v0.1.101", true},
		{"v0.1.101", "v0.2.0", true},
		{"v0.1.100", "v0.1.100", false},
	} {
		if got := releaseLess(tc.a, tc.b); got != tc.want {
			t.Fatalf("%s < %s = %v", tc.a, tc.b, got)
		}
	}
}

// TestRefreshThreeDigitPatch: a v0.1.99 pin moves to v0.1.100 when a
// developer runs lore 0.1.100, and a lore 0.1.99 never moves a v0.1.100
// pin back (devco:D-1143: compared by number, never as text).
func TestRefreshThreeDigitPatch(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	file := installAt(t, dir, syncActionOptions{loreVersion: "v0.1.99"})
	if r := refresh(t, dir, "0.1.100"); r.From != "v0.1.99" || r.To != "v0.1.100" {
		t.Fatalf("0.1.100 on a v0.1.99 pin: %+v", r)
	}
	before := readFile(t, file)
	if r := refresh(t, dir, "0.1.99"); r != (PinRefresh{}) || readFile(t, file) != before {
		t.Fatalf("0.1.99 moved a v0.1.100 pin: %+v", r)
	}
	if r := refresh(t, dir, "0.1.101"); r.From != "v0.1.100" || r.To != "v0.1.101" {
		t.Fatalf("0.1.101 on a v0.1.100 pin: %+v", r)
	}
}

func TestParseSyncActionRejects(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	good := readFile(t, installAt(t, dir, syncActionOptions{}))
	for name, bad := range map[string]string{
		"no marker":   "name: x\n",
		"bad pin":     strings.Replace(good, syncActionPinPrefix+"auto", syncActionPinPrefix+"sometimes", 1),
		"broken yaml": good + "\n\t: : :\n",
		"no ci-merge": strings.ReplaceAll(good, CIMergeCommand, "lore sync other"),
	} {
		if _, err := parseSyncAction(bad); err == nil {
			t.Fatalf("%s: must be rejected", name)
		}
	}
}

// devco:D-708: the dry-run form answers what a real run would write (path,
// from, to) and leaves the file byte for byte as it was; the real run then
// makes exactly that move.
func TestPreviewPinWritesNothing(t *testing.T) {
	t.Parallel()
	dir := gitInitRepo(t)
	file := installAt(t, dir, syncActionOptions{})
	before := readFile(t, file)
	p, err := PreviewPin(context.Background(), dir, "0.1.12")
	if err != nil {
		t.Fatal(err)
	}
	if p.Path != file || p.From != "v0.1.11" || p.To != "v0.1.12" || p.Note != "" {
		t.Fatalf("preview = %+v", p)
	}
	if readFile(t, file) != before {
		t.Fatal("a dry run rewrote the workflow")
	}
	if r := refresh(t, dir, "0.1.12"); r != p {
		t.Fatalf("real run = %+v, preview said %+v", r, p)
	}
}
