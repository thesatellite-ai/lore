#!/usr/bin/env bash
# hostile-env.sh: run a command (the gate's unit tests) under a caller environment that would change
# how lore behaves, and fail when anything was written into it (devco:D-1153, bug hunt H-414).
#
#   tests/lib/hostile-env.sh go test -p 8 ./...
#
# Sets LORE_HOME, LORE_SETUP, LORE_ACTOR, LORE_OFFLINE, the XDG base folders and GIT_DIR, GIT_WORK_TREE,
# GIT_INDEX_FILE and GIT_CONFIG_GLOBAL to folders of a throwaway directory (removed at exit), plus
# LORE_REFUSE_REAL_HOME=1, then runs the command. Every Go test package imports internal/testenv/hermetic,
# which drops these before its first test, so the tests must pass exactly as in a clean shell; a test that
# still reads one fails, and one that wrote into those folders fails this script after the command.
# Why: a landing script exported LORE_HOME for the repo's lore hooks, and three ops/stores tests printed
# that path instead of ~/.lore; a git hook that runs go test passes GIT_DIR and GIT_INDEX_FILE.
set -uo pipefail
# shellcheck source=tests/lib/testhome.sh
source "$(dirname "${BASH_SOURCE[0]}")/testhome.sh" # LORE_REFUSE_REAL_HOME=1, as in the hostile caller below

if [ "$#" -lt 1 ]; then
  echo "usage: $0 <command> [args...]" >&2
  exit 2
fi

hostile=$(mktemp -d "${TMPDIR:-/tmp}/lore-hostile-env.XXXXXX") || exit 1
trap 'chmod -R u+w "$hostile" 2>/dev/null; rm -rf "$hostile"' EXIT

# The go command reads the XDG folders too: pin its caches and settings where they are first, so the
# build keeps the caller's cache and only the tests see the hostile values.
for k in GOCACHE GOMODCACHE GOPATH GOENV; do
  if [ -z "${!k:-}" ]; then
    v=$(go env "$k") || exit 1
    export "$k=$v"
  fi
done

for d in lore setup xdg-config xdg-cache xdg-data xdg-state git work; do
  mkdir -p "$hostile/$d"
done
export LORE_HOME="$hostile/lore" LORE_SETUP="$hostile/setup" LORE_ACTOR=hostile-caller LORE_OFFLINE=1
export XDG_CONFIG_HOME="$hostile/xdg-config" XDG_CACHE_HOME="$hostile/xdg-cache"
export XDG_DATA_HOME="$hostile/xdg-data" XDG_STATE_HOME="$hostile/xdg-state"
export GIT_DIR="$hostile/git" GIT_WORK_TREE="$hostile/work" GIT_INDEX_FILE="$hostile/git/index"
export GIT_CONFIG_GLOBAL="$hostile/gitconfig"

"$@"
rc=$?

# The go command keeps its own telemetry counters in $XDG_CONFIG_HOME/go: the go tool's files, not a test's.
written=$(find "$hostile" -mindepth 2 -not -path "$hostile/xdg-config/go" -not -path "$hostile/xdg-config/go/*" 2>/dev/null | head -20)
if [ -n "$written" ] || [ -e "$hostile/gitconfig" ]; then
  echo "hostile-env: a test wrote into the caller's LORE_HOME, LORE_SETUP, XDG or git folders (it read the caller's environment instead of its own; every test package must import internal/testenv/hermetic):" >&2
  printf '%s\n' "$written" >&2
  [ -e "$hostile/gitconfig" ] && echo "$hostile/gitconfig" >&2
  [ "$rc" -eq 0 ] && rc=1
fi
exit "$rc"
