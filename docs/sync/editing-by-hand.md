# Editing by hand

**In short:** a store is a plain git clone on your machine (`~/.lore/stores/<owner>/<repo>`), and every row is one JSON file in it. You may open those files with any text editor, change them, add one, delete one, move one to another folder, or use plain `git pull`, `git commit` and `git push` there. The next lore command you run picks your changes up: it checks each file the way it checks its own writes, stamps a valid change with your name and the time, commits it as you and pushes it like any other lore write. A file that is not valid is refused with its line and the reason, and stays out of the store until you fix it.

## Where the files are

Each store folder keeps its rows right under it, one folder per kind of row: `<store>/<folder>/tasks/tsk_….json`, `<store>/<folder>/memories/mem_….json`; the store's own rows (its root folder) sit in `_store/` (`_store/tasks/`, `_store/memories/`, …). [Stores as plain folders](store-clones.md) explains the whole clone. `lore path --id <id>` prints the file of one row, and `lore edit --id <id>` opens a row in your editor as readable Markdown and writes it back for you. A code repo keeps its rows in `.lore/data/` instead.

## What lore does with each change

Run any lore command (a list is enough, for example `lore task list` in a repo linked to the store, or inside the store folder itself). Before it reads anything, lore runs `git status` in the store's clone and takes every changed row file through the same checks a `lore task edit` passes: the fields must be valid for the table, the rows they point at must exist, no secret may be in the text, and the store's policy must allow it. The commit and push hooks' check (`lore check leaks`) does not pick them up: it only reads the stores and leaves your edits to the next other command.

<!-- example: files#edit-a-row-file-by-hand -->
```console
# alice, in .lore/stores/acme/notes
$ sed -i 's/reset every Monday/reset every Sunday night/' _store/memories/mem_54fe…28f2.json && git status --short
 M _store/memories/mem_54fe…28f2.json

# alice, in website
$ lore memory list --store notes
lore: committed locally to store notes; lore sync sends it
lore: picked up 1 row edited by hand in store notes: committed 86dbae4 "hand edit: memories mem_54fe…28f2" in ~/.lore/stores/acme/notes
  edited memories mem_54fe…28f2 (body): ~/.lore/stores/acme/notes/_store/memories/mem_54fe…28f2.json
mem_54fe…28f2 [retrieved] The staging database is reset every Sunday night. [notes]

# alice, in .lore/stores/acme/notes
$ git log -1 --format='%an <%ae>  %s'; git status --short
alice <alice@agency.example>  hand edit: memories mem_54fe…28f2
```
<!-- /example -->

