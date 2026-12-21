# Your stores: list, move, retire

**In short:** a store is a place for lore notes outside the client's repo. This page covers the everyday commands for one person's stores: see which stores a repo uses (`lore store list`), read the marker that makes a folder a store (`lore-store.yaml`), decide whether its notes may reach client repos (`lore store visibility`), follow a store that moved (`lore store set-url`), split it into folders (`lore store folder add`), move a note into it (`lore row move`) and detach it (`lore store remove`).

## What it is and when you want it

Every repo with lore keeps its own notes in `.lore/data`, committed with the code. A **store** is a second place: a folder on your machine (`file://…`) or a private git repo that holds lore notes and nothing else. A repo attaches a store in `.lore/stores.yaml`, and from then on `--to <store>` writes a note there and every list shows it with the store's name in brackets.

You want these commands when:

- you keep notes that must never be committed into the client's repo (your rates, your own habits, notes about other clients), so they live in a store next to it;
- a note was written into the repo by mistake and should move to the store, keeping its id;
- the store folder or store repo moved or was renamed, and every repo that attaches it must follow;
- a store has grown and you want one folder per topic;
- you no longer want a repo to see a store.

Making a store and sharing one store across several repos is covered in [One store for several repos](shared-database-mode-b.md); git stores shared by a team are covered in [Lore for teams](../team/README.md).

## Before you start

