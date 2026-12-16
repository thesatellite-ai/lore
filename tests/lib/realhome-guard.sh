#!/usr/bin/env bash
# realhome-guard.sh: fail a gate step that touched the lore home of the account running it (devco:D-1104).
#
#   tests/lib/realhome-guard.sh snap <file>     record the shape of $HOME/.lore in <file>
#   tests/lib/realhome-guard.sh check <file>    compare $HOME/.lore with <file>; exit 1 naming each change
#   tests/lib/realhome-guard.sh run -- <cmd...> snap, run the command, check (a failed command keeps its exit code)
#
# Every test and script gives its lore runs a home of their own (tests: testenv.GuardHome, scripts: HOME=$(mktemp -d)),
# so a gate step never changes the account's own ~/.lore. The shape is what a leaked lore run changes: whether the
# lore home exists, its top-level names, the mtimes of config.yaml, README.md and machine.json, and the store clone
# folders under stores/ (a leaked run cloned the stores a test repo's .lore/stores.yaml named into a real lore home).
# LORE_GUARD_HOME overrides $HOME (the guard's own test).
set -uo pipefail

shape() {
  local h="${LORE_GUARD_HOME:-$HOME}/.lore" f m
  if [ ! -d "$h" ]; then
    echo "no lore home"
    return
  fi
  echo "lore home"
  (cd "$h" && ls -A | sed 's/^/top: /')
  for f in config.yaml README.md machine.json; do
    if [ -e "$h/$f" ]; then
      m=$(stat -c %Y "$h/$f" 2>/dev/null || stat -f %m "$h/$f")
      echo "file: $f $m"
    fi
  done
  if [ -d "$h/stores" ]; then
    (cd "$h/stores" && find . -mindepth 2 -maxdepth 2 -type d | LC_ALL=C sort | sed 's|^\./|store: |')
  fi
}

case "${1:-}" in
snap)
  [ -n "${2:-}" ] || { echo "usage: $0 snap <file>" >&2; exit 2; }
  shape >"$2"
  ;;
check)
  [ -r "${2:-}" ] || { echo "usage: $0 check <file> (from snap)" >&2; exit 2; }
  now=$(shape)
  if [ "$now" != "$(cat "$2")" ]; then
    echo "realhome-guard: the lore home of this account (${LORE_GUARD_HOME:-$HOME}/.lore) changed during the step: a lore run used the account's own HOME instead of a home of its test or script (set HOME or LORE_HOME of every lore it starts):" >&2
    diff <(cat "$2") <(echo "$now") | grep '^[<>]' | sed 's/^</  before:/; s/^>/  after: /' >&2
    exit 1
  fi
  ;;
run)
  shift
  [ "${1:-}" = "--" ] && shift
  [ "$#" -gt 0 ] || { echo "usage: $0 run -- <cmd...>" >&2; exit 2; }
  snapfile=$(mktemp)
  trap 'rm -f "$snapfile"' EXIT
  shape >"$snapfile"
  "$@"
  rc=$?
  bash "${BASH_SOURCE[0]}" check "$snapfile" || { [ "$rc" -eq 0 ] && rc=1; }
  exit "$rc"
  ;;
*)
  echo "usage: $0 snap <file> | check <file> | run -- <cmd...>" >&2
  exit 2
  ;;
esac
