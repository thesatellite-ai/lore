# Check lore's health with `lore doctor`

**In short:** `lore doctor` is a quick check-up for lore in one repo, like the warning lights on a car dashboard. It tells you if the local cache is fine, if your notes are in step with git, and who lore thinks you are. It ends with an exit code (0, 1 or 2) so a script can act on it.

## What it is and when you want it

lore keeps your shared notes as plain files under `.lore/data`, so they travel with your git commits, and builds a local cache from them, `~/.lore/cache/repo/<repo folder>-<hash>.db` in lore's home (a database here is just one file that makes reads and search fast). What lore keeps for your machine only (the audit log, sessions) is in `~/.lore/state/machine.db`.

`lore doctor` looks at all of that and gives one answer: **HEALTHY**, **DEGRADED** (it works, but something needs your attention) or **BROKEN** (lore cannot read its notes or stores). Run it:

- when a lore command prints an error you do not understand,
- after you upgrade lore or rebuild the cache,
- in a script or CI job that should stop when lore is not healthy (see [Use lore in CI](ci.md)).

It only reads. It never changes your notes.

## Before you start

- lore is installed and set up in the repo (`lore init`, see [Your first project](../knowledge/first-project.md)).
- Run the commands from inside the repo.

## Step 1 — Run the check

Run `lore doctor` in the repo. It prints one block per area it checked:

<!-- example: ops#doctor only=1 -->
```console
# alice, in website
$ lore doctor
Status: HEALTHY
Binary: dev
[db]
  ok:       true
  wal_size: 0 bytes
[sync]
  in git repo:      true
  tracked files:    7
  open conflicts:   0
  file errors:      0
  merge driver:     true
  data gitignored:  false
  uncommitted:      0
  format:           the lore 0.1.18 format (format 2)
[identity]
  resolved: human:alice@agency.example
  source:   git config user.email
  stable:   yes
Notes:
  - live: tracking refspec installed, not forced into refs/lore/*
  - live: last fetch 5s ago
  - live: post-commit and pre-push hook blocks installed
  - Team versions (newest save per writer and machine):
  -   alice on devbox: lore dev (last save 2026-11-02)
  - org_source: if this repo is your org's, join the org on this machine: lore setup join --invite <your org's store url> (the line your admin's `lore member add` printed; on a machine that already joined, `lore setup list` shows the store)
Context (information, nothing to fix):
  - context: .lore/LORE.md not rendered yet (lore render)
```
<!-- /example -->

What each block means:

| Block | What it checks | What "good" looks like |
|---|---|---|
| `Lore home:` | Shown under `Binary:` (and at the top of `lore doctor --all`) only when `LORE_HOME` moved lore's home: the folder this build checked, so two builds on one machine are never confused. JSON: `lore_home`. | The folder you meant. |
| `[db]` | The database file opens and passes SQLite's own quick check. `wal_size` is the size of the database's side journal (a scratch file SQLite writes before it folds changes into the main file). | `ok: true`. A journal over 100 MB is a warning. |
| `[sync]` | Read from the plain files in `.lore/data` and from git only, never from a database: whether this is a git repo, how many files git tracks under `.lore/data` (`tracked files`), files with conflict markers, plus each rendered file (`.lore/LORE.md`, `.lore/LORE.full.md`, the path rule files) git left unmerged, named in a warning with `lore render && git add <file>`, plus each row of an attached store both this machine and the store's remote changed (a refused store sync, one warning per store naming `lore sync conflicts` and `lore sync resolve`) (`open conflicts`), files lore cannot read (`file errors`, also reported as doctor errors), whether `.lore/data` is gitignored (checked only where `.lore/data` exists: a repo with no lore project of its own gets no warning about lore files it does not have), and whether the git merge helper is installed. | All counts 0, `merge driver: true`, `data gitignored: false`. A missing merge driver is only a note (every lore command installs it; it is off only with `LORE_SYNC_GIT=0`). A `merge.lore.driver` that does not run `lore merge-driver` is also a note, with `merge driver: false`: `lore doctor --fix` installs lore's driver in its place. `uncommitted` is only information: it counts files you have not committed yet. |
| `[identity]` | Who lore thinks you are, and where that came from (here: your git email). | `stable: yes`. A made-up, one-time identity is a warning, because your later sessions would not be linked to this one. |
| `Notes` | Facts that are fine, for example that lore's git hooks are installed. `Team versions` names each writer by handle (else name); a coding agent of a person on the roster shows as `<person> via <tool>` for every tool lore detects, also when its own actor row has not reached this machine; the identity this machine writes as outside every setup's folders (a `lore setup apply` step run in your home folder before the folders step) shows as `<name> (<where lore found it>, outside any setup)`, since no store holds an actor row for it; when lore found it only from the machine (the OS user, a machine id) it shows as `you on this machine, before the identity step`, never as the OS login. A personal store that is a folder has no push mode and gets no `store me:` line. A row written before audit fields that names no writer shows `by unknown`. A save in a code repo carries no machine id; it shows as `<name> on (code repo, no machine id)` only when no machine line of that writer has the same lore version. | Nothing to do. |
| `Warnings` / `Errors` | What makes the status DEGRADED or BROKEN, each with the command that fixes it. | Absent. |

