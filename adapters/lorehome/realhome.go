package lorehome

// realhome.go — LORE_REFUSE_REAL_HOME=1: a lore run that would use the
// account's own home stops before it touches anything (devco:D-1140, bug
// hunt H-402).
//
//	LORE_REFUSE_REAL_HOME unset ─▶ nothing checked (every person's lore)
//	set to 1 ─▶ account home = the user database's entry (passwd), never $HOME
//	   HOME is the account home                         ─▶ refused
//	   the lore home, or an XDG folder, lies under the
//	   account home but neither under a HOME of the run's
//	   own nor under the temp folder                     ─▶ refused
//	   no account home known                            ─▶ nothing to compare: runs
//
// Why: tests, benches, world generators and fixer scripts give every lore
// they start a HOME of their own. When one forgot (an env file that was
// missing, a step that ran before its HOME was set), lore ran in the
// person's real ~/.lore: a `lore sync` removed its cache and fetched the
// real store clones, a `lore fix --all` cloned test stores into it. Those
// harnesses set this variable, so the forgotten HOME is a refusal naming
// the fix instead of a write into the real home. HOME itself is compared
// with the user database, because a harness that moved HOME is exactly
// what the check needs to tell apart from one that did not.

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/fspath"
)

// EnvRefuseRealHome is the variable that turns the refusal on; RefuseOn is
// the one value that does.
const (
	EnvRefuseRealHome = "LORE_REFUSE_REAL_HOME"
	RefuseOn          = "1"
)

// xdgVars are the XDG folders lore and git read under a home (git's
// global config and ignore file, os.UserConfigDir, os.UserCacheDir).
var xdgVars = []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"}

// AccountHome is the home folder the user database gives the account that
// runs this process (not $HOME, which a harness moves): /etc/passwd's on
// Unix, the profile folder on Windows. "" when it cannot be read.
func AccountHome() string {
	var (
		u   *user.User
		err error
	)
	if runtime.GOOS == "windows" {
		u, err = user.Current()
	} else {
		// LookupId, not Current: without cgo, Current falls back to $HOME
		// when the account has no entry, which would make every moved HOME
		// look like the real one.
		u, err = user.LookupId(strconv.Itoa(os.Getuid()))
	}
	if err != nil || u == nil {
		return ""
	}
	return u.HomeDir
}

// RefuseRealHome checks e against account, the account's real home ("" =
// unknown). The error is E_INVALID_INPUT naming the variable, the folder
// that is the real one and how to give the run its own home.
func (e Env) RefuseRealHome(account string) error {
	if v, _ := e.Lookup(EnvRefuseRealHome); v != RefuseOn || account == "" {
		return nil
	}
	acct := fspath.Canonical(account) // a HOME reaching it through a link is the same folder
	runHome := ""
	if uh, err := e.UserHome(); err == nil && uh != "" {
		runHome = fspath.Canonical(uh)
		if runHome == acct {
			return realHomeErr("HOME is", account)
		}
	}
	// underReal: dir lies in the account home. A folder there that is still
	// inside the run's own (moved) HOME is the run's, and so is one inside a
	// temp folder that lies in the account home (Windows keeps the temp
	// folder under the profile, so every test home lives in the account
	// home there). An account home that is itself in the temp folder gets
	// no such pass: everything in it is the account's.
	tmp := ""
	if e.TempDir != nil {
		if t := e.TempDir(); t != "" {
			if rel, in := fspath.Rel(acct, t); in && rel != "." {
				tmp = t
			}
		}
	}
	underReal := func(dir string) bool {
		if _, in := fspath.Rel(acct, dir); !in {
			return false
		}
		if _, temp := fspath.Rel(tmp, dir); tmp != "" && temp {
			return false
		}
		if runHome != "" {
			if _, own := fspath.Rel(runHome, dir); own {
				return false
			}
		}
		return true
	}
	if h, err := e.Resolve(); err == nil && underReal(h.Dir) {
		return realHomeErr("the lore home "+h.Dir+" is in", account)
	}
	for _, k := range xdgVars {
		if v, ok := e.Lookup(k); ok && filepath.IsAbs(v) && underReal(v) {
			return realHomeErr(k+" ("+v+") is in", account)
		}
	}
	return nil
}

// realHomeErr is the one-line refusal: what is (or is in) the account's
// home, and how to run with a home of its own.
func realHomeErr(what, account string) error {
	return errs.New(errs.InvalidInput, EnvRefuseRealHome+"="+RefuseOn+" is set and "+what+" this account's own home ("+account+"): lore stops before touching it").
		WithHint("give the run a home of its own (for example HOME=\"$(mktemp -d)\", with LORE_HOME and the XDG_* folders unset or inside it), or unset " + EnvRefuseRealHome + " to use the real home on purpose")
}