- lore installed and the repo set up with `lore init` (here Alice's checkout of `github.com/client/website`).
- A place for the store. These examples use a folder store under `~/stores`. Write the address with a full path, `file://$HOME/stores/notes`, so your shell fills in `$HOME`.

## Step 1 — Make a store and look at it

`lore store init --name <name> --url <url>` turns the folder into a store and attaches it to this repo. The folder gets one file, `lore-store.yaml`: the marker that says "this is a lore store", with the store's permanent id (`sto_…`) and its visibility. The repo gets one line in `.lore/stores.yaml`. `lore store list` shows every store the repo sees, in the order lore looks in them, and whether each one can be reached right now (`REACH`):

<!-- example: stores#store-init -->
```console
# alice, in website
$ lore store init --name notes --url file://$HOME/stores/notes
✓ created store notes (sto_7a67…9504) at file://~/stores/notes; recorded in .lore/stores.yaml; commit it to share
$ cat .lore/stores.yaml
stores:
    - name: notes
      url: file://~/stores/notes
$ ls ~/stores/notes; cat ~/stores/notes/lore-store.yaml
README.md
lore-store.yaml
lore_store: 4
id: sto_7a67…9504
visibility: internal
created: "2026-11-02"
$ lore store list
stores:
  NAME   URL                                                                     FOLDER  READ_ONLY  BRANCH  PERSONAL  SOURCE       VISIBILITY  REACH  ADDRESS  AUDIENCE
  notes  file://~/stores/notes          false              false     stores.yaml  internal    ok              
count: 1
```
<!-- /example -->

The id in the marker never changes, even when the store moves; that is how lore knows a moved store is still the same store (Step 3). Commit `.lore/stores.yaml` if teammates should attach the same store; a `file://` store only exists on your machine, so for a personal folder store you may leave the file uncommitted.

## Step 2 — Decide whether its notes may reach client repos

A new store is `internal`: its notes show in your lists but never render into committed files such as `CLAUDE.md` or `AGENTS.md`, and never reach a client repo. `lore store visibility --name <name> --visibility shareable` lifts that. It asks first, because the next render may write the store's notes into files the client sees; without a terminal, answer with `--yes`. The setting is written into the store's own `lore-store.yaml`, so every repo that attaches the store follows it. Turning it back to `internal` names the repos to render again, since their committed files may still hold the store's notes:

<!-- example: stores#visibility -->
```console
# alice, in website
$ lore store visibility --name notes --visibility shareable
ERROR: [E_NEEDS_CONFIRM] store visibility notes: rows of this store will render into committed files and show in client repos; make it shareable?
  hint: ask the person, then rerun with --yes
(exit 26)
$ lore store visibility --name notes --visibility shareable --yes
✓ notes is shareable (was internal; lore-store.yaml written)
$ grep visibility ~/stores/notes/lore-store.yaml
visibility: shareable
$ lore store visibility --name notes --visibility internal --yes
✓ notes is internal (was shareable; lore-store.yaml written)
  re-render these repos (`lore render`): their committed files may hold its rows
    ~/work/website
```
<!-- /example -->

## Step 3 — Follow a store that moved

If the store folder moves (or the store's git repo is renamed), `lore store list` shows the old address as `missing`. `lore store set-url --name <name> --url <new-url>` records the new address in `.lore/stores.yaml`. It opens the new address first and refuses one that holds no store marker (`E_NOT_A_STORE`; for an empty repository the refusal says it is empty and names the push that fills it), except that a folder store moved to an empty git repository is copied there: set-url commits the folder's files (not its `.lore-state` lock and state) into lore's clone of the repository, keeps the store's id and says `copied the folder store … (committed, not pushed …)` and that `lore sync` pushes it; it pushes nothing itself, the next `lore sync` does. The folder is left as it was. A refused set-url leaves no clone of the new address behind, and an empty clone left by an older lore is removed before the check, so running it again after the push works. When the old address still opens it refuses a new address with a different `sto_` id, so a typo cannot point the name at another store. It also re-points the store's folder entries (`notes/golang`) and lists them (`folder entries re-pointed: notes/golang`); running it again with the current address repairs entries an older lore left on the old address. The store's id and notes stay as they were:

<!-- example: stores#store-moved -->
```console
# alice, in website
$ mv ~/stores/notes ~/stores/agency-notes
$ lore store list
store notes is attached by this repo's .lore/stores.yaml at ~/stores/notes, and that folder no longer exists: lore reads, migrates and fixes the rest without it; drop it: lore store remove --name notes (asks first; --yes for scripts); or, if its rows moved to another store, point it there: lore store set-url --name notes --url <url>
stores:
  NAME   URL                                                                     FOLDER  READ_ONLY  BRANCH  PERSONAL  SOURCE       VISIBILITY  REACH    ADDRESS  AUDIENCE
  notes  file://~/stores/notes          false              false     stores.yaml              missing           
count: 1
$ lore store set-url --name notes --url file://$HOME/stores/agency-notes
store notes is attached by this repo's .lore/stores.yaml at ~/stores/notes, and that folder no longer exists: lore reads, migrates and fixes the rest without it; drop it: lore store remove --name notes (asks first; --yes for scripts); or, if its rows moved to another store, point it there: lore store set-url --name notes --url <url>
✓ store notes (sto_7a67…9504) is now at file://~/stores/agency-notes (was file://~/stores/notes); its rows stay
  now naming it: .lore/stores.yaml notes
  note: the old address could not be read (E_NOT_A_STORE), so its store id was not compared
$ lore store list
stores:
  NAME   URL                                                                            FOLDER  READ_ONLY  BRANCH  PERSONAL  SOURCE       VISIBILITY  REACH  ADDRESS  AUDIENCE
  notes  file://~/stores/agency-notes          false              false     stores.yaml  internal    ok              
count: 1
```
<!-- /example -->

A git store's clone folder follows its address, so a renamed store repo would get a new clone. The same goes the other way: renaming a clone folder under `~/.lore/stores` by hand makes the next command clone the store again at its path, and lore then names the renamed folder as another clone of the same store that it no longer reads or writes, so you can copy what you need from it and delete it. Notes written while the old address was gone are commits in the old clone only, so `lore store set-url` carries that clone to the new address instead: the clone moves into the new address's folder, so the folder that serves the store carries its new name and the old-named one is gone (it prints `the clone ~/.lore/stores/_local/team-store moved to ~/.lore/stores/_local/team-notes (1 unpushed commit(s)); it now fetches from and pushes to …`), and the next `lore sync` pushes them. A clone you chose yourself (`lore store use`) keeps its folder. An old clone that holds nothing the store lacks moves the same way (`the clone ~/.lore/stores/_local/team-store moved to ~/.lore/stores/_local/team-notes; it now fetches from and pushes to …`), so every store set-url moves ends in its new address's folder, keeping the clone's git user. When the new address already has a clone with work of its own, set-url refuses (`E_REFUSED`) naming both clones and changes nothing; for an old clone with nothing to send it leaves that clone where it is instead and names it with the `lore store forget --url <old-url> --yes` that removes it, as it does when more than one old clone is left. `lore doctor` warns (`store_clone`) about a clone an older lore left at an old address with unpushed commits; its fix, `lore store set-url --name <sto_id> --url <url>`, carries it the same way.

A store repo that was deleted and made again at the same address (empty, or with another store's history) is not filled with the old store on its own. The write that finds it, and every `lore sync`, says the store was reset and keeps the commits on this machine (`E_REFUSED`), and `lore store init` at that address refuses to call it "already a lore store". There are two ways out: `lore store push --store <store> --restore --yes` puts this machine's copy back into the remote; `lore store forget --url <url> --yes` drops the old copy (it asks first, since that copy holds commits the remote lacks) and `lore store init --name <name> --url <url>` then starts a fresh store there. A store whose branch someone rewound (a force-push of an older commit, for example to drop a wrong row or a leaked secret) is refused the same way on every machine whose clone still holds the dropped commits: the sync says `the store at … was rewritten by someone: its branch main moved back, and 1 commit(s) it had (0c7c0fd) are no longer on it` and pushes nothing. `lore store push --store <store> --restore --yes` puts the commits back; to take the rewrite, `lore store forget --url <url> --yes`, then `lore sync` clones the store as it is now (this machine's commits that are not on it are dropped). A store compacted by lore (a higher epoch) is not a rewind: every clone adopts it once it has re-done the compaction from its own history, and refuses a higher epoch it cannot re-do ([Folding old history](../team/identity-and-stores.md#folding-old-history-lore-store-compact)). This holds for every kind of store (an org store too) and for every push lore makes (a sync, a write, an org link), and `lore store doctor` and `lore doctor` name the reset and the same two ways out. `lore store push --restore` checks the remote itself, so it works as the first command after a wipe. Once someone has put the store back, every other machine's next sync sees the remote shares its history again, clears the reset by itself and says `the store at … is back`. When someone started the store fresh instead (the remote now holds a store with another id), every other machine's sync and `--restore` say so and offer the one way that works there: `lore store forget --url <url> --yes`, then `lore sync` clones the new store. Starting fresh on an org's store (`lore store forget --url <url> --yes`, then `lore store init --name <name> --url <url>`) keeps it the org's store: nothing is written to the repo's `.lore/stores.yaml`, and init names the setup team step that writes the org's file and roster again, then `lore member add` for each teammate.

The `note:` line says the old address could not be read (the folder is gone), so the two ids were not compared. Do this once in every repo that attaches the store, then commit `.lore/stores.yaml`.

An org's store, `me` or a store named by its `sto_` id lives in `~/.lore/config.yaml`, not in a repo, so `lore store set-url --name <org> --url <new-url>` works from any folder, a repo or not. Every store an org lists is named the same way: the org's name (its company store), the store's own name (`--name lore-ops` for a second store `lore org store add` added, an admins-only one too), `<org>/<store>`, a setup's name, or `me`; the same names work for `lore store push`, `show` and `forget` outside a repo, a store name two orgs share is refused naming each `<org>/<store>`, and a name that is none of these is refused listing your orgs, their stores and your setups. Every line set-url prints, a refusal's hint too, names the store you named, never another. Run by an admin of the org (the admin role on the org's roster, whether or not this machine has a setup), it also records the new address in the org's `lore-org.yaml` (in the org folder's store, also when the store that moved is a second one), which the next `lore sync` pushes. Because every teammate's lore follows that file, it first stops with `E_NEEDS_CONFIRM` saying what it would write (asked at a terminal) and writes nothing until you add `--yes`, as `lore org config set` does; a new address that is a path on this machine is called out there and in the result (`teammates cannot fetch from it`). A teammate's lore follows that file once the move reaches the address their clone uses, so when the store moved to a new repo and the old one still exists, your next `lore sync` (or `lore store push --store <name>`) also sends the move to the old address after the new one has it; a teammate's next `lore sync` then pulls it there and follows to the new address. Commits a teammate pushed to the old address that your clone never fetched (you did not sync before set-url, or they pushed before following) are taken in first: set-url merges what the old address holds into the clone (`took in 2 commits a teammate pushed to the old address <old-url> …`), and the sync that sends the move takes in anything pushed there since and sends it to the new address first, so the new address loses nothing and the push to the old one is a fast-forward. Each remote the forward pushes to gets exactly one line of its own with the commits git counted there: `lore: store <name>: forwarded 3 commits to the new address <new-url> (branch main, now at commit …): took in 1 commit a teammate pushed to its old address …` (only after such a take-in) and `lore: store <name>: forwarded 2 commits to the old address <old-url> (branch main, now at commit …)`, or `its old address <old-url> already holds the move` when nothing was pushed there; the store line's `sent` counts only what its own push sent, never these. A teammate follows in the `lore sync` that brings the move, run from home or from a code repo: lore copies the moved `lore-org.yaml` right after that sync's fetch, for the stores it synced only. The old address gets only what the new one already has, through a plain push, never on a read or a hook; one that does not answer, or that a teammate pushed to while the sync ran, is tried again at the next sync, and one whose commits clash on rows lore cannot merge, that refuses the push for good or holds no repository is said once: teammates still on it follow only if it redirects to the new address (a renamed repo), otherwise each runs `lore store set-url --name <name> --url <new-url>`. Moving a store to an address and straight back before anything was pushed leaves no commit: both move commits are dropped and the line says so, and a folder the clone left empty (`~/.lore/stores/_local`) is removed. The clone's line counts what waits after every set-url commit, as `git rev-list --count origin/main..HEAD` does. A store nobody has written to yet (its remote is still an empty repository) moves to another empty repository too: only its address changes, and set-url says `the store holds nothing yet at either address, so only its address moved`. When the new address is empty but your clone of the old one holds the store, set-url keeps the store's id, carries the clone there, and the next `lore sync` (or `lore store push --store <name>`) sends its history: the carried clone forgets what it knew of the old repository, so the empty new one is filled, never taken for the old store deleted and made again (no `--restore` needed). Run by a member, it moves only that member's machine and says `lore-org.yaml of <org> left as it is: only an admin of <org> changes the store's address for the whole org`; the member asks an admin to run it. Until an admin does, `lore org refresh` on the member's machine keeps the address set-url recorded there (`kept <old-url> → <new-url>`) instead of copying the old one back from the file. Teammates whose lore still names the old address cannot read the org's file there, so tell them the new address yourself; each runs the same `lore store set-url` once. The org's clone moves from `~/.lore/stores/<old-owner>/<repo>` to the new address's folder whether or not it holds unsent work, and keeps the git user of the org: your identity in that org (`orgs[<org>].identity`), the one its commits are authored with, also when your own git or lore identity is a personal one; when set-url sets it, the line says `git user set to <name> <org email> (your identity in org <org>)`. A clone at the old address that set-url could not move (`lore store doctor` names any an older lore left) is named as no longer used, with the `lore store forget --url <old-url> --yes` that removes it.

## Step 4 — Split a store into folders

`lore store folder add --store <store> --folder <folder>` creates a folder inside the store, one per topic or per client. A folder name is snake_case and cannot be `org`. Write to it with `--to <store>/<folder>`; the first write attaches the folder in `.lore/stores.yaml` as its own entry, so a repo only shows the folders it uses. A store attached whole (an entry with no `folder:`) is every folder of it: `rule list`, `task list`, every other list, `search` and `lore sql` read all its folders, each row labelled `<store>/<folder>`, and `--store <store>` keeps just them. In a repo, `lore sql run --store <store> --query <query>` runs the query on that store alone: the plain names (`res_person`, `memories`) and every `<table>_all` view hold only its rows, never the repo's; `--store repo` reads the repo's own rows alone, and a name no store answers to is refused with `E_NOT_FOUND`, never ignored. The org's own attach of a repo it owns with no link (its store's root folder) is not a whole-store entry: lists there read the root only, so a folder written with `--to <org>/<folder>` shows once the repo attaches it with `lore store add --folder`. `lore store folder list [--store store]` lists a store's folders, who made each and whether this repo attaches it (`team`, `me` and an org's store work outside any repo too: [Client folders from the parent folder](../team/client-folders.md)):

