#!/usr/bin/env bash
# compat-v0117.sh: run every test that needs the real lore v0.1.17 binary (task lore:test:compat-v0117).
#
#   tests/lib/compat-v0117.sh            from a clone that has the v0.1.17 tag (or LORE_OLD_BIN set)
#
# The public history starts at 0.1.18, so a clone of the public repository has no v0.1.17 tag and
# these tests skip there with one notice (tests/oldlore). Here LORE_COMPAT_REQUIRED=1 turns a missing
# old lore into a failure, so this run cannot pass by skipping: it runs them for real or fails. The
# release step runs it on the release commit (docs/DEVELOPMENT.md "Compatibility tests").
#
# The lists below name every such test; tests/oldlore TestCompatListNamesEveryOldLoreTest fails when a
# test that reaches the old binary is missing here.
set -euo pipefail
cd "$(dirname "$0")/../.."

JOURNEYS=(
  TestJourneyFirstWriteMovesOrgStore
  TestJourneyFormatPinLanding
  TestJourneyLand7DGitNameUpgrade
  TestJourneyLand7DTwoActors
  TestJourneyLoreHomeBesideOldLore
  TestJourneyMigrateCountMatchesDryRun
  TestJourneyMigrateKeepsBranchEdits
  TestJourneyMigrateWritesNothingToTheRemote
  TestJourneyMigrationCommitPassesTheHook
  TestJourneyMixedVersionsOneStore
  TestJourneyStaleCheckoutPullsInsteadOfMigrating
  TestJourneyStoreOnlyUpgrade
  TestJourneyTeammatePullAfterMigration
  TestJourneyUpgraderFormatPin
  TestJourneyUpgraderPersonalNotes
  TestJourneyUpgraderSetupPersonalStore
  TestJourneyUpgraderTeammatePullsTheFix
  TestJourneyUpgraderTwoMachines
  TestJourneyUpgraderUndo
)
STORIES=(
  TestStoryEMixedFormats
)
TEAM=(
  TestFinCompat_V017ExistingCloneSkipsTreeRows
  TestFinCompat_V017FreshCloneRefusesTreeRows
  TestFinCompat_V017LiveReadOnlyAfterLead
  TestFinCompat_V017LiveReadOnlyAfterTreeRow
)

# -run '^(A|B|...)$' of a list
runs() { local IFS='|'; printf "%s" "-run '^($*)\$'"; }

export LORE_COMPAT_REQUIRED=1
t=(task --taskfile Taskfile.lore.yml)
# every suite runs, so one run names every failure; the exit is non-zero when any failed
failed=()
"${t[@]}" test:journeys:part PART=compat PARALLEL=4 FILTER="$(runs "${JOURNEYS[@]}")" || failed+=(journeys)
"${t[@]}" test:stories:part PART=compat PARALLEL=4 FILTER="$(runs "${STORIES[@]}")" || failed+=(stories)
"${t[@]}" test:team:part PART=compat PARALLEL=4 FILTER="$(runs "${TEAM[@]}")" || failed+=(team)
if [ "${#failed[@]}" -gt 0 ]; then
  echo "compat v0.1.17: FAILED in ${failed[*]} (${#JOURNEYS[@]} journeys, ${#STORIES[@]} stories, ${#TEAM[@]} team tests run)" >&2
  exit 1
fi
echo "compat v0.1.17: ${#JOURNEYS[@]} journeys, ${#STORIES[@]} stories, ${#TEAM[@]} team tests passed"
