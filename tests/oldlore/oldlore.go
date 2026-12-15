// Package oldlore gives the compatibility tests a real lore v0.1.17 binary,
// the last release before the 0.1.18 format, to run beside the lore under
// test (the upgrader journeys, story E, teame2e fin_compat).
//
//	LORE_OLD_BIN set ──▶ that binary (it must answer "lore version 0.1.17")
//	else the v0.1.17 tag resolves in this clone ──▶ built once per test
//	     process from the tag (git archive + go build of the release's own
//	     main package) into a temp folder Remove deletes
//	else ──▶ the test SKIPS with one specific line, and the run gets one
//	     loud notice (stderr, the GitHub step summary, the gate step's log)
//
// The public history starts at 0.1.18, so a clone of the public repository
// has no v0.1.17 tag and these tests skip there; the release step
// `task lore:test:compat-v0117` runs them from a clone that has the tag,
// with LORE_COMPAT_REQUIRED=1, under which a missing old lore fails the
// test instead of skipping it (docs/DEVELOPMENT.md "Compatibility tests").
package oldlore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/thesatellite-ai/lore/model/fspath"
)

const (
	// Tag is the release the compatibility tests run beside the lore under test.
	Tag = "v0.1.17"
	// VersionLine is what `lore --version` of that release prints.
	VersionLine = "lore version 0.1.17"
	// EnvBin names a prebuilt v0.1.17 binary; set, no build is made.
	EnvBin = "LORE_OLD_BIN"
	// EnvRequire, when non-empty, turns a missing old lore into a failure:
	// the release step sets it so the compatibility tests cannot pass by skipping.
	EnvRequire = "LORE_COMPAT_REQUIRED"
	// EnvNotice names a file the skip notice is appended to (one line per
	// skipped test); tests/lib/ci-step.sh sets it and prints it as a
	// warning in the gate step's log.
	EnvNotice = "LORE_COMPAT_NOTICE"
	// ReleaseTask is the task that runs every compatibility test with the tag present.
	ReleaseTask = "task lore:test:compat-v0117"
	// releaseMain is v0.1.17's release main package (its .goreleaser.yml
	// builds.main), built inside the tag's go.work.
	releaseMain = "./saas/cmd/cli"
)

// Source is where the old lore comes from: Bin (LORE_OLD_BIN), Commit (the
// tag's commit in Top), or neither, with Missing saying why.
type Source struct {
	Bin     string
	Top     string
	Commit  string
	Missing string
}

// Find decides where the v0.1.17 binary comes from for a checkout whose
// top level is top; getenv reads the environment (a seam for tests).
func Find(top string, getenv func(string) string) Source {
	if b := getenv(EnvBin); b != "" {
		return Source{Bin: b}
	}
	if top == "" {
		return Source{Missing: "this is not a git checkout and " + EnvBin + " is unset"}
	}
	out, err := exec.Command("git", "-C", top, "rev-parse", "--verify", "-q", Tag+"^{commit}").Output()
	if err != nil {
		return Source{Top: top, Missing: "the " + Tag + " tag is not in this clone (the public history starts at 0.1.18) and " + EnvBin + " is unset"}
	}
	return Source{Top: top, Commit: strings.TrimSpace(string(out))}
}

// SkipLine is the one line a test that needs the old lore skips with.
func (s Source) SkipLine() string {
	return "lore " + Tag + " compatibility test skipped: " + s.Missing + "; the release step `" + ReleaseTask + "` runs it from a clone that has the tag"
}

// state is one test process's old lore: the binary, or why there is none.
type state struct {
	src  Source
	bin  string
	dir  string // the build's temp folder (Remove deletes it)
	fail string // the binary could not be had although its source is there
}

var (
	once    sync.Once
	current state
	// noticeOnce prints the run's loud notice once per process.
	noticeOnce sync.Once
)

// Bin returns the v0.1.17 binary, building it on first use. Without one it
// skips t (fails it when LORE_COMPAT_REQUIRED is set); a build that fails
// although the tag is there always fails t.
func Bin(t testing.TB) string {
	t.Helper()
	once.Do(func() { current = provide(Find(repoTop(), os.Getenv)) })
	v := decide(t.Name(), current, os.Getenv)
	switch {
	case v.fail != "":
		t.Fatal(v.fail)
	case v.skip != "":
		t.Skip(v.skip)
	}
	return v.bin
}

// verdict is what a test that needs the old lore does: run it (bin), skip
// with skip, or fail with fail.
type verdict struct{ bin, skip, fail string }

