package wire

// storesnap_env.go — which LORE_* variables a kept answer's config stamp
// hashes (devco:D-1115, hunt H-379).
//
// Why: the stamp hashed every LORE_* variable but LORE_TRACE, so a
// variable lore never reads (LORE_SOMETHING=1 in a shell profile), or one
// that only changes how a command runs (LORE_GIT_FAST, LORE_SESSION set by
// an agent, LORE_NO_FETCH), threw the kept leak index and secret rules
// away, and the next commit hook built them in full. The stamp now hashes
// only the variables that change which stores attach or what a read of
// them returns. Every LORE_* name the code reads is in one of the two
// lists (TestSnapEnvListsEveryVariable fails on a new one), so a new
// variable is decided, never left out by mistake.

import "strings"

// snapReadEnv are the LORE_* variables that change which stores attach or
// what a read of them returns: a kept answer is built again when one
// changes.
var snapReadEnv = map[string]bool{
	"LORE_HOME":                  true, // the lore home (also stamped by path)
	"LORE_ORG":                   true, // the org a repo resolves to
	"LORE_SETUP":                 true, // the setup, which picks the stores
	EnvLayer:                     true, // branch layers on or off
	"LORE_PROJECT_ID":            true, // the project the repo store reads
	"LORE_REPO":                  true, // the repo a command reads
	"LORE_DB":                    true, // a store path (refused, kept to be sure)
	"LORE_V017_HOME":             true, // where an old-layout home is read
	"LORE_ALLOW_DB_PATH_OUTSIDE": true, // whether an old-layout store path opens
	"LORE_LIVE":                  true, // live mode, whose refs a read lays over
	"LORE_LIVE_REMOTE":           true, // the live remote
	"LORE_SYNC":                  true, // live session sync mode
	"LORE_SYNC_GIT":              true, // live session git mode
	"LORE_COMPACT_V2":            true, // how a compacted store history reads
	"LORE_NOW":                   true, // the clock (tests): an expired allow or row
	"LORE_ISOLATE_TEST":          true, // a test's isolated home
}

// snapRunEnv are the LORE_* variables that change how a command runs or
// what it prints, and nothing a read of the stores returns: a kept answer
// holds under any value. LORE_TRACE first (devco:D-1110: turned on to see
// why a commit hook is slow, it made the traced hook build its index in
// full and show a different hook from the one asked about).
var snapRunEnv = map[string]bool{
	envTrace:                  true,
	"LORE_GIT_FAST":           true, // in-process git reader or git itself: the same answer
	EnvGitHook:                true,
	"LORE_HOOK_BIN":           true,
	"LORE_HOOK_TIMEOUT":       true,
	"LORE_ACTOR":              true, // who writes; a read is the same for everyone
	"LORE_HUMAN":              true,
	"LORE_SESSION":            true,
	"LORE_AGENT_DISPLAY":      true,
	"LORE_NO_DETECT":          true,
	"LORE_ALLOW_NETWORK_FS":   true,
	"LORE_ALLOW_ROOT":         true,
	"LORE_REFUSE_REAL_HOME":   true, // a refused run reads nothing; a run that passes reads as without it (devco:D-1140)
	"LORE_ALLOW_ROW_DROP":     true,
	"LORE_GITHUB_API":         true,
	"LORE_LIVE_AUTOPUSH":      true,
	"LORE_LOCK_WAIT":          true,
	"LORE_NO_FETCH":           true, // what is fetched shows in the clones' snapshot
	"LORE_NO_STORE_FETCH":     true,
	"LORE_OFFLINE":            true,
	"LORE_NO_UPDATE_CHECK":    true,
	"LORE_NO_UPGRADE_NOTICE":  true,
	"LORE_VERSION_PIN":        true,
	"LORE_PUSH_CLAIMS":        true,
	"LORE_READ_ONLY":          true,
	"LORE_READ_SERVER":        true, // the read server answers what the App would
	"LORE_REVIEW_ANSWERS":     true,
	"LORE_RIDE_ACTIVE":        true,
	"LORE_SSH_SHARE":          true, // how git reaches a host, not what it fetches (devco:D-1151)
	"LORE_STORE_MAINT_CHILD":  true,
	"LORE_SYNC_ALLOW_SECRETS": true,
	"LORE_SYNC_QUIET":         true,
}

// snapTestEnvPrefix starts the test seams' variables: hashed, as a test
// that sets one may change anything.
const snapTestEnvPrefix = "LORE_TEST_"

// snapEnvStamped reports whether the config stamp hashes the variable
// name: one a read depends on, or a test seam. A LORE_* name lore does
// not read cannot change an answer and is left out.
func snapEnvStamped(name string) bool {
	return snapReadEnv[name] || strings.HasPrefix(name, snapTestEnvPrefix)
}