| You did | lore does |
|---|---|
| changed fields in the file of a row you wrote (at most 3 files at a time, edits and deletes counted together) | writes the changed fields as an edit: a new HLC, `updated_by` = you, `updated_at` = now, so your change wins over older changes when teammates sync |
| added a new row file (named after its own id) | creates the row with that id |
| deleted the file of a row you wrote (at most 3 files at a time) | deletes the row the way `lore task delete` (or the row's own delete) does: it goes to the trash, and `lore trash restore --id <id>` brings it back |
| changed or deleted the file of a row someone else wrote, or more than 3 row files at once | changes nothing: lore holds them, lists the files and prints the command that accepts them and the one that drops them ([below](#many-files-at-once-or-someone-elses-row-are-held)) |
| moved a row file to another folder of the store (same id) | moves the row there, as a move with lore would |
| changed nothing but spacing, or only fields lore writes itself (`_hlc`, `updated_at`) | puts the file back as lore wrote it; several such files are one line that counts them and names one as the example, never a line per file |

A `git reset --hard` to the remote followed by a `git cherry-pick` of your own commits leaves nothing changed by hand: the commits are lore's writes replayed, the clone is clean, and the next `lore sync` pushes them without a word about hand edits. Row files changed in a folder of the store that the running command did not open wait for a command run inside that folder: one line says how many wait, in which folders, with one file as the example, and `lore doctor` (check `store_files`) lists every file.

All valid changes of one folder become one commit authored by you: your git identity for that clone, or, in a store whose commits your org's identity signs, your lore identity (`lore whoami`) as author with the org identity as committer, so no personal git e-mail lands in an org store. The subject is `hand edit: tasks tsk_…` for one row, `hand edit: 3 rows` with each row listed in the body for several. A move is a commit of its own, `hand move: tasks tsk_… from <folder> to <folder>`. lore prints what it committed, the file and the commit, and the store's push mode decides when it is pushed, as for every lore write; when the command that picked it up only reads, the commit waits for the next write or `lore sync` (a read never pushes). When a push squashes the waiting commits (every push mode, store setting `squash: on`, the default) a hand edit stays a commit of its own (marked `Lore-Hand-Edit: true`): lore squashes only its own commits around it, so the pushed history keeps you as the author.

Several lore commands writing into one store clone at once (parallel `add --to <store>/<folder>` from a script or several agents) each commit their own rows: a command looks for hand edits only while it holds the clone's store lock, so another command's row that is written but not committed yet is never taken for a hand edit. `lore doctor` names a store lock held by another lore command, never one it holds itself.

The author of a hand-edit commit is always a person, never an agent: when an agent ran the command that picked the edit up, the commit still names only you (author, committer and message).

lore never changes the envelope fields from your file (`_hlc`, `created_by`, `updated_by`, `updated_at`, `_o`): the write stamps them anew. A row file that arrives with a secret in it (a teammate's commit made with the hooks off) is never printed or rendered with the secret: every read shows the match as `[redacted <rule>]`, render leaves the row out and names it, and `lore check leaks --rows` gives the allow line. Metadata (`meta`) changed by hand is refused; change it with lore's metadata commands.

A row file deleted by hand goes to the trash:

<!-- example: files#delete-a-row-file-by-hand -->
```console
# alice, in .lore/stores/acme/notes
$ git rm -q _store/memories/mem_54fe…28f2.json && git status --short
D  _store/memories/mem_54fe…28f2.json

# alice, in website
$ lore memory list --store notes
lore: committed locally to store notes; lore sync sends it
lore: picked up 1 row edited by hand in store notes: committed 9b40ce7 "hand edit: memories mem_54fe…28f2" in ~/.lore/stores/acme/notes
  deleted memories mem_54fe…28f2 (moved to the trash; lore trash restore --id mem_54fe…28f2 brings it back): ~/.lore/stores/acme/notes/_store/memories/mem_54fe…28f2.json
(no memories)
$ lore trash list
mem_54fe…28f2  memories  "The staging database is reset every Sund…"  2026-11-02 10:02  by alice  bat_b4f4…a5b0
1 row in the trash
```
<!-- /example -->

## Many files at once, or someone else's row, are held

A row file changed or missing in the clone's working tree changes its row only when the evidence says you meant it: the row is one you wrote (you, or an agent you run, is its `created_by`), and at most 3 row files are edited or deleted by hand at once (edits and deletes are counted together, per store clone). Anything else is more likely an accident with git than a decision: `git checkout <an older commit> -- .` writes old texts over every row file your teammates have changed since, and `rm -r` or a reset removes files nobody meant to delete. So lore holds them: no row is edited, deleted, moved to the trash or pushed, nothing else changed by hand in that clone is taken in that run either, the files stay as you left them, and every command says so until you settle it:

```text
lore: hand changes held: 5 row files were changed by hand in store clone ~/.lore/stores/acme/notes (5 edited, 0 deleted; more than 3 at once, 5 of them written by someone else); no row was edited, deleted, moved to the trash or pushed, and the files are as you left them. A change made by hand is taken on its own only for rows you wrote yourself, at most 3 at a time
  edited memories mem_54fe…28f2 (body): ~/.lore/stores/acme/notes/_store/memories/mem_54fe…28f2.json
  …
  next: accept them, each through lore's own edit and delete rules for that row: lore sync --accept-hand
  or drop them, each row file put back as the last commit holds it: lore sync --drop-hand
```

The line lists the first 5 files; `git -C <clone> status --short` shows all of them. A `lore sync` that holds hand changes is not a clean sync, so after the held line it exits `E_REFUSED` (exit 23), like a held push; with `--json` the error carries every held file in `details.hand_held` (the clone, the file, the row's table and id, `edited` or `deleted`, the changed fields, and whether the row is your own), and its `next.add_args_one_of` holds `--accept-hand` and `--drop-hand`. Other commands say the held line and carry on.

- `lore sync --accept-hand` adopts them: every edit and delete goes through the same checks as the lore command for that row (the schema, the secret scan, the store's rules on who may edit or delete what), is committed as you and synced. A change the rules refuse is named with its file and stays as you left it.
- `lore sync --drop-hand` puts every row file edited or deleted by hand in the store clones back as the last commit holds it. No row changes. Files you added by hand stay and are picked up as new rows.

Giving both flags is refused. To change a teammate's row, or many rows, without the hold, use the row's own commands (`lore memory edit --id <id>`, `lore memory delete --id <id>`, `lore batch apply`): they ask the store's rules, which a changed file cannot.

**After a `git reset` by hand.** A plain `git reset <commit>` (mixed or `--soft`) moves the clone to another commit and leaves every file as it was. If that commit is the remote's (`git fetch` then `git reset origin/main`, where `git pull` was meant), every row your teammates added since is missing from your working tree, every row they edited holds its old text, and every row they deleted is still a file. None of that is your edit. The next lore command reads the reset in git's own record of the clone (`git reflog`), compares each such file with the commit you were on and the commit you moved to, and puts the files as the new commit holds them:

```text
lore: store clone ~/.lore/stores/acme/notes: HEAD was moved by hand (git reset from 86dbae4 to 9b40ce7) and 4 files still held the old commit's state; put back as commit 9b40ce7 holds them (4 restored, 0 removed), no row deleted or edited from them
  restored _store/memories/mem_54fe…28f2.json
```

A file you really changed, added or deleted by hand before or after the reset differs from the old commit too, so it is still picked up as your edit (under the rule above), and rows of your own commits that the reset left without a commit are picked up as new rows. A `git reset --hard` or a `git checkout` of another commit changes the files with the commit, so there is nothing to put back. A `git checkout <commit> -- <files>` is different: it moves no commit and writes that commit's contents over the files, which reads as hand edits of those rows and is held under the rule above when it touches more than 3 rows or a row someone else wrote. lore marks the reset as handled in the reflog (`lore: hand reset settled`), so a file you delete later is judged as a hand delete.

Rows that an older lore moved to the trash this way are still there: `lore trash list` shows them and `lore trash restore --id <id>` brings each back (`lore sync` then sends the restore to everyone).

## When a file is refused

A file that is not a valid row is named with its line and the exact reason, followed by the next step:

<!-- example: files#a-refused-hand-edit -->
```console
# alice, in .lore/stores/acme/notes
$ sed -i 's/"status": "todo"/"status": "finished"/' _store/tasks/tsk_2ad3…f891.json

# alice, in website
$ lore task list --store notes
lore: hand edit refused: ~/.lore/stores/acme/notes/_store/tasks/tsk_2ad3…f891.json:28: tasks: field status: want one of todo, in_progress, done, cancelled, blocked
  it is not committed or pushed until the file is fixed (or put back: git -C ~/.lore/stores/acme/notes checkout -- _store/tasks/tsk_2ad3…f891.json); the other edits went ahead
○ tsk_2ad3…f891 Renew the TLS certificate [high]  [notes]

# alice, in .lore/stores/acme/notes
$ git checkout -- _store/tasks/tsk_2ad3…f891.json && git status --short
```
<!-- /example -->

The file stays exactly as you left it. Your other valid edits are committed and pushed in the same command. While the refused file waits, a sync sets it aside for its merge and puts it back afterwards, so a teammate's change never overwrites it and it never stops the sync. `lore doctor` lists every row file still changed by hand and not committed. Fix the file and run any lore command again.

## Plain git in the store

lore sets up each store clone so plain git behaves:

| Where | Entry | Why |
|---|---|---|
| `.git/config` | `merge.lore.name`, `merge.lore.driver = lore merge-driver %O %A %B %P` | a row both sides changed merges field by field, as `lore sync` merges it |
| `.git/info/attributes` | `*.json merge=lore` | row files use that driver (never git's line merge, which can break a JSON row) |
| `.git/hooks/pre-commit` | a block between `# >>> lore store check` and `# <<< lore store check` | before your commit, lore checks every staged row file (valid JSON, a row of the table and id its path names, valid fields) and scans the staged files for secrets; a problem refuses the commit with the file and line |
| `.git/config` | `core.hooksPath = <clone>/.git/hooks`, only when your global or system git config sets `core.hooksPath` | a global hooks folder would make git skip the clone's own hook |
| `.git/config` | `user.name`, `user.email`: your identity for this store (your name and email in the store's org, `orgs.<org>.identity`; for a store of no org, the identity set in lore's config, `lore identity set --identity <email>`; never the git email of the repo lore runs in, and none when no identity is set) | your own `git commit` in the clone carries the identity lore signs that store's commits with, not your global git identity |

lore writes `user.name` and `user.email` when it clones the store, when it opens a clone that has no `user.email` of its own, or when it commits org settings there (`lore org store add`, `lore org link`, `lore org config set`: the clone of a store an org lists gets your identity in that org), and prints one line naming the clone, the name and email and why. It remembers the email it wrote in `.git/lore/identity` and keeps only that value current (say your email in the org changes), and it replaces an address made up from your user and host name (`alice@laptop.local`, what git guesses or an older lore wrote); an email you set yourself in the clone is never changed. `lore identity set` writes the new identity into every store clone on the machine at once, and `lore fix` does the same for a clone no command has opened since (its `store clone identities` step). Your global git config is never touched. `lore doctor` warns (`store_identity`) about a clone whose `git config user.email` is not your identity for that store (in an org store, `user.name` too: lore signs there with your org identity's name and email) and prints the exact `git -C <clone> config user.email … && git -C <clone> config user.name …` line; `lore doctor --fix` writes both. `lore where` lists both entries for each clone.

The block's first line finds the lore home from where the clone sits (`LORE_HOME="$(cd ../../.. && pwd -P)"; export LORE_HOME` for `<home>/stores/<owner>/<repo>`), so your plain `git commit` in a clone is checked by the lore home that owns it, even from a shell that does not set `LORE_HOME`, and a lore home you copied or moved (a preview home made from a copy of `~/.lore`) checks against itself, never the home it came from; a clone of your own outside the home (`lore store use`) gets the `LORE_HOME` lore ran with. The block runs the lore build that wrote it (or the wrapper `LORE_HOOK_BIN` names) only while that file is there, then the first `lore` on PATH, and so does the merge driver: removing a preview build never breaks a hand commit. A clone gets the block when lore makes it, not at its first write. A clone whose block an older lore wrote is rewritten by the next lore command that writes to it, or by `lore doctor --fix`.

Lines of your own in `.git/hooks/pre-commit` are kept around lore's block. lore's own commits in the clone never run that hook and never use the driver (it validated them before writing, and it merges rows itself during `lore sync`).

So in the store clone:

- `git pull` merges teammates' changes with lore's driver;
- `git commit` runs lore's check: a broken row or a secret is refused before it is committed;
- `git push` sends your commits; the next lore command reads them like any other.

In the store clone, `git commit` of a row with a secret in it is refused before anything is committed:

<!-- example: files#plain-git-in-the-store -->
```console
# alice, in .lore/stores/acme/notes
$ git config --get merge.lore.driver; cat .git/info/attributes; git config user.email
lore merge-driver %O %A %B %P
*.json merge=lore
alice@agency.example
$ sed -i 's/Renew the TLS certificate/Renew the TLS certificate (key AKIA''IOSFODNN7EXAMPLE)/' _store/tasks/tsk_2ad3…f891.json && git add _store/tasks/tsk_2ad3…f891.json && git commit -qm 'note the key'
ERROR: [E_LEAK_BLOCKED] blocked, this commit carries a secret:
  _store/tasks/tsk_2ad3…f891.json:30 (field title) secret: rule aws_access_key match sha256:1a5d44a2dca1
      not a secret? lore secrets allow --row-id tsk_2ad3…f891 --field title --rule aws_access_key --match-hash sha256:1a5d44a2dca1 --reason "<why>"
  hint: store the value in your vault and reference it (${secret:…}, or a placeholder such as ${DB_PASSWORD}); if a finding is not a secret, run the `not a secret?` line printed under it with your reason (a .gitleaksignore <path>:<rule>:<line> entry works too) (a store has no .lore/data: lore writes and commits the entry itself, as <folder>/secret_allows/<id>.json), then commit again (no --no-verify needed)
(exit 1)
$ git reset -q -- _store/tasks/tsk_2ad3…f891.json && git checkout -- _store/tasks/tsk_2ad3…f891.json && git status --short
```
<!-- /example -->

While a `git pull` (merge), rebase, cherry-pick, revert or bisect of yours is unfinished in a store clone, lore leaves that clone alone: it never aborts or resets it, a read does not pick up hand edits there and says so in one line, a row file the merge left unmerged (conflict markers inside its values) is read as your last commit has it and is not reported as a broken file, and a write or `lore sync` that would touch the clone is refused with `store clone <path> is in the middle of a git merge` and the commands that end it (`git add` the files and `git commit`, or `git merge --abort`). Finish it, then run the lore command again.

## Who may change a row

Every teammate's lore replays the history of each store clone it reads and checks each commit against the roster as the accepted commits left it, so the rules do not depend on the writer's own lore ([Who may change the roster](../team/members.md) covers roster changes and people who left):

- the writer a row states (`updated_by`, and `created_by` when the commit added the file) should be the commit's author, or an agent that author runs (an agent the author adds in that same commit, with the author as its owner, counts: a member's first write through a coding agent registers the agent and writes the row in one commit). The author is every roster row the commit's email names (a person known under two rows, one of them through an identity contact of that email, is one person), and an agent counts as theirs when its owner is one of those rows, or, for an older agent row that names no owner, when its detected-agent key `agent:auto/<tool>/<hex>` starts the id of exactly one roster actor and that actor is the author's: only a writer belonging to a different person is a mismatch; a row that carries the stamp (`_hlc`) of a version its stated writer committed before keeps that writer when its content is that version's content, so settling a conflict with `lore sync resolve`, a partial push or reverting a change works as before; the author is matched to the roster by the email of the commit (a contact of the actor, or the person's identity email). When the stated writer is someone else, a roster, membership or project row (who is on the team, their roles and stints, who is on a project) is held back, and so is any row whose commit author is not on the roster; any other row (a memory, rule, decision, task, comment…) committed by a member is read with the commit's author named as its writer: `lore show`, `--origin`, lists and the rendered agent files credit the person who committed it, never the name the file states, so a teammate's plain-git hand edit of a team note keeps working;
- who is on a project (`project_members`) is changed only by an admin or a lead of that project, whoever's row it is, and a team (`teams`: a new team, a rename, its members, a removal) only by an admin, a lead's change included, as `lore team` refuses it on their machine; a newcomer taking up exactly what their pending invite names (their own membership with the invite's roles, joining an invited team) passes;
- a row file removed by hand is checked like an edit of that row: a removal by someone who is not on the roster (of a row a person on the roster wrote), by a contractor outside their projects' folders, or by a person who left is held back and the row is still read; removing the file of a row that is already deleted is not;
- a contractor's commit may touch only their own roster rows and the folders of their projects; a store with no org folder (a client store) is checked against the roster of the org's store, as this machine last synced it, whichever command opens it: each commit there is checked with the role its author had when it was made (an employee's commits stay read after they become a contractor, and a contractor's keep their verdict after they become an employee or their stint ends), and it counts as made at the latest of its author date, its committer date, the dates of the commits it is built on and the stamps of its rows, against the commits of the org's store that changed the person's role or ended their stint;
- in the store that holds the org folder, the role rule `lore` itself enforces applies to plain-git commits too: a commit whose author is not an admin (or not on the roster) may not change a policy, and may change, lower, remove or add a must rule or a critical/high hotfix (or raise a row to it) only in the folder of a team the author is on at that commit (`web/` for a member of `@web`; never the org folder or the store root): a member who left the team before the commit, or joined it after, is held back. The author is judged, not the writer the row states, so a `created_by` naming an admin never makes a hand-made must rule company-wide; a version an admin committed before (same stamp and content) and a rewrite that leaves the content as it was pass;
- a merge commit is checked for the rows whose merged version neither side had; lore's own field merge keeps a side's stamp, so it passes.

A change that fails is held back: lists, search and the rendered agent files read the row as its last accepted version (or leave it out when there is none), and `lore sync` and `lore doctor` name it as `held back in <store>: <table> <id> (commit <sha> by <author>): <reason>`. `lore doctor` names it in any folder: in the home folder and in a code repo with no lore project, where the project's store checks are skipped, it reads every store of your setups cloned on this machine (it never clones one). A command given the id of a held row that has no accepted version (`lore memory show --id <id>`, an edit, a comment on it) answers `E_NOT_FOUND` with that same line and the `git -C <store clone> show <sha>` that shows the commit, filled in with the clone's folder, instead of a hint about a branch. A held removal (the row's file was deleted, or moved to another folder, by someone who may not) leaves the row readable: a command given its id finds it from any folder, as the lists show it, and says on stderr that the removal is held back, by whom, and the commands that put the file back; an edit or a delete of it is refused with `E_POLICY_DENIED` and the same commands until then. The other rows are read as always, and a row a reader had already taken before this check is put back on its next read. An admin's commit (a `git revert` that restores rows other people wrote) passes. To end a hold an admin makes the change with lore or runs `git revert <commit>` in the store clone; the real writer can also save the row again with lore. Your own `lore sync` (and `lore store push`, a live push, a branch landing) never sends a commit of yours that every reader would hold back: it keeps it on this machine and says `<table> <id> (commit <sha> by <author>): <reason>; N local commit(s) kept on this machine, not pushed`, with the `git -C <store clone> revert --no-edit <sha>` that drops it; after that revert the next `lore sync` sends again. It also keeps back a commit of notes a person or an agent wrote whose writer has no actor row in the store and none in the clone's history, naming the actor and how to register it again (see docs/team/troubleshooting.md, "Notes show an `act_…` id"). One case gets no revert line: a commit of yours that also holds rows which came from the store's remote (lore 0.1.80 and earlier could fold a merge into your commit when your clone was behind). Your own rows in it are fine, so the line names `lore sync --repair` instead: it makes your local commits again with only your own rows, keeps the old history in the backup ref `refs/lore/backup/repair-<commit>`, then merges and pushes as usual.

Each command carries the replay it kept (in memory and in the clone's git folder) over the new commits only: a write, a fast-forward and the merge `lore sync` makes read just those commits and their row versions, in the order a replay of the whole history would judge them. The whole history is read again only after a rewritten history (a force push, or `lore store compact --agent-commits`: it changes the commits' authors, so nothing the old replay decided is carried over), a pull onto a teammate's merge that reaches your copy through its other side, or a lore whose roster rules changed (an upgrade with the same rules reads the kept replay).

Security note: git lets anyone who can push write any author name and email into a commit, so these checks raise the bar (a hand-made row no longer passes as the admin's by default) but are not proof of who wrote it. Repository permissions stay the access control; signed changes are not part of this release.

## Files that are not rows

A note (`notes.txt`), a folder of your own or any other file that is not a row is left alone: lore never deletes it and never reads it. `lore doctor` names such files in each store clone so you can keep them or move them out. Do not commit them: a store may hold only lore's files (plus `README*`, `LICENSE*`, `.gitattributes` and lore's GitHub workflows), and lore refuses an org store whose branch holds anything else (`E_NOT_A_STORE`).

## Code repos

In a code repo the rows live in `.lore/data/`, and lore never commits there: you commit rows with your code. A hand edit of a committed row (fields changed, its `_hlc` left as committed) is picked up the same way: checked, re-stamped with your name and the time, and written back into the file for your next commit; a refused file is named with its line and reason, and the repo's pre-commit hook refuses to commit it (an unknown field or a value outside its field's set is named with its line) until you fix it or put it back. New and deleted row files in a code repo keep their usual handling: the repo's pre-commit hook checks a new file when you commit it, and a missing file is reported by `lore doctor` and comes back with git (`git checkout HEAD -- <file>`) ([Hooks and the merge driver](hooks-and-merge-driver.md), [Trash, restore from git and purge](trash-and-purge.md)).

## Try it

The example section `files` makes a git store, edits, refuses and deletes row files by hand, and commits with plain git: [`files`](../../tests/docs/sections/files.sh) ([output](../../tests/docs/transcripts/files.txt)).

## Related

- [Stores as plain folders](store-clones.md)
- [Edit a row in your editor](../knowledge/editing-rows.md)
- [Where lore keeps things](../operations/where-lore-keeps-things.md)
- [Hooks and the merge driver](hooks-and-merge-driver.md)