<!-- example: stores#store-folders -->
```console
# alice, in website
$ lore store folder add --store notes --folder golang
✓ created folder golang in notes (prj_2ad3…f891; shown only in repos that attach it)
$ lore memory add --to notes/golang --body 'Close every channel from the sender side.'
lore: wrote ~/stores/agency-notes/golang/actors/act_162d…9666.json (store notes/golang)
lore: wrote ~/stores/agency-notes/golang/projects/prj_2ad3…f891.json (store notes/golang)
lore: wrote ~/stores/agency-notes/golang/memories/mem_54fe…28f2.json (store notes/golang)
✓ mem_54fe…28f2 [notes/golang]
  scope: [project]
$ cat .lore/stores.yaml
stores:
    - name: notes
      url: file://~/stores/agency-notes
    - name: notes/golang
      url: file://~/stores/agency-notes
      folder: golang
$ lore memory list
mem_54fe…28f2 [retrieved] Close every channel from the sender side. [notes/golang]
$ lore store folder list --store notes
store notes folders:
  FOLDER  ID                                    CREATED BY  CREATED  ATTACHED HERE  ROWS
  golang  prj_2ad3…f891  -           -        yes            3
```
<!-- /example -->

## Step 5 — Move a note out of the repo

Alice wrote a rule into the repo that belongs in her store. `lore row move --id <id> --to <place>` moves any row and keeps its id; `<place>` is `repo`, `me` (your personal store), `<store>` or `<store>/<folder>`. It asks first, because the row becomes visible to everyone who can open the target. The old copy in `.lore/data` is not deleted: it becomes a *tombstone*, a small file with `"_deleted": true`, so a teammate who pulls also drops the row instead of bringing it back. When the target already holds a row of the same kind with the same name, or one whose body shares most of its words, the move lists the pair after the ✓ line as `lore move --from` and store adopt do (both ids, the command that reads both and the delete that drops one; with `--with-children` the sub-tasks are checked too); both are kept, lore never merges, and `--json` lists every pair under `duplicates`. Commit the tombstone with your next change:

