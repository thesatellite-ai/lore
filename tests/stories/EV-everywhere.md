# EV — every task, from any folder

**Who.** Ada (made-up names) runs two orgs on one laptop, `acme` (code under `~/code/`) and `widgets` (code under `~/widgets/`), each with its own admin setup and code repo clone, and keeps her own notes in a personal store.

**Why.** A person who wanted every task on their plate read each place on its own: `lore task list --setup acme-admin`, again `--setup widgets-admin`, again `--store me`; from a folder no setup covers `lore task list --mine` was refused, `--assignee @frontend` was refused as no actor, and the inbox ran only inside a code repo (bug hunt H-333, devco:D-1070, owner accepted).

**Steps.**

1. Day 1: both orgs are started (`journeys.StartTeam`), the personal store is made, a team `@frontend` is added in acme, and one task is added in each place: one assigned to `@ada` and one to `@frontend` in `acme/org`, one in `widgets/org`, one in `me`.
2. `lore task list --everywhere` from the home folder, the acme code repo and the widgets code repo lists all four tasks with no skipped line, each line ending with its place (`[acme/org]`, `[widgets/org]`, `[me]`); `--json` gives each row its `place`.
3. `--assignee` by `@ada`, by her email and by her `act_` id lists only her acme task; `--assignee @frontend` only the team's task; `--mine` both acme tasks, from the home folder.
4. `--everywhere --store me` is refused (exit 20) naming both ways out.
5. `lore search --everywhere` from a code repo finds a row of every place.
6. `lore inbox --everywhere` from the home folder and the widgets repo lists both acme assignments, each naming `[acme]`.
7. Ada adds an admins-only second store to acme (`org store add --audience admins`) with a task in its folder `vault`: her `--everywhere` lists it; Mo, who joins acme as a member, lists the acme tasks with `--everywhere` (from his home folder and his code repo) and never the admins-only task, in task list and in search.
8. The widgets clone is moved away and its remote removed: `task list --everywhere` still lists the acme and personal tasks and says `skipped widgets (setup widgets-admin): …`; `--json` names it in `skipped` with code `E_STORE_UNREACHABLE`.

**Speed.** `TestStoryEVEverywhereSpeed` (only with `LORE_EV_BENCH=1`) imports 3000 tasks into each place and times the warm reads: the three per-place reads and `--everywhere` (text and `--json`).

**Guards.** devco:D-1070 in `REGRESSIONS.md`.
