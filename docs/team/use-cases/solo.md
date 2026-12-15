# Solo developer

**In short:** you work alone in one repo and want no company setup at all. Lore works as before. Your rules, notes and tasks are files in `.lore/data`, saved with your code.

## The situation

One person, one repo. You want lore exactly as before: rules, notes and tasks in `.lore/data`, committed with your code. No company, no store (separate private notes repo), no teammates.

## The config

None. Without `~/.lore/config.yaml` there is no org (company setup). Your identity comes from your git email.

## The commands

In a repo without a remote, nothing is ever pushed. Claims work too: `lore task claim` and `lore task next --claim` (with or without `--push`) take the claim on this repository's own `refs/lore/signals` and say `(local: this repo has no remote, so the claim stays in this repository)`, so a coding agent running the usual claim loop works here unchanged. Tasks are still live by default. Live means they go to a hidden list that is not a branch (the hidden ref `refs/lore/live`). Without a remote that list stays on your machine until the tasks land (are written to `main`'s `.lore/data`):

<!-- example: solo#no-remote -->
```console
# alice, in scratch
$ lore init --name=scratch >/dev/null 2>&1 && lore rule add --body 'use pnpm, never npm'
lore: wrote ~/work/scratch/.lore/data/rules/rul_7a67…9504.json
✓ rul_7a67…9504
  scope: [project] severity: must
$ lore task add --title 'write the README'
lore: wrote task_lists/tlt_2ad3…f891 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/scratch/.lore/data/task_lists/tlt_2ad3…f891.json is unchanged)
lore: wrote tasks/tsk_162d…9666 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/scratch/.lore/data/tasks/tsk_162d…9666.json is unchanged)
✓ tsk_162d…9666 — write the README [medium]
  created tasklist tlt_2ad3…f891 "default" for tasks added without --tasklist
lore live: (live, kept here: `lore sync` or your next `git push` sends live writes; `lore config set --key live.autopush --value true` sends each write at once)
$ lore task done --id tsk_162d…9666
lore: wrote tasks/tsk_162d…9666 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/scratch/.lore/data/tasks/tsk_162d…9666.json is unchanged)
✓ tsk_162d…9666 done
  learned something? `lore memory add --body "…"` (or pass --lesson next time)
$ lore land --all --dry-run
would land 2 row(s) to main (_root/):
  tlt_2ad3…f891     land  named by lore land
  tsk_162d…9666     land  named by lore land
$ git status --short
?? .gitattributes
?? .gitignore
?? .lore/
?? AGENTS.md
```
<!-- /example -->

Once the repo has a remote, `lore sync` or your next `git push` pushes the same task to `refs/lore/live` on the remote (lore never pushes by itself). It lands on `main` on the next `lore sync` after it is done. See [Getting started](../getting-started.md#step-4--your-first-live-task).

Do you want tasks to travel with your branch like every other row? Then turn live off for tasks:

```yaml
# ~/.lore/config.yaml
live:
  defaults: {tasks: false}
```

<!-- example: solo#tasks-with-the-code -->
```console
# alice, in scratch
$ lore task add --title 'tidy the scripts folder'
lore: wrote ~/work/scratch/.lore/data/tasks/tsk_54fe…28f2.json
✓ tsk_54fe…28f2 — tidy the scripts folder [medium]
  on tasklist tlt_2ad3…f891 "default" (the default; --tasklist picks another)
$ git status --short
?? .gitattributes
?? .gitignore
?? .lore/
?? AGENTS.md
```
<!-- /example -->

The task is now a file in `.lore/data` on your branch ("not committed — commit them with your change"). That is exactly how lore worked before.

## What happened

```text
 default (tasks live)                       live.defaults.tasks: false
 task add  ──▶ refs/lore/live             task add  ──▶ .lore/data/tasks/… on your branch
 task done ──▶ lands on main              git commit / merge ──▶ main
   (a shared remote: through branch lore/land for a pull request)
 (no remote: stays local until one exists)
```

## Pitfalls

- With no remote, live rows say `(live, local: no remote)` and stay on this machine. `lore land --all --dry-run` shows what would land once there is a remote `main` to land on.
- Rules, decisions and memories were never live by default. They still travel with your branch unless you pass `--live`.
- `lore whoami` shows `org none` and `config … does not exist (no orgs configured)`. That is the expected state, not an error.

## Related

- [Personal notes](personal-notes.md).
- [Small team in one repo](small-team.md): when a second person joins.
- [Getting started](../getting-started.md).