## Step 2 — Read the exit code

The exit code is the number a command hands back to the shell when it ends. `lore doctor` uses three, and they stay the same between versions so monitoring scripts can rely on them:

<!-- ds:block id=doctor-statuses-y89guvyz -->
| Exit code | Status | Meaning |
|---|---|---|
| 0 | HEALTHY | Everything checked is fine. |
| 1 | DEGRADED | lore works, but a warning needs your attention (for example a sync conflict kept aside). |
| 2 | BROKEN | lore cannot use the database (for example the file is damaged). |

In a shell, `echo $?` right after the command prints it.

To check every setup on this machine at once, run `lore doctor --all` ([Checking every setup](doctor-all.md)).

## Step 3 — Get the same answer as JSON

`--json` prints the report in a fixed, machine-readable shape. Scripts should read `status` (`healthy`, `degraded` or `broken`) instead of parsing the text. When a [setup](doctor-all.md) is active, the report also carries `setups` (that setup's block, with its `checks`) and `counts` (its results by status); `status`, `ok` and `counts` include those setup checks, so the report never reads healthy while a setup check warns:

<!-- example: ops#doctor only=2 -->
```console
# alice, in website
$ lore doctor --json | head -8
{
  "schema_version": 1,
  "ok": true,
  "status": "healthy",
  "db_ok": true,
  "wal_size_bytes": 0,
  "identity": {
    "resolved": "human:alice@agency.example",
```
<!-- /example -->

## Step 4 — Repair what doctor can fix

`--fix` — repair what doctor can fix safely: reversed `--supersedes` links written by older versions, a task lead missing from the task's assignees, a `~/.lore/config.yaml` with a list on one line (the `config_style` warning: the same rewrite as `lore config fmt`, block style with comments and key order kept), and your own actor row missing from a store that holds rows you saved (the `actor_roster` warning: doctor names every writer a store's roster lacks, where a row held by another folder of the same store, such as the org folder, counts; your row is written back, and in a repo linked to a store folder (`lore org link`) it goes to that folder's roster, never into the repo's `.lore/data` (a file only your machine would add), and when that folder is not open on this machine it is a note and nothing is written; anyone else's (a teammate's agent session, say) is a note that leaves the status alone, added by their next write to that store; an agent session's roster writes, such as `lore agent start`, add its own row first; `--fix` says fixed only when the check then passes, and a row saved under an earlier identity of yours, which it cannot add, is named as such). It also puts back the actor row of a writer whose rows a store holds without it (the `author_actor` warning: per store and actor, how many rows name a writer the store has no actor row for; `--fix` commits the row again when this machine's copy of the store still has it in its history, and the next `lore sync` sends it; otherwise the warning names how its person registers it again). Safe to re-run.

Doctor lists those links in its report, then `lore doctor --fix` turns each one around so the old row records the row that replaced it. A second `--fix` finds nothing left to change.

## Try it: a damaged cache does not make lore BROKEN

The cache is rebuilt from `.lore/data` whenever it is damaged or missing, so a damaged cache never leaves lore BROKEN: the next command moves it aside and rebuilds it (doctor leaves the rebuild to the next command that reads the cache), and doctor reports HEALTHY:

<!-- example: ops#damaged-database only=2 -->
```console
# alice, in website
$ lore doctor | grep '^Status'
Status: HEALTHY
```
<!-- /example -->