<!-- example: stores#move-a-row -->
```console
# alice, in website
$ lore rule add --body 'Keep the agency hourly rate out of the client repo.'
lore: wrote ~/work/website/.lore/data/rules/rul_05e9…4603.json
✓ rul_05e9…4603
  scope: [project] severity: must
$ lore row move --id rul_05e9…4603 --to notes
ERROR: [E_NEEDS_CONFIRM] This becomes visible to everyone with access to notes (internal):
  "Keep the agency hourly rate out of the c…" (rul_05e9…4603, id kept), now in repo
Move it?
  hint: ask the person, then rerun with --yes
(exit 26)
$ lore row move --id rul_05e9…4603 --to notes --yes
lore: wrote 3 row file(s) in ~/stores/agency-notes/_store (store notes)
lore: wrote 1 row file(s) in ~/work/website/.lore/data
✓ rul_05e9…4603 moved to store notes (same id; the old copy is tombstoned)
$ lore rule list
rul_05e9…4603 [must/always] Keep the agency hourly rate out of the client repo. [notes]
$ cat .lore/data/rules/rul_05e9…4603.json
{
  "_deleted": true,
  "_hlc": "2026-11-02T10:01:40.000Z/0002/act_162d…9666",
  "_table": "rules",
  "_v": 2,
  "id": "rul_05e9…4603",
  "updated_at": "2026-11-02T10:00:00.000000001Z",
  "updated_by": "act_162d…9666"
}
```
<!-- /example -->

For a task, `--with-children` moves its whole subtree; moving into a client repo refuses rows that carry internal metadata unless you pass `--drop-internal`.

The rows that exist for a moved row move with it, keeping their ids, in every move (one row or `--from`; folder to folder, store to store, out of a repo): the secret allow entries that approve a value in it (what `--not-a-secret` wrote), its comments, the commits linked to it and the links it starts, each with its own allow entries. The move says what came along (`2 secret allows, 1 comment moved with it to <place> (same ids)`), and the old place keeps only their tombstones, so the row passes the secret check at its new place without a new answer. A file allow entry (`lore secrets allow --file`) approves a repo file, not the row, and stays. Into a client repo only the allow entries follow; the comments, commit links and links stay in the old place, and the move names them (`… of it stay in <place>: a client repo gets no comments, commit links or links from our side`) with the `lore move --id <id> --to <client-repo>` that moves one on purpose.

Until the tombstone reaches another checkout (a teammate has not pulled it yet, or a clone still on the lore 0.1.17 format), that checkout holds the old copy too. The moved copy records where it came from, so `lore show --id <id>` there reads the moved copy and the lists show the row once, at its new place. If the old copy was edited after the move (by lore 0.1.17), both copies stay visible and `E_AMBIGUOUS_ID` names them: `lore fix` (in a migrated repo) or `lore migrate run` (in one still on the 0.1.17 format) merges the edit into the moved copy.

