# Link commits to tasks

**In short:** a commit is one saved change in git. Linking a commit to a task records "this task was done in that commit", so later you can ask "which commit fixed the pricing page?" or "what was this commit for?". `lore task done --commit` also lets lore notice when your change reaches `main`.

## What it is and when you want it

Git knows what changed. lore knows why: the task, the decision or the memory behind the change. A **link** joins the two. You want links when you look back at old work: a reviewer reads a commit and wants the task behind it, or you want to see every commit that belonged to one task.

There are two ways to connect a task with code:

- `lore link add --entity <id> --commit <sha>` records a link from any row (a task, a decision, a mission) to a commit. `lore link list` and `lore commit-show` read the links back.
- `lore task done --id <id> --commit <sha>` finishes the task and remembers the commit. `--commit` takes a sha, `HEAD` or a branch, and the task records the full sha it names at that moment (a value that names no commit in the repository is refused), so the merge watch in another clone checks your commit, never theirs. lore then watches for that commit on `main` and marks the task *merged* (the change is in `main`) when it gets there. `lore task merged` marks it by hand when lore cannot see the merge.

A *sha* is the id git gives a commit, like `05513aa…`. `git log --oneline` shows the short form; `git rev-parse HEAD` prints the full sha of your last commit.

Alice (an agency developer) fixes the price on the client's pricing page in `github.com/client/website`.

## Before you start

- lore set up in a repo with a remote, and the basics from [Tasks](tasks.md).

## Step 1 — Commit and push your change

