#!/usr/bin/env bash
# testhome.sh: the home guard of every repo script that runs lore (devco:D-1140, bug hunt H-402).
#
#   source tests/lib/testhome.sh    LORE_REFUSE_REAL_HOME=1 for every lore this script starts
#   testhome_enter DIR              testhome_scrub, then HOME=DIR (made) and testhome_require
#   testhome_scrub                  pin the Go caches where they are; unset LORE_HOME and XDG_*
#   testhome_require                exit 1 unless HOME is a home of the script's own
#   testhome_env FILE               source FILE (a world's env.sh) or exit 1 when it is missing,
#                                   then testhome_require
#
# Why: a test, bench or world script gives each lore it starts a HOME of its own. One whose env file
# was missing ran `lore sync` with the caller's HOME (it removed the real ~/.lore/cache and fetched the
# real store clones); a `lore fix --all` with the real HOME cloned test stores into the real ~/.lore.
# With LORE_REFUSE_REAL_HOME=1 lore itself stops before touching the account's home (its passwd entry,
# not $HOME), and testhome_require stops the script before its first lore run. A LORE_HOME or XDG folder
# inherited from the caller (a preview build's LORE_HOME) points a moved HOME back into the real one,
# so testhome_enter drops them. internal/repoguard TestScriptsSourceTestHome fails a script under tests/
# that runs lore without sourcing this file, directly or through the lib it sources.

export LORE_REFUSE_REAL_HOME=1

# testhome_account_home prints the home the user database gives this account ("" when unknown).
testhome_account_home() {
  local h=""
  if command -v getent >/dev/null 2>&1; then
    h=$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f6)
  fi
  if [ -z "$h" ] && command -v dscl >/dev/null 2>&1; then
    h=$(dscl . -read "/Users/$(id -un)" NFSHomeDirectory 2>/dev/null | sed -n 's/^NFSHomeDirectory: *//p')
  fi
  if [ -z "$h" ] && command -v python3 >/dev/null 2>&1; then
    h=$(python3 -I -c 'import os, pwd; print(pwd.getpwuid(os.getuid()).pw_dir)' 2>/dev/null)
  fi
  printf '%s\n' "$h"
}

# testhome_real DIR prints DIR with its links resolved ("" when it does not exist).
testhome_real() { (cd "$1" 2>/dev/null && pwd -P); }

# testhome_pin_go keeps the Go caches where the caller has them, so a go build after HOME moves does
# not start from an empty cache in the new home (whose module files go makes read-only). Call it while
# HOME and XDG_* are still the caller's: go env resolves them against the current ones.
testhome_pin_go() {
  command -v go >/dev/null 2>&1 || return 0
  local k v
  for k in GOCACHE GOMODCACHE GOPATH; do
    if [ -z "${!k:-}" ]; then
      v=$(go env "$k" 2>/dev/null) && [ -n "$v" ] && export "$k=$v"
    fi
  done
  return 0
}

# testhome_scrub pins the Go caches (testhome_pin_go), then drops what would point a moved HOME back
# into the caller's: LORE_HOME and the XDG folders (git and lore read the global config and ignore
# files there). Run it before HOME moves.
testhome_scrub() {
  testhome_pin_go
  unset LORE_HOME XDG_CONFIG_HOME XDG_CACHE_HOME XDG_DATA_HOME XDG_STATE_HOME
}

# testhome_require exits 1 naming the problem unless HOME is set, absolute and not the account's home,
# and LORE_HOME (when set) is not in the account's home outside HOME.
testhome_require() {
  local acct real h lh
  case "${HOME:-}" in
    /*) ;;
    *) echo "testhome: HOME is unset or relative (${HOME:-unset}): give this script a home of its own (testhome_enter DIR)" >&2; exit 1 ;;
  esac
  acct=$(testhome_account_home)
  [ -n "$acct" ] || return 0
  real=$(testhome_real "$acct")
  h=$(testhome_real "$HOME")
  if [ -n "$real" ] && [ "$h" = "$real" ]; then
    echo "testhome: HOME is this account's own home ($acct): give this script a home of its own (testhome_enter DIR, or the env file of its world)" >&2
    exit 1
  fi
  if [ -n "${LORE_HOME:-}" ] && [ -n "$real" ]; then
    lh=$(testhome_real "$(dirname "$LORE_HOME")")
    case "$lh/" in
      "$h"/*) ;;
      "$real"/*) echo "testhome: LORE_HOME ($LORE_HOME) is in this account's own home ($acct): unset it (testhome_scrub)" >&2; exit 1 ;;
    esac
  fi
  return 0
}

# testhome_enter DIR makes DIR the script's HOME (absolute, made when missing) and checks it.
testhome_enter() {
  [ -n "${1:-}" ] || { echo "testhome: usage: testhome_enter DIR" >&2; exit 2; }
  mkdir -p "$1" || exit 1
  testhome_scrub # the Go caches resolved against the caller's HOME, before it moves
  HOME=$(cd "$1" && pwd)
  export HOME
  testhome_require
}

# testhome_env FILE sources a world's env file, which sets the HOME its lore runs use; a missing file
# stops the script instead of letting it run with the caller's HOME.
testhome_env() {
  if [ ! -r "${1:-}" ]; then
    echo "testhome: env file ${1:-(none)} is missing: refusing to run lore with the caller's HOME" >&2
    exit 1
  fi
  # shellcheck disable=SC1090
  source "$1"
  testhome_require
}