In a repo linked to a store folder (`lore org link`), a move out of the repo removes the repo copy outright once the store holds the row, instead of a tombstone, and the rows that belong to it (comments, allow entries) move with it, as in every move. When no note is left in `.lore/data`, the actor and project rows go too; the repo keeps `_meta.json`, its policies and its repos row, and the project row those still reference stays, which the move says (`projects/<id> stays: repos/<id> project_id references it`). The 0.1.17 `entity_tags` link files that tag a moved row go with it (the migration folded them into the row's `tag_ids`, which travel to the store). Once the repo keeps no rows of its own, the move says so (`this repo keeps no rows of its own now: they live in <store>/<folder>, …`): what stays in `.lore/data` is `_meta.json` and lore's bookkeeping rows, kept on disk (tag links an earlier move left behind too; lore never deletes them unasked) and never blocking `lore sync`, even when `.gitignore` excludes `.lore/`.

A linked repo with no notes left that still holds other rows (an actor row, a comment or a tombstone of a row the folder holds, its policies, a tag whose name the folder has a tag of) gets a `lore doctor` warning with the count; `lore doctor --fix` removes every row the folder (or, for an actor, any store the repo reads) holds, writes each policy whose key the folder does not set into the folder under its own id (but a setting that shapes the repo's committed files, such as `context.targets` or a `.lore/LORE.md` budget, stays in the repo, which every clone reads; `lore doctor` names one only the folder sets, with the command that copies it into the repo), and records the removals so the repo's pre-commit takes them. It never overwrites a folder's policy (a different value keeps the repo row, named), and a row the folder does not hold stays, named with the `lore move --id <id> --to <store>/<folder> --yes` that moves it. Its project and repos rows go too: a linked repo's identity lives in the store link, so its project is the linked folder's and `lore sync` writes no repos row back (the repos row's confirmed addresses are kept in `_meta.json` first). Only `_meta.json` (and those committed-render settings) stays; `_meta.json` is no row: the store's link names the repo by its project id, and its repo id stamps what the repo writes. After `lore doctor --fix` the repo's `.lore/data` holds no rows but those settings; the render targets `lore init` and `lore render --add-target` choose, and `lore policy set` of a key that shapes the committed files, go to the repo, and the other settings the repo saves (every settings write with no `--to`: `lore secrets allow --file` entries, secret rules, policies, vars, metadata, kinds and resources) go to the linked folder (the same holds in a client repo with no lore data of its own that `lore org link` linked by its remote: there a `lore secrets allow --file` line a refused commit prints saves its entry in the linked folder, and the commit and pre-push checks read it from there), and a linked folder not attached here refuses the write instead of putting it in the repo, and `lore repo set-url` keeps the confirmed addresses in `_meta.json`. Every everyday command works there and writes nothing into `.lore/data`: `--scope dir:<path>` writes its folder scope row in the linked folder, `--scope repo` and `--repo <mount name>` name the repo by the id in `_meta.json` (the link holds it, so no repos row is made again), and `--project <name>` finds the linked folder's project. The repo's pre-commit names the command that removed the rows (`lore doctor --fix`, `lore move` or `lore store adopt --remove-source`).

A linked own repo whose `.lore/data` holds no notes of its own takes the linked folder's project as its project, also when `lore init` gave it a project row of its own (before or after `lore org link`): every row it writes into the folder gets that project, so `lore tag attach`, `lore tag list` and every list of this project find the rows the repo just wrote, and a teammate's clone that keeps `.lore/` out of git names the same project. The repo's own id stays its name in the link (`_meta.json`). A repo that still holds notes in `.lore/data` keeps its own project until they move to the folder (the `lore doctor` warning names the command). A tag is no note there: `lore row move --from repo` leaves a place's tags where they are and points each moved row at the folder's tag of the same name, so a repo whose notes all moved (a lore 0.1.17 project's tag included) takes the folder's project, and `lore doctor --fix` removes a leftover tag whose name the folder has. Rows an older lore wrote into the folder before the folder had its project row carry the repo's own id: `lore doctor` counts them (`<org>/<folder> holds N rows with this repo's own project id …`) and `lore doctor --fix` points them at the folder's project, one update per row. Copies of the store's rows in a linked repo's `.lore/data` (lore 0.1.98's `lore fix --all --migrate` wrote them from an old `.lore/lore.db`) are named by `lore doctor` (`store rows in a linked repo's .lore/data`); `lore doctor --fix` copies each note file (a task, task list, memory, rule and the like) git does not track whose row the folder holds, as new or newer, to `~/.lore/trash/stray-rows/<time>-<repo>/` with a `manifest.json`, then removes it; a committed file or a copy edited here after the store's is named and left alone, and the actor and project rows such a run left go with the leftovers above, in the same run. A plain `lore doctor` writes nothing to any store.

