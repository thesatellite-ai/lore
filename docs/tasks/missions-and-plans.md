# Missions and plans

**In short:** a mission is a bigger goal that holds many tasks, like "Open the online shop". A plan is a written note about how you will get there. A plan file turns a short list in a text file into a mission with its tasks in one command, and a handoff is a "here is where I stopped" note that shows up in someone's inbox.

## What it is and when you want it

One task is one step. Most real goals need many steps in an order: take the photos, then write the product pages, then send the launch email. A **mission** is the folder that holds those tasks, with a target date and a status (`active`, `paused`, `done` or `cancelled`). `lore mission status` shows the whole goal at a glance: what is ready to start, what waits for something else, and what is done.

A **plan** is a written note with a title and a body, such as "Collect emails on the home page first, then send one newsletter a month." Use it to write down the idea before you split it into tasks.

A **plan file** is a small YAML file (a plain text format of `name: value` lines) that lists a mission and its tasks. `lore mission apply` reads it and creates everything at once. Running it again adds nothing, so you can keep the file in the repo and apply it safely. If any task of the file is refused (a `timebox` that is no duration, say), nothing is written: the error names the task, and once the file is fixed the next run creates everything.

A **handoff** is a short note for a person, like a sticky note on their desk: "Two of the three sections are written; the team photo is still missing." It appears in their `lore inbox` until they mark it read.

Alice (an agency developer) plans the client's online shop in `github.com/client/website`.

## Before you start

- lore set up in the repo, and the basics from [Tasks](tasks.md).
- Mission ids look like `msn_7a67…9504`; copy the full id from `lore mission list`.

## Step 1 — Add a mission and its tasks

