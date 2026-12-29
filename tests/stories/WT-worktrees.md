# Story WT: worktrees of one clone in folders of two orgs (issue #96)

**Who.** Ada, the admin of the org `acme` (made-up names). Her setup covers `~/code/**`. She keeps a clone of `widgets/tools` in `~/elsewhere`, where no org answers, and a linked worktree of it in `~/code/tools-wt`, where `acme` does.

**Why.** Git worktrees share one git config, and `lore.clientrepo` lives there. Every commit wrote the answer of its own folder: a commit in the worktree set the mark, the next one in the main checkout removed it, so whether the main checkout's commit hook refused with no lore on `PATH` depended on where the last commit was made.

**Test.** `TestStoryWTWorktreesOfTwoOrgs` (tests/stories/WT_worktrees_test.go).

## Steps

1. `lore init` and a commit in the main checkout: no org, so no mark.
2. A commit in the worktree says it set `lore.clientrepo=true`. Commits in the main checkout and the worktree, in turn, keep the mark and print nothing about it.
3. `lore doctor` in either one warns that the worktrees resolve to different orgs and names each with its org.
4. The worktree is removed: the next commit in the main checkout removes the mark, nothing of lore's mark is left in the git config, and doctor is silent about worktrees.

## What must hold

- One clone has one mark, whichever worktree commits: the stricter answer, client, wins while a client worktree lives.
- A worktree's check never reads or fetches another org's store.
- A clone with one checkout has the same git config as before.
