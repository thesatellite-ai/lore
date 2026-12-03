# See every task, from any folder

**In short:** `lore task list --everywhere` lists the tasks of every store this machine knows, your personal store and the stores of every org you work in, as one list, from any folder: the home folder, a code repo of one org, a store clone. Each line says where its task lives. `lore inbox --everywhere` and `lore search --everywhere` do the same for your inbox and for search.

## What it is and when you want it

You work for two orgs, acme and widgets, and keep your own notes in a personal store. Without `--everywhere` you read each place on its own: `lore task list --setup acme-admin`, `lore task list --setup widgets-admin` and `lore task list --store me`, three commands, and in a folder no setup covers a plain `lore task list --mine` is refused with `E_NOT_A_STORE`. With `--everywhere` one command answers, and it answers the same in every folder.

## Before you start

- Every place it reads must already be set up on this machine: a personal store (`lore store init --name me`) and one setup per org (`lore setup`). `lore setup list` shows them.
- A code repo's own tasks (the ones in its `.lore/` folder) are not part of it: they belong to that repo, and `lore task list` inside the repo shows them. The view is the same from every folder.

## Step 1 — List every task

Run `lore task list --everywhere`. lore reads your personal store and, for each org, the stores of the first enabled setup of that org (in setup name order; a second setup of the same org would read the same stores), the way `lore task list --store me` and `lore task list --setup <setup>` read them from the home folder. Read access and audiences are the ones each of those reads has: you see what you would see reading that place by itself, and the stores are fetched only as such a read would fetch them. The list comes place by place, your personal store first, each place in its usual order, and every line ends with its place in brackets, such as `[acme/org]`, `[widgets/org]` or `[me]`. A task two places show is listed once.

`--json` gives the same rows, each with a `place` field (`acme/org`, `me/notes`).

## Step 2 — Keep only yours

Every filter of `lore task list` works with `--everywhere`: `--status`, `--where`, `--mine`, `--assignee`, `--claimed-by`, `--lead` and the rest. `--assignee`, `--claimed-by` and `--lead` take a person three ways: their `@handle`, their email or their actor id (`act_…`); `--assignee` and `--lead` also take `@me`, a stable key or a display name. A team's `@handle` given to `--assignee` (`--assignee @frontend`) lists the tasks assigned to that team. Each place resolves the name on its own org's roster, so `--assignee @alice` finds Alice in every org that has a member with that handle.

## Step 3 — When a store cannot be read

A place whose store cannot be read (its clone is gone and its remote cannot be reached, access was refused) does not fail the command: the tasks of every other place are listed, and one line at the end names the place it skipped and why, such as `skipped widgets (setup widgets-admin): attach: store widgets/org could not be opened: …`. `--json` lists the same places in a top-level `skipped` field, each with its `place`, `setup`, error `code` and `why`. Only when no place at all can be read does the command fail, naming every place.

## Step 4 — Your inbox and search, everywhere

`lore inbox --everywhere` shows what needs you in every org you work in (tasks assigned to you or your team, handoffs, gates, expired claims), from any folder, each line ending with its org in brackets. It reads the org setups' stores; your personal store holds nothing others need from you, so it is not read. `lore search --everywhere --query "<words>"` searches your personal store and every org's stores at once and ranks the hits together, best first, each naming its place.

## Pitfalls

- **`--everywhere` reads every place, so it takes no place.** `--store` or `--setup` beside it is refused (`E_INVALID_INPUT`), naming both ways: drop the flag to read every place, or drop `--everywhere` to read that one place.
- **Paging and sorting are per place.** `--limit` and `--sort` apply inside each place; the places then follow one another. Search is the exception: its hits are ranked together and cut to `--limit`.
- **Speed.** Over three places of 3000 tasks each, `lore task list --everywhere` answers in under a second once the caches are warm, about the time of one of the three reads it replaces.

## Related

- [Tasks](tasks.md): the list, its filters and `--store`.
- [Missions and plans](missions-and-plans.md): handoffs and the inbox.
- [Search](../knowledge/search.md): how search ranks hits.