In a repo still on the lore 0.1.17 format (`format: the lore 0.1.17 format (format 1)` in `[sync]`) doctor names one next step, `lore migrate run` (the `row_format` note says `fix: lore migrate run`), and leaves out what only that migration lets lore do: the merge driver, hook blocks and `.gitignore` notes, the rendered-copy warnings (`LORE.md` there is lore 0.1.17's own) and the `--supersedes` repair, which becomes a note naming `lore migrate run`. The format alone is not a warning, so a 0.1.17-format repo with nothing else wrong reads HEALTHY (exit 0), also in CI; `lore doctor --fix` there edits no tracked file. See [Upgrading](upgrade.md) for when to run the migration.

In a migrated repo, `row_format` also counts `_v: 1` rows outside the repo's own files: in a folder of an attached store that the repo does not attach (`row files at _v: 1 in store folders this repo does not attach, …`), and in attached stores when the repo's own files hold none (`… in attached stores (<store> N rows), none in this repo's own files: a migration has not converted them yet`). Both are warnings with `fix: lore migrate run`, so doctor is never HEALTHY while such a row is left. See [Upgrading](upgrade.md).

When a sync conflict is kept aside doctor says DEGRADED (exit 1) and names `lore sync conflicts`; BROKEN (exit 2) means lore cannot read its notes at all, for example a row file under `.lore/data` that is not valid JSON. The full story of a cache rebuild is in [A damaged cache](backup-restore-repair.md).

## Look up an error code

Every lore error starts with a code such as `E_NOT_FOUND`. [Error codes](../reference/errors.md) explains each one and what to do; the generated [command and error reference](../reference/cli-commands.md#errors) lists every code with its exit status. Add `--json` to a failing command to get the code, exit status and hint as fields.

The [error reference](../reference/errors.md) explains each code and its fix.

## Send a support bundle with a bug report

When you report a problem, attach a support bundle: one JSON file with the doctor report, lore's version, your system type and how many rows of each kind you have. By default it holds **no note text** at all, so it is safe to share:

<!-- example: ops#support-bundle -->
```console
# alice, in website
$ lore support-bundle --out bundle.json
✓ wrote support bundle to bundle.json (1930 bytes)
$ grep -E '"(binary_version|status|rules|memories|sanitized)"' bundle.json
  "binary_version": "dev",
    "binary_version": "dev",
    "status": "healthy",
    "memories": 1,
    "rules": 2,
  "sanitized": true,
```
<!-- /example -->

Without `--out` the bundle is printed to the screen. Read it before you send it; it does contain your identity (your email) and the doctor notes.

## Pitfalls

- **DEGRADED is not an error message.** Many things only degrade the status: a sync conflict kept aside, an uncommitted secret warning, a large journal. Read the `Warnings` block; each line names the command that clears it.
- **`uncommitted` does not count against you.** Files in `.lore/data` that you have not committed yet are listed, not counted as a problem. Commit them with your change.
- **A damaged cache is not reported, it is fixed.** Any lore command that finds the repo cache damaged moves it aside (`<file>.corrupt-<time>`, beside it under `~/.lore/cache/repo/`) and rebuilds it, printing one line that says so (doctor leaves the rebuild to the next command that reads the cache and notes it); doctor then reports HEALTHY. A damaged row file under `.lore/data` is different: that is your notes, so doctor reports it and nothing is rebuilt over it.
- **Doctor's cost follows what changed, not the store's size.** What doctor reads of a store it keeps in `~/.lore/cache/` with what it was read from, and the next run reads only what changed since: each store clone's writer fields (`writerscan/`), its list of files (`storescan/`), the old-format rows of the folders this repo does not attach (`oldrows/`), its git status (`authority/`), and each cache file's integrity check (`quickcheck.json`, a cache file is still read in full at least once a week; a cache file this run built from nothing, and that nothing else wrote since, is not read again). A file written in the last two seconds is never trusted. A second doctor on an unchanged store of a million rows reads none of it again. Doctor builds no read cache from nothing: a cache already built is brought up to date with the rows changed since, and one no command has built yet (a new machine, emptied caches, a cache an upgrade or a repair replaced, or the first command after a `lore sync`, which builds none) is left for the first `lore sql`, `search` or `ask`, which builds it (on a terminal it says so while it runs; a store of a million rows takes a minute or two). Doctor then says `search_index: read cache not built yet: <stores>` as a note, which leaves the status alone, and its checks of what a cache holds (the `search_index` and `actor_roster` checks and the writers' lore versions) skip that store until it is built. Its `copied_id` check reads no cache: it names the row files at each store's last commit and reads only the rows two stores both name. When a cache build in the same command has just read those folders, the old-format count takes their rows from that read, not from the files again; a table folder where `git status` shows a change, or that holds a file git does not track, is read from disk.
- **Search and ask follow the row files.** When a row file goes back to an older version (you switch back from a branch where the row was edited, `git checkout` or `git reset` a row file, pull a version written on a machine whose clock was behind, restore a backup), the next command puts that version in the search index, so `lore search`, `lore ask` and `lore show --id` agree. A cache an older lore left holding a newer copy than the file is the `search_index` warning: it names the rows and `lore search rebuild --store <store>`, and `lore doctor --fix` rebuilds that store's index.
- **`--include-content` on the support bundle adds nothing today.** The flag only switches `sanitized` to `false`; no note text is added. Do not rely on it to share note text.
- **The support bundle's `generated_at` is the real time,** even when you run lore with a test clock.
- **Doctor checks one repo.** Run it in each repo you care about. Team checks (stores, live rows) show up in the same report when you use them; see [Troubleshooting for teams](../team/troubleshooting.md).

## Related

- [A damaged cache](backup-restore-repair.md)
- [Use lore in CI](ci.md)
- [The audit log](audit-log.md)
- [Error reference](../reference/errors.md)
- [Troubleshooting for teams](../team/troubleshooting.md)
- [Operations index](README.md)
