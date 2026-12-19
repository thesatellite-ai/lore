# Story LC: a repo's whole history, in every realistic order (lifecycle generator)

Test: `TestStoryLCLifecycle` (tests/stories/LC_lifecycle_test.go, steps in tests/stories/lifecycle.go); the generator's own check `TestLCOrdersRespectDependencies`. Regression: devco:D-1084 (and devco:D-1089 for the commit link of the rows steps, devco:D-1090 for the exact linked folder).

A real repo reaches its state through history: `lore init` before or after a link, rows written into the repo and moved to the store later, `/.lore/` ignored from the start or only once the rows moved, a lore 0.1.17 project upgraded with `lore migrate run`, a teammate who joins before or after the admin's `lore member add` is sent. Issue #271 slipped through twice because every test started from a repo set up one clean way; this story walks a synthetic repo (Alice's `demo-app`, her org `acme` with its store, Bob as the teammate) through generated orders of those steps instead.

## The steps

- `old`: a lore 0.1.17 project (format 1) committed in the repo, with a tag and the `entity_tags` link 0.1.17 kept for it (the `V017Repo` fixture). Only first.
- `migrate`: `lore migrate run`, committed. After `old`.
- `init`: `lore init`. Not in a 0.1.17 repo.
- `rows`, `rows2`: a tag (`lore tag add`), a task and a memory with that tag, and a rule, every one written with no `--to`, as a person writes them; they land where lore says a write goes (the repo, or the linked folder once the repo is linked). The task is also linked to the repo's `HEAD` commit (`lore link add --entity <task> --commit HEAD`, no `--to`) and `lore commit show --id HEAD` must list it: a commit link needs the repo's project, which a repo linked with no `lore init` takes from its linked folder (devco:D-1089).
- `ignore`: `.gitignore` excludes `/.lore/` (taken out of the index when it was committed), committed through the hook.
- `link`: the org store is made (`lore store init`, `lore org create`) and the repo linked to `acme/demo-app` as its default (`lore org link --own --default`).
- `move`: `lore row move --from repo --to acme/demo-app`. After `link`, while the repo holds rows.
- `sync`: the code repo pushed and `lore sync`. May come more than once.
- `landpr` (devco:D-1096): a task done in the unlinked own repo and `lore sync`: on the shared remote the landing goes to branch `lore/land` for a pull request and `main` does not move. After `init`, before `link`.
- `branch`, `rewrite`, `resign` (devco:D-1098): Alice writes a memory on code branch `feat/h362` (an open layer of `acme/demo-app`) and syncs; the store branch is then rewritten by hand from that layer's base on (same trees, new ids, force-pushed, her store clone reset to it, as the `git filter-repo` line an older lore printed did), so the layer's base is off the branch; then an older lore's agent-signed commit is on the branch and the admin runs `lore store compact --store acme --agent-commits` (`--dry-run`, then `--yes`): the dry run names no layer for the archive, the run archives none, and the memory is still read on `feat/h362`.
- `deadattach`, `dropattach` (devco:D-1101): the 0.1.17 project's `.lore/stores.yaml` attaches another repo's folder store as `shared`, and that repo's folder is then removed, before `migrate`; later the person runs the step doctor prints for it, `lore store remove --name shared --yes`, and commits. While the dead attach is there no write with no `--to` is taken (it could belong to the gone store), so `rows` waits for `dropattach`.
- `olddb`, `fixall`, `strays` (devco:D-1120): `olddb` leaves an older lore's `.lore/lore.db` (untracked) in a repo already on today's format, holding the project, task lists and actors that are in neither `.lore/data` nor the store; `fixall` runs `lore fix --all --migrate` with `--jobs 1` and `--jobs 8` and fails when a row file appears in `.lore/data` or a line imports from `lore.db`; `strays` (linked, with rows in the store) leaves copies of the folder's rows untracked in `.lore/data`, as lore 0.1.98 did: `lore doctor` names them, `lore doctor --fix` backs them up with a manifest under the lore home and removes them, while a copy edited here and a committed copy stay. After every step a linked repo's doctor must not report store rows in `.lore/data`.
- `toolfiles` (devco:D-1164): a tracked `GEMINI.md`, an `AGENTS.md` that `.gitignore` excludes (taken out of the index when it was committed) and that exists in Alice's clone only, and no `context.targets` row (`lore policy unset`); `lore render` names the ignored file (it does not choose the targets) and the result is committed. From then on, once Bob joined, his `lore render` of the committed state must change none of `.lore/LORE.md`, `GEMINI.md` and `AGENTS.md`.
- `join`: Alice adds Bob (`lore member add`) and syncs, then Bob joins on his laptop with the guided setup and clones the repo.
- `join-early` (#272): Bob imports the org and runs the join step before Alice's add is sent; the join is refused as "not a member … yet", never as one who left, and names Alice's `lore member add`, then her `lore sync`; after her sync the join passes.

## What must hold after every step

Alice runs `lore sync`, `lore doctor`, `lore ask` for every fact written so far, and commits and pushes a code change through the hooks. Bob, once he joined, pulls the code, syncs, and reads every row that lives in the store.

- `lore sync` exits 0. It may refuse with `E_SYNC_DATA_IGNORED` only in a repo that is not linked and keeps its own files in an ignored `.lore/data`, and then every file it names exists.
- `lore doctor` never says broken, in a linked repo never warns about ignored lore data, and never finds rows of the repo in the store's root (`linked_rows_in_store_root`, devco:D-1090).
- Every row written is readable (`lore show --id`) from the place lore says it lives (`store`: `repo`, or exactly the linked folder `acme/demo-app` once it was written there or moved, never the root of the store `lore store init --name acme` attached), and once a sync passed, every store row is on the store remote.
- `lore ask` finds each fact's memory.
- The code commit and push go through the hooks.

## Which orders run

Every named order below, plus a sample of the orders the generator makes from four step sets (an inited repo, the same with a teammate who joins early, a 0.1.17 repo, a repo linked from the start), keeping only orders where each step comes when it can. The sample is drawn with a seed (today's date by default, so each day's gate tries other orders); the run logs the seed, and a failure prints its order and the one line that replays it: `LORE_LIFECYCLE_ORDER=<steps> go test -tags 'stories journeys' -run '^TestStoryLCLifecycle$' ./tests/stories`. `LORE_LIFECYCLE_SEED`, `LORE_LIFECYCLE_SAMPLE` and `LORE_LIFECYCLE_ALL=1` pick other orders (docs/DEVELOPMENT.md).

- `r271-ignored-init-rows-link-move`: `ignore,init,rows,link,move,sync` (#271 as the owner asked it).
- `r271-reporter-script`: `init,rows,sync,link,move,ignore,sync` (the reporter's script from the reopened #271).
- `r271-old-format-moved`: `old,migrate,link,move,ignore,sync` (#271 with a 0.1.17 project's `entity_tags` links).
- `r271-linked-from-start`: `ignore,link,rows,sync` (#271's first report).
- `r272-join-before-add-sent`: `init,link,rows,join-early,rows2` (#272).
- `h352-linked-no-init-commit-link`: `link,rows,sync,rows2` (devco:D-1089: linked by its remote with no `lore init`, `.lore/` holding only the `stores.yaml` that `lore store init` wrote; lore 0.1.91 fails its `lore link add` with `E_NOT_FOUND` "this repository has no lore project").
- `d1087-admin-reads-team-store`: `init,link,rows,join,teamstore,promote,demote,sync` (devco:D-1087: an org admin reads a store kept to a team they are not on; a member made admin reads it after his sync; demoted, his next sync says once that it is no longer read, naming the admin to ask and `lore team member add --handle @secret --members <his email> --yes`).
- `h354-link-init-teammate-rows` and `h354-link-teammate-init-rows`: `link,init,ignore,sync,join-early,rows,rows2` and `link,ignore,join-early,init,rows,rows2,sync` (devco:D-1091: `lore init` after the link gives the repo a project row of its own; its rows go to the linked folder under the folder's project, and `lore tag attach` must find the tag `lore tag add` just wrote there; a plain `lore doctor` on the way writes no project row).
- `r349-teammate-ignored-init-link`: `init,link,ignore,rows,join,rows2` (H-349, devco:D-1086: a teammate's clone of a linked repo that keeps `/.lore/` out of git; dev before that fix fails it).
- `h353-store-init-then-link-rows`: `init,link,rows,rows2,sync` (devco:D-1090: the `link` step runs `lore store init --name acme` in the repo before the link, so its stores.yaml attaches `acme` at the store root; every add with no `--to` must land in `acme/demo-app`).
- `h355-linked-no-init-settings` and `h355-init-link-settings`: `link,settings,sync` and `init,link,settings,rows,sync` (devco:D-1090, owner decision 17: the `settings` step writes a resource kind, a field, a resource, a metadata key, a variable, a secret rule and a policy with no `--to` and reads each back; in a linked repo none may land in the code repo's `.lore/data`, with no lore data of its own or after `lore init`, where lore 0.1.91 wrote them all).
- `h360-own-repo-lands-through-pr`: `init,rows,sync,landpr,rows2,sync` (devco:D-1096, owner decision 20: the `landpr` step finishes a task in the unlinked own repo and syncs; on the shared remote the landing goes to branch `lore/land` for a pull request and `main` does not move, where lore 0.1.92 pushed `lore: land N rows` straight onto it).
- `h362-layer-rewrite-resign`: `init,link,rows,sync,branch,rewrite,resign,sync` (devco:D-1098: lore 0.1.93's clean-up moved the open layer to `refs/lore-archive/refs-epoch-0/` as "1 trashed layer(s) older than the cut" and its memory was gone from the branch; today's lore re-makes it).
- `h364-old-migrate-link-join-move-rows`: `old,sync,migrate,link,join,move,rows,ignore` and its narrow form `h364-old-migrate-link-move-rows`: `old,migrate,link,move,rows` (devco:D-1100, drawn by seed 20261216: the move left the 0.1.17 tag in the repo, which kept the repo on its own project, so `lore tag attach` missed the tag `lore tag add` had just written in the folder; the `move` step of a 0.1.17 repo now also checks doctor names no notes left and no `lore move --id tag_…`, and that the old tag attaches to another moved task).
- `h366-dead-attach-migrate`: `old,deadattach,migrate,sync,dropattach,rows,sync` (devco:D-1101: lore 0.1.93's `lore migrate run` and `lore fix --all --migrate` died with E_NOT_A_STORE "attach: store shared could not be opened" and every doctor check could not run; today the store is left out with a notice and a doctor warning naming the steps, and the rest migrates).
- `h382-migrated-linked-moved-olddb-fixall`: `old,migrate,link,move,olddb,fixall` and `h382-init-link-rows-olddb-fixall-strays`: `init,link,rows,sync,olddb,fixall,strays,fixall` (devco:D-1120: lore 0.1.98's `lore fix --all --migrate` brought the project row and three task lists from the old `lore.db` into the linked repo's `.lore/data` once nothing else was there; today nothing is imported, and doctor repairs the copies 0.1.98 left).
- `h425-ignored-tool-file`: `init,toolfiles,rows,link,sync,join,rows2,sync` (devco:D-1164, bug hunt H-425: lore 0.1.102 rendered Alice's committed `.lore/LORE.md` for codex because of her ignored `AGENTS.md`, and Bob's render of the same commit for gemini_cli with lore's pointer added to the tracked `GEMINI.md`; the two flipped the committed files on every render).

lore 0.1.89 fails the first five; lore 0.1.90 passes `r271-linked-from-start` and `r272-join-before-add-sent` and fails the three reopened #271 shapes; today's lore passes every one. With the exact-folder check (devco:D-1090), a build without the default-target fix of devco:D-1086 fails `h353-store-init-then-link-rows`: its rows land in the root of store `acme`, and `lore doctor` names them (`linked_rows_in_store_root`).

## Findings it recorded

It found two bugs, run as `journeys.Pending` checks until their fixes landed; both are hard checks now:

- `lifecycle-tag-add-default` (devco:D-1085): in a linked repo `lore tag add` with no `--to` wrote the repo, while every other add writes the linked folder.
- `lifecycle-teammate-ignored-link` (devco:D-1086): Bob's clone of a linked repo that keeps `/.lore/` out of git (no `.lore/data/_meta.json`) could not read the linked folder; it now finds the link by the repo's remote (TestStoryLinkedTeammateCloneIgnoredLore covers it on its own).