// decide turns st into test's verdict, recording a skip in the notices.
func decide(test string, st state, getenv func(string) string) verdict {
	switch {
	case st.fail != "":
		return verdict{fail: "lore " + Tag + ": " + st.fail + " (or set " + EnvBin + " to a prebuilt one)"}
	case st.src.Missing != "":
		if getenv(EnvRequire) != "" {
			return verdict{fail: "lore " + Tag + ": " + st.src.Missing + ", and " + EnvRequire + " is set: the compatibility tests must run here"}
		}
		notice(test, st.src, getenv)
		return verdict{skip: st.src.SkipLine()}
	}
	return verdict{bin: st.bin}
}

// notice records one skipped test: the loud line once per process on stderr
// and in the GitHub step summary, and the test's name in LORE_COMPAT_NOTICE
// (the gate step counts those lines and prints them as one warning).
func notice(test string, src Source, getenv func(string) string) {
	line := "NOTICE: " + src.SkipLine()
	noticeOnce.Do(func() {
		fmt.Fprintln(os.Stderr, line)
		if p := getenv("GITHUB_STEP_SUMMARY"); p != "" {
			appendLine(p, "> "+line, true)
		}
	})
	if p := getenv(EnvNotice); p != "" {
		appendLine(p, test, false)
	}
}

// appendLine adds line to the file at p; once skips it when p holds it already
// (several test processes of one gate step share the summary).
func appendLine(p, line string, once bool) {
	if once {
		if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, []byte(line)) {
			return
		}
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oldlore: notice file:", err) // best effort: the skip line still says it
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}

// Remove deletes the build folder of this process (TestMain, after the run).
func Remove() {
	if current.dir != "" {
		_ = os.RemoveAll(current.dir) // best effort: a temp folder
	}
}

// repoTop is the top level of the checkout the tests run in, "" outside one.
func repoTop() string {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// provide turns src into a usable binary: LORE_OLD_BIN checked, or the tag built.
func provide(src Source) state {
	st := state{src: src}
	switch {
	case src.Missing != "":
		return st
	case src.Bin != "":
		st.bin = src.Bin
	default:
		dir, bin, err := build(src)
		st.dir, st.bin = dir, bin
		if err != nil {
			st.fail = err.Error()
			return st
		}
	}
	if err := checkVersion(st.bin); err != nil {
		st.fail = err.Error()
	}
	return st
}

// build exports the tag's tree with git archive into a temp folder (the
// checkout is not touched) and builds it the way its release did:
// CGO_ENABLED=0 with the tag's go.work active.
func build(src Source) (dir, bin string, err error) {
	dir, err = os.MkdirTemp("", "lore-old-")
	if err != nil {
		return "", "", fmt.Errorf("oldlore build: %w", err)
	}
	// canonical (devco D-413, M-12): go build compares GOWORK with the
	// folder it runs in, which it reads resolved; under a linked temp
	// folder (macOS /var -> /private/var) the two spellings differed and
	// go refused the build ("not one of the workspace modules")
	tree := filepath.Join(fspath.Canonical(dir), "src")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		return dir, "", fmt.Errorf("oldlore build: %w", err)
	}
	var arch, errb bytes.Buffer
	archive := exec.Command("git", "-C", src.Top, "archive", "--format=tar", src.Commit)
	archive.Stdout, archive.Stderr = &arch, &errb
	if err := archive.Run(); err != nil {
		return dir, "", fmt.Errorf("git archive %s: %w: %s", Tag, err, errb.String())
	}
	untar := exec.Command("tar", "-x", "-C", tree)
	untar.Stdin = &arch
	if out, err := untar.CombinedOutput(); err != nil {
		return dir, "", fmt.Errorf("untar %s: %w: %s", Tag, err, out)
	}
	bin = filepath.Join(dir, "lore-"+Tag)
	b := exec.Command("go", "build", "-trimpath", "-ldflags", "-X main.version="+strings.TrimPrefix(Tag, "v"), "-o", bin, releaseMain)
	b.Dir = tree
	b.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=", "GOWORK="+filepath.Join(tree, "go.work"))
	if out, err := b.CombinedOutput(); err != nil {
		return dir, "", fmt.Errorf("go build %s: %w: %s", Tag, err, out)
	}
	return dir, bin, nil
}

// errNotOld is a binary that does not answer as v0.1.17.
var errNotOld = errors.New("is not lore " + strings.TrimPrefix(Tag, "v"))

func checkVersion(bin string) error {
	out, err := exec.Command(bin, "--version").Output()
	if err != nil || !strings.Contains(string(out), VersionLine) {
		return fmt.Errorf("%s %w: %q", bin, errNotOld, strings.TrimSpace(string(out)))
	}
	return nil
}