`lore mission add` takes a title, an optional `--target` date and a `--body`. Attach tasks with `--mission <id>` when you add them, or later with `lore task edit --id <id> --mission <id>`. `--after` makes a task wait for another (see [Tasks › Step 9](tasks.md#step-9--make-one-task-wait-for-another)).

<!-- example: missions#mission-add -->
```console
# alice, in website
$ lore mission add --title 'Open the online shop' --target 2026-11-30 --body 'The shop goes live with ten products and a launch email.'
lore: wrote missions/msn_7a67…9504 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/missions/msn_7a67…9504.json is unchanged)
✓ msn_7a67…9504 — Open the online shop
lore live: (live, kept here: `lore sync` or your next `git push` sends live writes; `lore config set --key live.autopush --value true` sends each write at once)
$ lore task add --title 'Take the product photos' --mission msn_7a67…9504
lore: wrote task_lists/tlt_2ad3…f891 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/task_lists/tlt_2ad3…f891.json is unchanged)
lore: wrote tasks/tsk_162d…9666 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_162d…9666.json is unchanged)
✓ tsk_162d…9666 — Take the product photos [medium]
  created tasklist tlt_2ad3…f891 "default" for tasks added without --tasklist
$ lore task add --title 'Write the product pages' --mission msn_7a67…9504 --after tsk_162d…9666
lore: wrote tasks/tsk_54fe…28f2 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_54fe…28f2.json is unchanged)
✓ tsk_54fe…28f2 — Write the product pages [medium]
  on tasklist tlt_2ad3…f891 "default" (the default; --tasklist picks another)
$ lore task add --title 'Send the invoice reminder'
lore: wrote tasks/tsk_05e9…4603 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_05e9…4603.json is unchanged)
✓ tsk_05e9…4603 — Send the invoice reminder [medium]
  on tasklist tlt_2ad3…f891 "default" (the default; --tasklist picks another)
$ lore task edit --id tsk_05e9…4603 --mission msn_7a67…9504
lore: wrote tasks/tsk_05e9…4603 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_05e9…4603.json is unchanged)
✓ tsk_05e9…4603 updated
```
<!-- /example -->

## Step 2 — List and show missions

`lore mission list` shows open missions with how many tasks each holds. `lore mission show` adds the body and the tasks.

<!-- example: missions#mission-list -->
```console
# alice, in website
$ lore mission list
msn_7a67…9504 [active] Open the online shop   (3 tasks)
$ lore mission show --id msn_7a67…9504
msn_7a67…9504
  title:  Open the online shop
  status: active
  target: 2026-11-30
The shop goes live with ten products and a launch email.
Tasks:
  tsk_162d…9666 [todo] Take the product photos
  tsk_54fe…28f2 [todo] Write the product pages
  tsk_05e9…4603 [todo] Send the invoice reminder
created 2026-11-02T10:00:05Z by alice · updated 2026-11-02T10:00:05Z by alice
```
<!-- /example -->

## Step 3 — See the whole mission at a glance

`lore mission status` sorts every task of the mission into a state: `ready` (can start now), `waiting` (waits for another task, and says which), `done`, and the team states `claimed` (an agent has put its name on it), `gated` (waits for a person to say yes), `expired` (the agent's claim ran out) and `blocked` (see [Agents](../team/agents.md)). When the photos are done, the product pages become ready.

<!-- example: missions#mission-status -->
```console
# alice, in website
$ lore mission status --id msn_7a67…9504
msn_7a67…9504 Open the online shop   3 tasks · 0 done · 0 claimed · 2 ready · 1 waiting · 0 gated · 0 expired · 0 blocked
  ready     tsk_05e9…4603  Send the invoice reminder                 
  ready     tsk_162d…9666  Take the product photos                   
  waiting   tsk_54fe…28f2  Write the product pages                   waits for tsk_162d…9666 to be done (todo)
$ lore task done --id tsk_162d…9666 --no-lesson
lore: wrote tasks/tsk_162d…9666 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_162d…9666.json is unchanged)
✓ tsk_162d…9666 done
$ lore mission status --id msn_7a67…9504
msn_7a67…9504 Open the online shop   3 tasks · 1 done · 0 claimed · 2 ready · 0 waiting · 0 gated · 0 expired · 0 blocked
  done      tsk_162d…9666  Take the product photos      alice        not merged yet
  ready     tsk_05e9…4603  Send the invoice reminder                 
  ready     tsk_54fe…28f2  Write the product pages                   
```
<!-- /example -->

`lore task list --mission <id>` lists only the open tasks of one mission:

<!-- example: missions#mission-tasks -->
```console
# alice, in website
$ lore task list --mission msn_7a67…9504
○ tsk_54fe…28f2 Write the product pages [medium]
○ tsk_05e9…4603 Send the invoice reminder [medium]
```
<!-- /example -->

## Step 4 — Change, find, pause and finish a mission

`lore mission edit` changes only the fields you pass. `lore mission search` finds missions by a word in the title or body.

<!-- example: missions#mission-edit -->
```console
# alice, in website
$ lore mission edit --id msn_7a67…9504 --target 2026-12-07 --title 'Open the online shop before Christmas'
lore: wrote missions/msn_7a67…9504 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/missions/msn_7a67…9504.json is unchanged)
✓ msn_7a67…9504 updated
$ lore mission search --query christmas
msn_7a67…9504 [active] Open the online shop before Christmas
```
<!-- /example -->

Pause a mission you have put on hold, and resume it when you pick it up again:

<!-- example: missions#pause -->
```console
# alice, in website
$ lore mission pause --id msn_7a67…9504
lore: wrote missions/msn_7a67…9504 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/missions/msn_7a67…9504.json is unchanged)
✓ msn_7a67…9504 paused
$ lore mission list
msn_7a67…9504 [paused] Open the online shop before Christmas   (3 tasks)
$ lore mission resume --id msn_7a67…9504
lore: wrote missions/msn_7a67…9504 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/missions/msn_7a67…9504.json is unchanged)
✓ msn_7a67…9504 resumed
```
<!-- /example -->

`lore mission done` closes it. Finished missions leave the normal list; `--all` shows them.

<!-- example: missions#mission-done -->
```console
# alice, in website
$ lore mission done --id msn_7a67…9504
lore: wrote missions/msn_7a67…9504 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/missions/msn_7a67…9504.json is unchanged)
✓ msn_7a67…9504 completed
warning: 2 task(s) of this mission are still open; they stay open: tsk_54fe…28f2 Write the product pages, tsk_05e9…4603 Send the invoice reminder; close each with lore task done --id <id> or lore task cancel --id <id> (list them: lore task list --mission msn_7a67…9504) (W_OPEN_TASKS)
$ lore mission list
(no missions)
$ lore mission list --all
msn_7a67…9504 [done] Open the online shop before Christmas   (3 tasks)
```
<!-- /example -->

Delete is for mistakes only. lore asks first; without a terminal it stops with `E_NEEDS_CONFIRM` until you add `--yes`:

<!-- example: missions#mission-delete -->
```console
# alice, in website
$ lore mission add --title 'Test mission, please ignore'
lore: wrote missions/msn_c0f3…b5b8 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/missions/msn_c0f3…b5b8.json is unchanged)
✓ msn_c0f3…b5b8 — Test mission, please ignore
$ lore mission delete --id msn_c0f3…b5b8
ERROR: [E_NEEDS_CONFIRM] run mission delete?
  hint: ask the person, then rerun with --yes
(exit 26)
$ lore mission delete --id msn_c0f3…b5b8 --yes
lore: wrote missions/msn_c0f3…b5b8 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/missions/msn_c0f3…b5b8.json is unchanged)
✓ msn_c0f3…b5b8 moved to the trash (restore: lore trash restore --id msn_c0f3…b5b8)
```
<!-- /example -->

## Step 5 — Write a plan

`lore plan add` saves a written plan. `--title` and `--body` are both required. `lore plan edit --status` takes any word you like, such as `draft` or `approved`.

<!-- example: missions#plan-add -->
```console
# alice, in website
$ lore plan add --title 'Newsletter plan' --body 'Collect emails on the home page first, then send one newsletter a month.'
lore: wrote ~/work/website/.lore/data/plans/pln_76bd…3f10.json
✓ pln_76bd…3f10
$ lore plan list
pln_76bd…3f10  Newsletter plan [draft]  (0 tasks)
$ lore plan search --query newsletter
pln_76bd…3f10 Newsletter plan
$ lore plan edit --id pln_76bd…3f10 --status approved
lore: wrote ~/work/website/.lore/data/plans/pln_76bd…3f10.json
✓ plan pln_76bd…3f10 updated
```
<!-- /example -->

A plan note stays a note: it does not create tasks. To turn a list into tasks, use a plan file (next step).

## Step 6 — Turn a plan file into a mission with tasks

Write the mission and its tasks in a YAML file. Each task has a `key`, a short name you choose, so other tasks can say `after: [form]` ("after the form task").

<!-- example: missions#plan-file -->
```console
# alice, in website
$ cat newsletter.yaml
mission: {key: newsletter, title: "Start the monthly newsletter"}
tasks:
  - {key: form,  title: "Add the sign-up form to the home page", timebox: 90m}
  - {key: first, title: "Write the first newsletter", after: [form]}
  - {key: send,  title: "Send the first newsletter", after: [first]}
```
<!-- /example -->

`lore mission apply` creates the mission and every task, with the order you wrote down:

<!-- example: missions#mission-apply -->
```console
# alice, in website
$ lore mission apply --file newsletter.yaml
lore: wrote 4 live row(s) on this clone's refs/lore/live (not pushed yet; their files are unchanged)
✓ msn_d431…313a Start the monthly newsletter (created)
  tsk_b4f4…a5b0 Add the sign-up form to the home page  timebox 1h30m
  tsk_28f8…03df Write the first newsletter    after form
  tsk_4c59…6c38 Send the first newsletter     after first
$ lore mission status --id msn_d431…313a
msn_d431…313a Start the monthly newsletter   3 tasks · 0 done · 0 claimed · 1 ready · 2 waiting · 0 gated · 0 expired · 0 blocked
  ready     tsk_b4f4…a5b0  Add the sign-up form to the home page              0s (timebox 1h30m)
  waiting   tsk_4c59…6c38  Send the first newsletter                 waits for tsk_28f8…03df to be done (todo)
  waiting   tsk_28f8…03df  Write the first newsletter                waits for tsk_b4f4…a5b0 to be done (todo)
```
<!-- /example -->

Run it again and nothing new is made: lore finds each row again by its key and says `(found)`.

<!-- example: missions#mission-apply-again -->
```console
# alice, in website
$ lore mission apply --file newsletter.yaml
✓ msn_d431…313a Start the monthly newsletter (found)
  tsk_b4f4…a5b0 Add the sign-up form to the home page  timebox 1h30m
  tsk_28f8…03df Write the first newsletter    after form
  tsk_4c59…6c38 Send the first newsletter     after first
```
<!-- /example -->

### The plan file format

<!-- ds:block id=plan-file-yvvyg8c7 -->
| Field | Required | What it does |
|---|---|---|
| `mission.title` | yes | the mission's title |
| `mission.key` | no | a short name for the mission; a re-run finds the mission by it (without a key, by its exact title) |
| `mission.starts_at` | no | the mission's start date, `YYYY-MM-DD` only (a file is applied again later, so a relative date such as `next mon` is not accepted) |
| `mission.to` | no | where the mission goes in a team setup: `repo`, an org or a store folder (see [Team commands › lore mission apply](../team/commands.md#lore-mission-apply)) |
| `approvers` | no | team only: the people who may approve this mission's gates, as `["@alice"]` |
| `tasks[].key` | yes | a short name, unique in the file |
| `tasks[].title` | yes | the task's title |
| `tasks[].after` | no | keys of tasks this one waits for; they must come **earlier** in the file |
| `tasks[].timebox` | no | how long the task should take, like `90m` or `2h` |
| `tasks[].repo` | no | team only: which repo of a group the task belongs to |
| `tasks[].role` | no | team only: a role that `lore task next --role` matches, such as `coordinator` |
| `tasks[].gate` | no | team only: `required` makes the task wait for a person's approval |

## Step 7 — Leave a handoff and read your inbox

A handoff is for someone on the repo's *roster* (the list of people and agents lore knows in this repo). `lore actor register` puts you on it. Then `lore handoff add --for @handle` leaves the note, and `--task` says which task it is about. Here Alice leaves one for herself, for tomorrow morning:

<!-- example: missions#register -->
```console
# alice, in website
$ lore actor register
lore: wrote actors/act_3b62…e913 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/actors/act_3b62…e913.json is unchanged)
✓ act_3b62…e913 alice (@alice) already registered (refreshed) in the roster of this repo
```
<!-- /example -->

lore already knew Alice from `lore init`, so it says `already registered (refreshed)`; the handoff below still needs this step, or it is refused (see [Pitfalls](#pitfalls)).

<!-- example: missions#handoff -->
```console
# alice, in website
$ lore task add --title 'Write the about page'
lore: wrote tasks/tsk_f147…5139 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_f147…5139.json is unchanged)
✓ tsk_f147…5139 — Write the about page [medium]
  on tasklist tlt_2ad3…f891 "default" (the default; --tasklist picks another)
$ lore handoff add --for @alice --task tsk_f147…5139 --body 'Two of the three sections are written; the team photo is still missing'
lore: wrote handoffs/hnd_2537…6bbb on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/handoffs/hnd_2537…6bbb.json is unchanged)
✓ handoff hnd_2537…6bbb for @alice
$ lore inbox
-  handoff  @alice       tsk_f147…5139  Two of the three sections are written; the team photo is still missing
```
<!-- /example -->

`lore inbox` is the one place that shows what needs you: handoffs, tasks assigned to you, gates waiting for your approval, and more when you work in a team. `lore handoff ack` marks a handoff as read, and it leaves the inbox. `lore handoff search` still finds it. `lore inbox --everywhere` shows the inbox of every org you work in from any folder, each line naming its org ([See every task, from any folder](everyones-tasks.md)).

<!-- example: missions#handoff-ack -->
```console
# alice, in website
$ lore handoff ack --id hnd_2537…6bbb
lore: wrote handoffs/hnd_2537…6bbb on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/handoffs/hnd_2537…6bbb.json is unchanged)
✓ hnd_2537…6bbb acked
$ lore inbox
(inbox empty)
$ lore handoff search --query photo
hnd_2537…6bbb [acked] Two of the three sections are written; the team photo is still missing
```
<!-- /example -->

## Try it

The plan file from Step 6 is all you need. Save it as `newsletter.yaml` in your repo, then:

<!-- example: missions#mission-apply -->
```console
# alice, in website
$ lore mission apply --file newsletter.yaml
lore: wrote 4 live row(s) on this clone's refs/lore/live (not pushed yet; their files are unchanged)
✓ msn_d431…313a Start the monthly newsletter (created)
  tsk_b4f4…a5b0 Add the sign-up form to the home page  timebox 1h30m
  tsk_28f8…03df Write the first newsletter    after form
  tsk_4c59…6c38 Send the first newsletter     after first
$ lore mission status --id msn_d431…313a
msn_d431…313a Start the monthly newsletter   3 tasks · 0 done · 0 claimed · 1 ready · 2 waiting · 0 gated · 0 expired · 0 blocked
  ready     tsk_b4f4…a5b0  Add the sign-up form to the home page              0s (timebox 1h30m)
  waiting   tsk_4c59…6c38  Send the first newsletter                 waits for tsk_28f8…03df to be done (todo)
  waiting   tsk_28f8…03df  Write the first newsletter                waits for tsk_b4f4…a5b0 to be done (todo)
```
<!-- /example -->

## Pitfalls

**In a plan file, `after` must name an earlier task.** A task that waits for a task further down the file is refused before anything is created. Fix the file and apply it again:

<!-- example: missions#plan-errors -->
```console
# alice, in website
$ cat bad.yaml
mission: {title: "Bad plan"}
tasks:
  - {key: b, title: "Second", after: [a]}
  - {key: a, title: "First"}
$ lore mission apply --file bad.yaml
ERROR: [E_INVALID_INPUT] plan: task b is after a, which is not an earlier task of the plan
  hint: after: takes keys of earlier tasks, optionally with :done or :merged (e.g. backend:merged)
(exit 20)
```
<!-- /example -->

**A handoff needs a roster.** `--for @someone` this clone has no actor for fails. The usual cause for a new teammate or agent is a register (or `lore agent start`) still kept in their clone: they run `lore sync`, then you run `lore sync`, and the handoff works:

<!-- example: missions#handoff-unknown -->
```console
# alice, in website
$ lore handoff add --for @dave --body 'The logo files are in the shared drive'
ERROR: [E_NOT_FOUND] no actor "@dave"
  hint: if @dave was registered (or started with `lore agent start`) in another clone, they run `lore sync`, then you run `lore sync`; not registered yet: `lore actor register` (a person, run by them) or `lore agent start --label dave` (an agent, run by its owner); or pass an act_ id
(exit 27)
```
<!-- /example -->

Other traps:

- **Changing a title in the plan file does not change the task.** A re-run finds each task by its key and leaves it as it is. Use `lore task edit` to rename it.
- **Misspelled fields are ignored.** A field lore does not know, such as `afer:`, is skipped without a warning. Check the `after` part of the `mission apply` output.
- **`lore mission done` does not close the tasks.** You can close a mission that still has open tasks; they stay open, and lore prints a warning naming them (`W_OPEN_TASKS`) with the commands that close them.

## Related

- [Tasks](tasks.md): add, list, order and finish tasks.
- [Commitment and snooze](commitment-and-snooze.md): proposals and ideas.
- [Team use case › Agents on a mission](../team/use-cases/agents-mission.md): the same plan file with agents, gates and approvers.
- [Team commands › lore mission add](../team/commands.md#lore-mission-add), [lore mission status](../team/commands.md#lore-mission-status), [lore handoff add](../team/commands.md#lore-handoff-add) and [lore inbox](../team/commands.md#lore-inbox).
