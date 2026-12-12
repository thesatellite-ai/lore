# Story R271: a linked repo that keeps .lore/ out of git still syncs (issue #271)

Test: `TestStoryR271LinkedRepoIgnoredLore` (tests/stories/R271_linked_ignored_lore_test.go). Regressions: devco:D-1081, devco:D-1083.

Alice's code repo `demo-app` is linked to the folder `acme/demo-app` of her org's store as its default (`lore org link --own --default`), so every row it writes goes to the store, and its `.gitignore` excludes `/.lore/`. Whatever is left in that ignored `.lore/` (the `_meta.json` that `lore init` wrote before the link, lore's bookkeeping rows, 0.1.17 `entity_tags` links of rows that moved), `lore sync` exchanges the store and the rows reach her teammates.

lore 0.1.89 refused every such sync with `E_SYNC_DATA_IGNORED`, naming probe files that did not exist. lore 0.1.90 fixed the empty `.lore/` but still refused when `.lore/data` held files from before the link, and the rows moved there with `lore row move --from repo` never reached the store remote.

Each variant starts from nothing (a fresh HOME, a bare repo as the store's remote, the real binary) and ends the same way: the commit hook takes the commit that ignores `.lore/`, `lore sync` exits 0, every row is on the store remote, and `lore doctor` warns about no ignored lore data.

- ignored-init-tagged-rows-moved: `/.lore/` is ignored from the start, `lore init` runs before the link, two tagged tasks are written into the repo (with the `entity_tags` links a migrated repo keeps), the repo is linked and every row moved. The move takes the moved tasks' links with it and says the repo keeps no rows of its own.
- init-files-only: `lore init`, then the link; `.lore/data` holds only what init wrote.
- leftover-entity-tags-only: 92 `entity_tags` links an older move left; they stay on disk and block nothing.
- reporter-script: the script from the reopened issue, step for step (rows committed in the repo first, then link, move, ignore).
- owner-real-shape: the real repo's shape after the move: `_meta.json`, 5 actors, 92 `entity_tags` links of moved rows, a project and a tag.
