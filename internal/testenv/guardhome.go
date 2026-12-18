package testenv

// guardhome.go — no test run reaches the real lore home (devco:D-1104,
// bug hunt H-368).
//
//	TestMain ─▶ GuardHome(prefix): HOME, USERPROFILE and the XDG folders
//	            point at a fresh canary folder for the whole test process
//	            (the Go build caches stay where they were), LORE_HOME unset
//	         ─▶ m.Run: each test gives its lore runs a HOME of its own
//	         ─▶ finish(code): <canary>/.lore exists ─▶ the run fails (exit
//	            1) naming what was made there
//
// Why: a lore run that inherits the test process's own environment instead
// of the HOME its test gave it works in the person's real ~/.lore: their
// config, setups and stores. On a shared machine whose setup folders cover
// the temp folders, such a run treats every test repo as a real one,
// rewires its hooks and clones the stores its .lore/stores.yaml names (two
// empty store clones of test remotes appeared in a real ~/.lore). With the
// canary, such a run lands in a throwaway folder, and the suite fails, so
// the test that leaked is found instead of silently writing the real home.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/lorehome"
)

// envGuardedHome marks a process whose HOME GuardHome already replaced: a
// test binary that re-runs itself as a child inherits the canary and must
// not make a second one (the parent checks the first).
const envGuardedHome = "LORE_TEST_GUARDED_HOME"

// loreHomeDir is the lore home's folder name under HOME.
const loreHomeDir = ".lore"

// xdgVars are the XDG base folders lore, git and the Go standard library
// read below HOME when they are set (git's config, os.UserConfigDir,
// os.UserCacheDir).
var xdgVars = []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"}

// goCacheVars are the Go tool's folders that default to places under HOME:
// a TestMain that builds lore (go build) keeps using the person's caches.
var goCacheVars = []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"}

// GuardHome points the whole test process at a canary home (see the file
// comment) and returns finish, which removes it and turns code into 1
// when a lore run made a lore home there. Call it first thing in a
// TestMain, after LinkTemp: os.Exit(finish(m.Run())).
func GuardHome(prefix string) (finish func(code int) int) {
	if os.Getenv(envGuardedHome) != "" {
		return func(code int) int { return code }
	}
	pinGoCaches()
	gitconfig := canaryGitConfig()
	canary, err := os.MkdirTemp("", prefix+"home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "testenv: no canary home:", err)
		return func(int) int { return 1 }
	}
	if err := os.WriteFile(filepath.Join(canary, ".gitconfig"), []byte(gitconfig), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "testenv: canary home:", err)
	}
	for _, k := range HomeVars {
		_ = os.Setenv(k, canary)
	}
	for _, k := range xdgVars {
		_ = os.Setenv(k, filepath.Join(canary, ".xdg", strings.ToLower(strings.TrimPrefix(k, "XDG_"))))
	}
	_ = os.Unsetenv("LORE_HOME")
	// devco:D-1140: every lore this process starts refuses the account's own
	// home too, even one a test handed the real HOME by mistake
	_ = os.Setenv(lorehome.EnvRefuseRealHome, lorehome.RefuseOn)
	_ = os.Setenv(envGuardedHome, canary)
	return func(code int) int {
		defer func() { _ = os.RemoveAll(canary) }()
		if err := CheckCanaryHome(canary); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return code
	}
}

// CheckCanaryHome fails when home holds a lore home: a lore run of this
// test process used the process's own HOME. The error lists what it made
// (at most a few paths), so the leaking command can be found.
func CheckCanaryHome(home string) error {
	root := filepath.Join(home, loreHomeDir)
	if _, err := os.Lstat(root); err != nil {
		return nil
	}
	var made []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && p != root {
			rel, _ := filepath.Rel(home, p)
			made = append(made, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(made)
	if len(made) > maxShown {
		made = append(made[:maxShown], "…")
	}
	return fmt.Errorf("testenv: a lore run used the test process's own HOME instead of its test's home, and made %s there: %s (set HOME, or LORE_HOME, of every lore a test starts)", loreHomeDir, strings.Join(made, ", "))
}

// maxShown is how many paths CheckCanaryHome names.
const maxShown = 8

// canaryGitConfig is the canary home's ~/.gitconfig, read before HOME
// moves: it includes the account's own global git config files (git skips
// a missing one), so git in the tests sees the identity, default branch
// and url rewrites it saw before and only the lore home moves, then turns
// git's automatic maintenance off (GitConfigQuiet).
func canaryGitConfig() string {
	var b strings.Builder
	home, _ := os.UserHomeDir()
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" && home != "" {
		xdg = filepath.Join(home, ".config")
	}
	var paths []string
	if xdg != "" {
		paths = append(paths, filepath.Join(xdg, "git", "config"))
	}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".gitconfig"))
	}
	for _, p := range paths {
		b.WriteString("[include]\n\tpath = " + filepath.ToSlash(p) + "\n")
	}
	b.WriteString(GitConfigQuiet)
	return b.String()
}

// pinGoCaches sets each Go cache variable that is unset to the folder the
// Go tool uses now, read before HOME moves.
func pinGoCaches() {
	home, _ := os.UserHomeDir()
	cache, _ := os.UserCacheDir()
	config, _ := os.UserConfigDir()
	gopath := os.Getenv("GOPATH")
	if gopath == "" && home != "" {
		gopath = filepath.Join(home, "go")
	}
	defaults := map[string]string{"GOPATH": gopath}
	if cache != "" {
		defaults["GOCACHE"] = filepath.Join(cache, "go-build")
	}
	if config != "" {
		defaults["GOENV"] = filepath.Join(config, "go", "env")
	}
	if gopath != "" {
		defaults["GOMODCACHE"] = filepath.Join(strings.Split(gopath, string(os.PathListSeparator))[0], "pkg", "mod")
	}
	for _, k := range goCacheVars {
		if os.Getenv(k) == "" && defaults[k] != "" {
			_ = os.Setenv(k, defaults[k])
		}
	}
}