Commit as usual. If you finished another task earlier, lore has already written it into `main` on GitHub, so pull before you push (see [Tasks › Pitfalls](tasks.md#pitfalls)):

<!-- example: tasks#push-after-done -->
```console
# alice, in website
$ git commit -qm 'Fix the Pro plan price on the pricing page'
lore: added 5 lore row file(s) to this commit: .lore/data/_meta.json, .lore/data/memories/mem_05e9…4603.json, .lore/data/reminders/rmd_b69e…5ed7.json, .lore/data/reminders/rmd_0aae…a61f.json, .lore/data/task_views/tvw_4c59…6c38.json (lore's rows travel with your commits)
$ git push -q origin main
lore: added "lore: land 4 rows (_root)" to main (tlt_7a67…9504, tlt_b4f4…a5b0, tsk_2ad3…f891, tsk_54fe…28f2)
ERROR: [E_PUSH_AGAIN] lore added 'lore: land 4 rows (_root)' to main (rows that finished in live land with your push); run git push again
  hint: the commit only adds .lore/data files of rows that finished in live; the same git push now sends it (a script that pushes once can retry on E_PUSH_AGAIN, exit 23)
lore live: pushed waiting live writes commit 601d285 to origin refs/lore/live
error: failed to push some refs to '/srv/git/github.com/client/website'
(exit 1)
$ git pull -q --rebase origin main && git push -q origin main
```
<!-- /example -->

If you run `lore sync` instead of the second `git push`, it does not land those rows a second time on the remote: it says they wait in your unpushed commit and names `git push origin main`, so your main never diverges from the remote's.

## Step 2 — Link the commit to the task

`--commit HEAD` means "my last commit". lore fills in the commit's message, author and time from git.

<!-- example: tasks#link -->
```console
# alice, in website
$ lore link add --entity tsk_162d…9666 --commit HEAD
lore: wrote ~/work/website/.lore/data/commit_links/cml_6a86…ed8c.json
✓ linked 86dbae47 → tasks/tsk_162d…9666  (cml_6a86…ed8c)
  message: lore: land 4 rows (_root)
$ lore link list --entity tsk_162d…9666
cml_6a86…ed8c  86dbae47 → tasks/tsk_162d…9666 — lore: land 4 rows (_root)
```
<!-- /example -->

## Step 3 — Find the rows behind a commit

`lore commit-show` lists every row linked to one commit. Give it the full sha, a unique short sha of 7 or more characters (any case, as `git log --oneline` prints it), or any revision git understands, such as `HEAD` or `HEAD~1`:

<!-- example: tasks#commit-show -->
```console
# alice, in website
$ lore commit-show --id $(git rev-parse HEAD)
Commit 86dbae476bd6 — 1 linked entities:
  tasks/tsk_162d…9666
$ lore commit-show --id HEAD
Commit 86dbae476bd6 — 1 linked entities:
  tasks/tsk_162d…9666
$ lore commit show --id $(git rev-parse HEAD)
Commit 86dbae476bd6 — 1 linked entities:
  tasks/tsk_162d…9666
```
<!-- /example -->

A rebase or an amend gives your commits new ids. lore's post-rewrite hook moves every link of a rewritten commit to its new id, so `lore commit show --id <new-sha>` lists the rows; a rewrite made without lore's hooks leaves links on the old commits, `lore doctor` names them (`commit_links: … on no branch`), and `lore link remap --pair <old>=<new>` moves them. When the old commit is gone from the repository (`git filter-repo` drops it), doctor names the link as a commit that no longer exists, and `lore commit show` ends with `note: commit <sha> does not exist in this repository` (`commit_missing: true` in JSON).

`lore commit show` (with a space) is the same command under the `commit` group and prints the same list. A short sha that two linked commits share is refused with `E_AMBIGUOUS_ID`, which lists both shas; add characters until one is left. A word that is neither a sha nor a git revision is refused with `E_INVALID_INPUT`.

## Step 4 — Finish the task with its commit

`lore task done --commit` records the commit on the task. When that commit is on `main`, lore marks the task merged, and `lore task list --status done` says how it found out (`found by: ancestry` means "the commit is part of main's history"):

<!-- example: tasks#done-with-commit -->
```console
# alice, in website
$ lore task done --id tsk_162d…9666 --commit $(git rev-parse HEAD) --no-lesson
lore: wrote tasks/tsk_162d…9666 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_162d…9666.json is unchanged)
✓ tsk_162d…9666 done (commit 86dbae4, linked); waiting for merge
$ lore sync
lore live: pushed waiting live writes commit 9b40ce7 to origin refs/lore/live
lore live: landed on main (05513aa); leaves live once main is fetched
lore live: 4 row(s) left live (main holds them)
$ lore task list --status done
✓ tsk_162d…9666 merged 10:04 (found by: ancestry, 86dbae4)
✓ tsk_2ad3…f891 Send the invoice reminder before Friday's demo [high] due:2026-11-06
✓ tsk_162d…9666 Fix the typo on the pricing page [medium]  ✓ done · merged 10:04
```
<!-- /example -->

## Step 5 — Mark a task merged by hand

Sometimes lore cannot see the merge: the task has no commit, or the change reached `main` in a way lore cannot trace. `lore task merged` records it yourself:

<!-- example: tasks#merged -->
```console
# alice, in website
$ lore task add --title 'Shrink the hero image'
lore: wrote tasks/tsk_4f89…b64b on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_4f89…b64b.json is unchanged)
✓ tsk_4f89…b64b — Shrink the hero image [medium]
  on tasklist tlt_7a67…9504 "default" (the default; --tasklist picks another)
$ lore task done --id tsk_4f89…b64b --no-lesson
lore: wrote tasks/tsk_4f89…b64b on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_4f89…b64b.json is unchanged)
✓ tsk_4f89…b64b done
$ lore task merged --id tsk_4f89…b64b
lore: wrote tasks/tsk_4f89…b64b on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_4f89…b64b.json is unchanged)
✓ tsk_4f89…b64b merged (marked by hand, 10:05)
```
<!-- /example -->

Merged matters when another task waits for this one with `--after <id>:merged` (see [Team › How it works › Done, then merged](../team/how-it-works.md#done-then-merged)).

## Step 6 — Remove a link

`lore link list` shows every link with its id (`cml_…`). `lore link remove` deletes one; lore asks first, and without a terminal it stops with `E_NEEDS_CONFIRM` until you add `--yes`:

<!-- example: tasks#link-remove -->
```console
# alice, in website
$ lore link list
cml_6a86…ed8c  86dbae47 → tasks/tsk_162d…9666 — lore: land 4 rows (_root)
$ lore link remove --id cml_6a86…ed8c
ERROR: [E_NEEDS_CONFIRM] link remove cml_6a86…ed8c?
  hint: ask the person, then rerun with --yes
(exit 26)
$ lore link remove --id cml_6a86…ed8c --yes
lore: wrote ~/work/website/.lore/data/commit_links/cml_6a86…ed8c.json
✓ link cml_6a86…ed8c removed
```
<!-- /example -->

## Try it

The shortest path from a commit to its task, using the commands above:

<!-- example: tasks#link only=1 -->
```console
# alice, in website
$ lore link add --entity tsk_162d…9666 --commit HEAD
lore: wrote ~/work/website/.lore/data/commit_links/cml_6a86…ed8c.json
✓ linked 86dbae47 → tasks/tsk_162d…9666  (cml_6a86…ed8c)
  message: lore: land 4 rows (_root)
```
<!-- /example -->

## Pitfalls

- **`HEAD` means the commit you are on now.** `lore commit show --id HEAD` resolves `HEAD` in the folder you run it from; after another commit, the linked one is `HEAD~1`. `lore link list --commit` still matches only the full sha.
- **A rebase changes the sha.** `git pull --rebase` gives your commit a new id. Link the commit after you push, as in Step 1 to 2, so the link points at the commit that is really on `main`.
- **`lore task show` does not print the commit.** Its `commit:` line is the task's commitment (how sure it is), not a git commit. Use `lore link list --entity <id>` or `lore task list --status done`.
- **A squash merge keeps the link through the `Lore-Task` trailer.** While you hold a claim on a task, lore's `commit-msg` hook adds a `Lore-Task: <id>` line to the end of your commit messages (only when the task row lives in the repo you commit to, a client repo's own task included). Only a claim adds it: `lore task start` writes no claim, so a task you only started gets no trailer; claim it (`lore task claim --id <id> --push` on a code repo) before you commit. A squash or rebase merge that keeps that line lets lore find the merge on `main` even though the commit sha changed; without it, use Step 5. When the merge dropped the line and the branch is deleted, the task's commit is on no branch and no commit carries its trailer: the next `lore sync` and `lore doctor` (a `lost_merge` note) name the task and `lore task merged --id <id>`; if the branch is not deleted, the person who finished the task (the note names them and the branch) pushes it again. A commit this clone does not have at all is a different case: a teammate's task done on a branch you have not fetched. Then the note says the commit is `not fetched here` and the next step is `git fetch`, then `lore sync`; it is gone once the branch is fetched. See [How it works](../team/how-it-works.md).
- **Links are saved like other rows.** `link add` writes a file to `.lore/data` ("not committed — commit them with your change"); commit it, or your teammates will not see the link. In a repo linked to an org store folder (`lore org link`), with or without `lore init`, the link goes to that folder like every other add and `lore sync` sends it; the repo's project is the linked folder's.

## Related

- [Tasks](tasks.md): add, finish and order tasks.
- [Team commands › lore task done](../team/commands.md#lore-task-done) and [lore task merged](../team/commands.md#lore-task-merged): `--pr` and how merges are found in a team.
- [Run log](run-log.md): how long each try at the work took.