To move many notes at once, name the place they are in instead of an id: `lore move --from notes/golang --to notes/go --dry-run` lists every note of the folder that would move (by kind, then one line per row) and writes nothing; it prints the command that does the move. `lore move --from notes/golang --to notes/go --yes` moves them all with ONE commit in the target and ONE in the source, whatever the number of rows, every row keeping its id. `--where` narrows it with the filter of the bulk deletes (`--where 'table=rules'`, `--where 'severity=must'`, `--where 'created_at<2026-06-01'`; repeat it, all must match). `--copied` narrows it to the rows `--to` already holds a live copy of (the same id: `lore store adopt` and copied row files keep ids, so moving old notes into a store can leave thousands of rows live twice, which `lore doctor` reports as `copied_id`): `lore move --from repo --to notes/shop --copied --yes` settles them all with one commit in each store, each row keeping one copy, its newest text, in `--to`; where the `--from` copy is the newer one, its text replaces the older copy in `--to`, and the run says how many did (`2 newer in repo: their text replaced the older copy`). The folder's own bookkeeping (its project, policies, tags, metadata keys and who wrote there) stays where it is; each moved row now belongs to the target folder's project, as a note written there does, so the rows move on again later from the new folder. The tags stay with their place too: each moved row takes the target's own tag of the same name (written there once, for every row that shares it, when the target has none), and the move and its `--dry-run` list each copy (`tag billing: notes/go gets its own copy (tag_…)`), so a later move from a repo that reads only the new folder finds every tag; a one-row `lore row move --id` does the same. A row an older lore moved may still hold a tag id that no attached store holds: the move keeps that id as it was and says so (`kept tag … as it was`) instead of refusing. A task list moves before its tasks, so each task keeps its list. Each row passes the same checks as a one-row move (secrets, a client repo's rules, an admin's company rules): one refused row refuses the whole move before anything is written, and the error names it. The `--dry-run` runs every one of these checks too, so it refuses whatever the move would refuse. The secret scan runs over every row first: when rows hold something that looks like a key, the refusal (and the `--dry-run`) names every such row and prints the move again with `--secret-unstored`, `--secret-ref "<manager>://<entry>"` (one for all rows, or one per finding in the order listed) or `--not-a-secret --reason "<why>"`, each answering every row listed. A note that is already in the target too (an earlier move that stopped half way) only gets its tombstone, so running the same move again finishes it. When the target's copy is older than the one moving (`lore store adopt` copied the note, then an older lore edited the copy that moves), keeping it would lose the edit, so the move is refused (`E_REFUSED`, nothing moved) and names the move the other way, which keeps the newer copy; a one-row `lore row move` does the same. When the target already holds a note of the same kind with the same name (its title, else its summary, else its first line), or one whose body shares most of its words, the move and its `--dry-run` list each pair as store adopt does: both ids, the command that reads both (the dry run reads the moving note where it still is) and the delete that drops one. Both are kept; lore never merges. The printed command keeps the `--setup` you gave, so from your home folder it runs as printed. When the role rule refuses a member's move (into the company folder, or the folder of a team they are not on), nothing is written and the refusal names the same bulk move, every flag included, for an admin to run.

