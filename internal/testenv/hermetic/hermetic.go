// Package hermetic drops the caller's lore, git and XDG environment from a
// test process before its first test runs (devco:D-1153, bug hunt H-414).
//
//	go test (caller env: LORE_HOME, GIT_DIR, XDG_CONFIG_HOME, …)
//	   └─ test binary ─▶ init: pin the Go caches where they are, then unset
//	                     every Dropped LORE_* name, every GIT_* and the XDG
//	                     base folders; mark the process (Marker)
//	                  ─▶ TestMain / tests: start from a clean environment and
//	                     set what they need (t.Setenv, cmd.Env)
//	                  ─▶ a child test binary (inherits Marker) keeps the
//	                     environment its test gave it
//
// Why: lore reads its home, setup, actor, store and git settings from the
// environment, and a test that expects the default (~/.lore, no setup, the
// repo's own git dir) failed when the caller had one set. A landing script
// exported LORE_HOME for the repo's lore hooks and three ops/stores tests
// printed that path instead of ~/.lore; a git hook that runs go test passes
// GIT_DIR and GIT_INDEX_FILE. Every test package imports this package for
// its side effect (a hermetic_test.go per package, checked by
// internal/repoguard TestEveryTestPackageIsHermetic), so a test sees the same
// environment from a shell, a hook, an agent or the gate.
//
// It imports only the standard library: any package's internal tests can
// import it without an import cycle.
package hermetic

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Marker is set once a test process dropped the caller's environment. A
// test binary that re-runs itself as a child inherits it and keeps the
// environment its test built (that may set a Dropped name on purpose).
const Marker = "LORE_TEST_HERMETIC"

// Dropped is every LORE_* variable the lore code reads to change how it
// behaves (its home, setup, identity, stores, git, clock, hooks, network).
// internal/repoguard TestEveryLoreEnvIsClassified fails when lore code reads
// a LORE_* name that is neither here nor in Kept.
var Dropped = []string{
	"LORE_ACTOR",
	"LORE_AGENT_DISPLAY",
	"LORE_ALLOW_DB_PATH_OUTSIDE",
	"LORE_ALLOW_NETWORK_FS",
	"LORE_ALLOW_ROOT",
	"LORE_ALLOW_ROW_DROP",
	"LORE_COMPACT_V2",
	"LORE_DB",
	"LORE_GITHUB_API",
	"LORE_GIT_FAST",
	"LORE_GIT_HOOK",
	"LORE_HOME",
	"LORE_HOOK_BIN",
	"LORE_HOOK_TIMEOUT",
	"LORE_HUMAN",
	"LORE_ISOLATE_TEST",
	"LORE_LAYER",
	"LORE_LIVE",
	"LORE_LIVE_AUTOPUSH",
	"LORE_LIVE_REMOTE",
	"LORE_LOCK_WAIT",
	"LORE_NOW",
	"LORE_NO_DETECT",
	"LORE_NO_FETCH",
	"LORE_NO_STORE_FETCH",
	"LORE_NO_UPDATE_CHECK",
	"LORE_NO_UPGRADE_NOTICE",
	"LORE_OFFLINE",
	"LORE_ORG",
	"LORE_PROJECT_ID",
	"LORE_PUSH_CLAIMS",
	"LORE_READ_ONLY",
	"LORE_READ_SERVER",
	"LORE_REPO",
	"LORE_REVIEW_ANSWERS",
	"LORE_RIDE_ACTIVE",
	"LORE_SESSION",
	"LORE_SETUP",
	"LORE_SSH_SHARE",
	"LORE_STORE_MAINT_CHILD",
	"LORE_SYNC",
	"LORE_SYNC_ALLOW_SECRETS",
	"LORE_SYNC_GIT",
	"LORE_SYNC_QUIET",
	"LORE_TRACE",
	"LORE_V017_HOME",
	"LORE_VERSION_PIN",
}

// Kept are the LORE_* names lore code reads that a test process keeps from
// its caller: LORE_REFUSE_REAL_HOME is a safety switch (a caller that turned
// it on wants no test to touch the account's own home; dropping it would
// only weaken that), and every LORE_TEST_* name is a test seam or a test
// harness input (KeptPrefix).
var Kept = []string{"LORE_REFUSE_REAL_HOME"}

// KeptPrefix marks the test seams and harness inputs a test process keeps.
const KeptPrefix = "LORE_TEST_"

// gitPrefix is git's own environment: GIT_DIR, GIT_WORK_TREE,
// GIT_INDEX_FILE (set inside a git hook), GIT_CONFIG_GLOBAL, the author and
// committer, ssh. A test sets the ones it needs.
const gitPrefix = "GIT_"

// XDGBase are the XDG base folders lore, git and the Go standard library
// read instead of folders under HOME when set.
var XDGBase = []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"}

// goCacheVars are the Go tool's folders that default to places under HOME
// or the XDG folders: a TestMain that builds lore (go build) keeps using the
// caller's caches after HOME or XDG_CACHE_HOME change.
var goCacheVars = []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"}

func init() { Apply() }

// Apply drops the caller's environment (see the package comment) unless
// this process already did (Marker), and returns the names it unset,
// sorted. init calls it; a test calls it to check it.
func Apply() []string {
	if os.Getenv(Marker) != "" {
		return nil
	}
	PinGoCaches()
	drop := ToDrop(os.Environ())
	for _, k := range drop {
		_ = os.Unsetenv(k)
	}
	_ = os.Setenv(Marker, "1")
	return drop
}

// ToDrop is the names of environ ("K=V" entries) a test process unsets:
// the Dropped LORE_* names, every GIT_* and the XDGBase folders, sorted.
func ToDrop(environ []string) []string {
	dropped := make(map[string]bool, len(Dropped)+len(XDGBase))
	for _, k := range Dropped {
		dropped[k] = true
	}
	for _, k := range XDGBase {
		dropped[k] = true
	}
	var out []string
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if dropped[k] || strings.HasPrefix(k, gitPrefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// PinGoCaches sets GOCACHE, GOMODCACHE, GOPATH and GOENV to the folders the
// Go tool uses now when they are unset, so a later change of HOME or the
// XDG folders (this package, testenv.GuardHome) leaves the build caches
// where they were: a TestMain that runs go build reuses them.
func PinGoCaches() {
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