To move a whole folder into another store of the org under its own name (a client folder into the client's own store), name the same folder in the new store: `lore move --from acme/shop --to clientshop/shop --dry-run` lists the rows and says `would move folder shop from acme/shop to clientshop/shop`. Folder names are unique across an org's stores, so `lore store folder add` there refuses the name and the move makes the folder instead: every row moves, the folder's own bookkeeping too (policies, tags, metadata keys; the new folder has its own project), its repo links (`lore org link`) go with it, and the old folder is removed, what is left of it (its old project row) going to that store's trash. `--where` is refused for such a move, since the rows it leaves would keep the name in the old store.

## Step 6 — Detach a store

`lore store remove --name <name>` takes the store out of this repo's `.lore/stores.yaml`. It asks first. `lore store remove --name <store>/<folder>` detaches one folder entry (the name `--to` and `lore store list` use); removing the store detaches its folder entries too. The store and its notes are untouched; the repo simply stops seeing them. To delete this machine's copy of a git store as well, use `lore store forget`:

<!-- example: stores#detach-a-store -->
```console
# alice, in website
$ lore store remove --name notes/golang --yes
✓ detached folder entry notes/golang from .lore/stores.yaml; its rows stay in the store (`lore store forget` drops this machine's copy); commit the file to share
$ lore store remove --name notes
ERROR: [E_NEEDS_CONFIRM] store remove notes: detach store notes (file://~/stores/agency-notes) from this repo? its rows stay in the store
  hint: ask the person, then rerun with --yes
(exit 26)
$ lore store remove --name notes --yes
✓ detached store notes from .lore/stores.yaml; its rows stay in the store (`lore store forget` drops this machine's copy); commit the file to share
$ lore store list
count: 0
$ lore rule list
(no rules)
$ ls ~/stores/agency-notes
README.md
_store
golang
lore-store.yaml
```
<!-- /example -->

After the detach, `lore rule list` no longer shows the store's rule, while the store folder still holds it (and the `golang` folder).

**A store whose folder is gone.** When `.lore/stores.yaml` attaches a folder store (`file://…`) whose folder no longer exists or is empty, for example another repo's `.lore/stores` that was migrated, moved or deleted since, lore leaves that store out instead of failing: every command, `lore migrate run` and `lore fix --all --migrate` included, reads and runs on without it and says once which store and which folder, and `lore doctor` reports it as a `store_access` warning. A write that names the store, or names no `--to` (it could belong there), is refused with `E_NOT_A_STORE` until you settle it: `lore store remove --name <name>` drops the entry (it asks first; `--yes` for scripts), or `lore store set-url --name <name> --url <url>` points it at the store its rows moved to (when the other repo is still there, `lore store list` in it shows where its rows are now). A relative `file://../other/.lore/stores` is read from the repo top for this check.

## Try it — try to move the note back

Run this right after Step 5, while the store is still attached. A moved row cannot go back to a place it left: the tombstone it left there stays the last word, so lore refuses `--to repo` for the rule from Step 5 (`E_UNSUPPORTED`, exit 23) and the rule stays in the store. If the note really belongs in the repo again, add it as a new row there:

<!-- example: stores#no-way-back -->
```console
# alice, in website
$ lore row move --id rul_05e9…4603 --to repo --yes
ERROR: [E_UNSUPPORTED] rul_05e9…4603 was in store repo before and left it; a row never returns to a place it left
  hint: keep it in notes
(exit 23)
$ lore rule list
rul_05e9…4603 [must/always] Keep the agency hourly rate out of the client repo. [notes]
```
<!-- /example -->

## Sync every store from anywhere

`lore sync` in a code repo syncs that repo's stores, then pushes the waiting commits of any store of the repo's own org that your `~/.lore/config.yaml` lists and the repo does not attach (a note written there with `--to <store>/<folder>`), one line each. Such a push first merges what teammates pushed to that store, so its line counts like any other store line (`pulled and pushed (sent 7, received 2, …)`, the commits git moved each way) and its push line (`lore: pushed store <store>: commit …`) is printed on stderr, also from a repo outside every setup that attaches no store. Another org's stores are never pushed or named from it: with two orgs on one machine, a store of the other org waits for a `lore sync` in one of that org's repos. The other org's stores are not fetched or read from it either, also not to decide which org the repo belongs to, once the repo names its org (the folder's setup, `LORE_ORG`, `lore org use`, `.lore/org.yaml`) and no pattern of the other org matches its remote. A repo no org claims still sends every waiting org store, as before. Run it where there is no code repo (your home folder, the plain parent folder of your client repos) and it syncs every store the setup of that folder sees, the same set `lore store list` shows there, then pushes the waiting commits of the org stores of that setup's org (a folder added or a note written from that folder, which said "lore sync sends it"); a folder in no setup sends the waiting commits of every org store your `~/.lore/config.yaml` lists, and the sync's first line says so when this machine has setups ("no setup covers this folder, so this sync covers only the stores `lore store list` shows here and the org store clones with commits waiting; `lore sync --setup <name>` syncs every store of a setup", naming yours); a store clone counts as waiting only for commits on its store branch (a branch made by hand in the clone is never pushed, and `lore store doctor` names it): one line per store, the same shape as in a code repo (`up to date`, or `pulled`, `pushed`, `pulled and pushed` or `refused` followed by the counts `(sent N, received N, merged N, refused N)`; a store that did not answer reads `offline: <address> did not answer: <reason>`), and the push lines of each store on stderr. A store has one name on every path: the name `lore store list` gives it in the org's own repos and outside any repo, `<store>/<folder>` for a folder, and nothing else, whatever this repo's `lore store list` calls it. So a client repo, which attaches a folder of the client store under the org's name and the team store's `org` folder, prints `store client-store/bigco: …` and `store acme/org: …`, the same names as the org's repos and the push lines; outside any setup your local personal store is `me`. `sent` and `received` are commits, counted by git (`git rev-list --count`): `sent` is every commit that reached the remote, the merge commit the sync made included, and `received` is the commits the remote held that your clone did not (a teammate's), never that merge commit, so they agree with the push line and with `git log`; when the rows behind them differ the line adds them (`; rows: 5 sent, 4 received`), and `--json` keeps the row counts as `sent` and `received` with the commits as `sent_commits` and `received_commits`; `merged` and `refused` are note rows. A push that sent commits carrying no note row (a store link from `lore org link`, the org file, the move `lore store set-url` commits) is still `pushed`, and its `sent` counts those commits like every other line, ending with how many there were: `pushed (sent 2, …); pushed 2 local commits with no note rows (store links or org settings)`, in a code repo too (`"pushed": true` in `--json`); the same commits are on its push line (`lore: pushed store client-store: commit … (2 commits)`) and in `--json` as `sent_commits`, while `--json`'s `sent` stays the note rows (0). `lore sync --json` lists them under `data.stores` (each with `store`, `url`, `status`, and for a store that failed `error` and `next`). Inside a store checkout (`cd ~/.lore/stores/<owner>/<repo>/<folder>`) it syncs that store only. `lore sync status` there shows the same stores: each one's commits ahead and behind of its remote as of the last fetch, its last push and push mode, and any refused push (no network is used). A store whose address now answers that there is no repository (it was moved, renamed or deleted, or your access was removed) is not called offline, in a code repo or outside one: its line says so with git's reason, the command exits non-zero (`E_STORE_UNREACHABLE`), and it names the way out for each case: `lore store set-url --name <store> --url <new-url>` for a move, an empty repository at the old address and then `lore store push --store <store> --restore --yes` from the clone with the most work for a deletion, and an admin of the store for lost access. `lore doctor`, `lore doctor --all` and `lore org refresh` name the same steps, never an ssh alias, `lore store init` or "retry". A store or repo remote that does not answer is still offline (exit 0, nothing lost), but its line names the address and git's or ssh's own reason (`ssh: connect to host … port 22: Connection timed out`), and `lore sync --json` carries it: each such store has `offline`, `url` and `error`, and the repo's live pass has `live_offline` and `live_error`. A call whose connection never opened (a timeout, a refused or unresolved host) is tried once more before it counts as offline, once per command: when that retry did not connect either, the remote counts as offline for the rest of the command, so a sync that then pushes the waiting live writes tries that push once, not twice; a store that sent its commits in the run and then stopped answering says so instead of "local changes kept".

When lore keeps a store's push on this machine (a removed member's later writes, a roster change only an admin may make, notes whose writer has no actor row anywhere), the store's line says so once: `store <store>: held: <why>; N local commit(s) kept on this machine, not pushed` with what sends them, never `up to date`; another folder of the same store clone says `held: the same push as <store> (one store clone): see its line`, after its own counts when commits still came in. The sync then exits `E_REFUSED` (exit 23: `sync: held the push of store <store>; its local commits stay on this machine, not pushed`), in a code repo and outside one, and `--json` answers that error (`"code": "E_REFUSED"`, the message naming each held store). Do what the line says, then run `lore sync` again; a waiting org store clone whose push was just held is not pushed a second time in the same sync. Row files changed by hand that lore holds (more than 3 at once, or a row someone else wrote) end the sync the same way: `E_REFUSED` (exit 23) after their held line, with every held file in the `--json` error's `details.hand_held` ([editing by hand](editing-by-hand.md#many-files-at-once-or-someone-elses-row-are-held)).

A store that cannot be reached or fails does not stop the others: its line says why, and when any store failed `lore sync` ends with an error naming each failed store and its next step (exit non-zero, `E_STORE_UNREACHABLE` for a store it could not reach).

Every git call of one lore command to an ssh host shares one ssh connection, so a sync with three stores on one git host pays one ssh handshake, not one per store and call. lore puts its own small ssh program (`~/.lore/run/ssh-share/ssh`) in `GIT_SSH` for the command: for each host it asks `ssh -G` for your ssh config and, unless that sets `ControlMaster` or `ControlPath` (your own sharing wins), adds `-o ControlMaster=auto -o ControlPath=<socket> -o ControlPersist=60s`. The socket is named by your whole config for the host, so two aliases of one host with different keys never share a connection. git prefers your own `GIT_SSH_COMMAND` or `core.sshCommand` to `GIT_SSH`, so those are left exactly as they are, and so is lore's own key route (`github.ssh_key` of a setup); a `GIT_SSH` of your own turns it off too. The connection is not closed when the command ends: it serves the next lore command or git hook within 60 s, then ends by itself. The sockets live in `~/.lore/run/ssh-share` (or, when that path is too long for a socket, a private `lore-ssh-<uid>` folder in your temp folder). lore writes the program only into a lore home that is already there, and a help, version or `--dry-run` call writes nothing for it. `LORE_SSH_SHARE=0` turns it off; on Windows it is off.

```
$ cd ~/code && lore sync
store agency: up to date
store notes-two: pulled (sent 0, received 1, merged 0, refused 0)
store me: up to date
```

## Pitfalls

- **Every confirm needs `--yes` without a terminal.** `store visibility`, `store set-url` onto a store whose old address still opens, `store remove`, `row move`, and `store init`, `add` or `set-url` when the url would land in `.lore/stores.yaml` of a client repo or is one of your org's stores (committed, so visible to everyone who can read the repo) stop with `E_NEEDS_CONFIRM` (exit 26) in a script or a coding agent's shell. Ask the person, then rerun with `--yes`.
- **`file://~/…` is not expanded.** Write `file://$HOME/…`.
- **A move is one way.** A row never returns to a place it left (`E_UNSUPPORTED`); pick the target with care, and write a new row if you change your mind.
- **A moved row leaves a tombstone in the repo.** Commit it with your next change, so teammates who pull drop the row from the repo too.
- **Two entries on one place.** Two `.lore/stores.yaml` entries can name the same place, for example `stag` as `<url>?branch=staging` and `stag2` as `<url> --branch staging`. Lists and search show its rows once under the first entry's name (`[stag]`), even a row written `--to stag2`; `--store stag2` still answers under that name. `lore sql` reads each place once too, under the first name: `source` is `stag` for every row, and a query counts each row once.
- **An ssh alias of yours is not a store url for the team.** `.lore/stores.yaml` is committed, so it holds the canonical url (`git@github.com:agency/notes.git`). Type your alias url (`git@work-gh:agency/notes.git`, where `~/.ssh/config` says `HostName github.com`) and `lore store init` or `lore store add` stores the canonical url, records your spelling under `access:` in `~/.lore/config.yaml`, scoped to the owner (`git@github.com:agency/` → `git@work-gh:agency/`, so your stores under another account are not sent through the alias), and says so ([Reaching stores through your own ssh alias](../reference/config.md#reaching-stores-through-your-own-ssh-alias-access)).
- **`shareable` is about committed files.** It does not copy the store anywhere; it only allows its notes into renders and client repos. Check with `lore render --dry-run` before you commit the render.

## Related

- [One store for several repos](shared-database-mode-b.md): `lore store init` and `lore store add` across several repos, and converting an old shared database.
- [How notes travel with git](how-notes-travel-with-git.md): the repo's own notes in `.lore/data`.
- [Trash, restore from git and purge](trash-and-purge.md): what happens to deleted rows.
- [Configuration › lore-store.yaml](../reference/config.md#lore-storeyaml): every key of the marker.
- [How writes reach the remote](../team/identity-and-stores.md#how-writes-reach-the-remote): pushing a store in batches or only on `lore sync`, and folding its old history with `lore store compact`.
- [Lore for teams](../team/README.md): git stores shared by an agency and its clients.
- [Feature index](../reference/features.md)
