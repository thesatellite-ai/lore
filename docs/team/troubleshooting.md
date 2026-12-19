# Troubleshooting

**In short:** each section below starts with an error message you may see. It says what causes it in plain words and gives the fix. The questions people ask most are at the end.

Every example output below is real: it was produced on purpose by `tests/team/docs/run-examples.sh errors`. A few sections have no example; their text is checked against the code instead.

First steps for anything odd:

- `lore whoami` (add `--explain`): which org, which identity, which store, and why.
- `lore explain --id <id>`: every copy of a row, which one won, and its landing decision.
- `lore doctor`: hooks, fetch settings, live rows waiting, clock skew (a warning `clock_skew` names a store whose newest commit is stamped more than 5 minutes ahead of this machine's clock, and who made it), commits an older lore signed as an agent (`agent_commits` names each lore ref whose commits carry "<person> via <tool>", an `@lore.invalid` address or a `Lore-Agent:` trailer, and how many, counting a commit once however many refs reach it; a store's warning names its first five refs and how many more, all read in one pass over the history: in a store clone the admin of the store's org, or you for your own store, gets a warning and `lore store compact --store <store> --agent-commits --dry-run`; a member of the org gets a note, "an admin of <org> can clean this up; nothing for you to do", which does not degrade doctor (as does `author_actor` for another person's writer whose actor row no history on this machine holds); in a code repo's `refs/lore` the warning prints the `git filter-repo` and `git push --force` commands that rewrite them as you; `lore doctor --all` reads every store clone on the machine, also outside any repo, and names an org's store by its url in the fix), stores.
- `lore store doctor`: every store this repo and machine use (`.lore/stores.yaml`, the org's stores, your personal store `me`): reachable, unpushed commits and how old the oldest is, a refused push, the clone folders; then every v0.1.17 org store (`orgs[].stores` in `~/.lore/config.yaml`). It prints every store, each marked ✓ (ok), ⚠ (a `warn:` line under it) or ✗ (a `fail:` line under it), then a `summary:` line counting them; it exits non-zero only when a store fails, after printing all of them (`--json` carries the same `summary` and the failure in `error`). A branch in a store clone that the store does not hold (a backup someone made there) is a warning naming the branch and the `git -C <clone> push origin <branch>` and `git -C <clone> branch -D <branch>` commands, never a failure. `lore sync status` prints one line per store: ahead and behind its remote, and the last push. When two people edited the same row, the conflict is listed once, under `refused pushes`, for the store folder that holds the row; the store's other folders are listed under `held pushes` as `held: waiting on <folder>'s conflict (<row>)`, because one clone pushes every folder of a store at once. Settle that one row and run `lore sync`; every folder's commits go out together. These lines, `lore sync conflicts` and `lore explain` name a store folder by its own name, with this repo's name for it beside it when they differ (`store acme/web`), as `lore sync` does; a refusal seen in the store's own folder and settled in a code repo (or the other way round) is cleared wherever the push lands.
- `--trace` on any command (or `LORE_TRACE=1`): every git command lore runs for live rows, with timing; a fetch, push or ls-remote to a store also names the host it reached (`remote git@github-work` when a setup with a host alias owns the store), so a call that went out as the wrong account shows. In a slow commit hook, `LORE_TRACE=1 git commit …` also prints one `trace: leak index: …` line: `kept`, `updated, N changed row files read`, or `full build (<why>), N row files read from M store clones`; and one `trace: secret rules: …` line: `kept`, or `read from the open stores (<why>), <time>` (the time of opening the stores with it). A store file a full build never reads (a folder's `_purged.json`, a README or `.gitignore` at the store's top, lore's CI workflow) keeps both; the store's marker, the org file, a file lore does not know and the `_meta.json` of a folder the index reads build them again, and the `<why>` names the kind of file. The commit hooks and `lore sync` never bring lore's row caches up to date, so the first command after them that reads one (`lore render`, `lore task list`, `lore search`) does, and prints `trace: cache refresh: N stores brought up to date, <time>`.

For example, the fetch a `lore sync` makes (the time is shown as `<time>` here):

<!-- example: live-repair#trace -->
```console
# alice, in billing
$ lore sync --trace 2>&1 | grep -e '^trace: git fetch' -e '^trace: git push' -e '^·'
trace: git fetch --quiet --no-tags --no-write-fetch-head --refmap= --prune -- origin +refs/lore/*:refs/lore-remote/origin/* +refs/heads/main:refs/remotes/origin/main (<time>, ok, remote github.com)
trace: git push --porcelain --no-verify -- origin 05513aa29b78:refs/lore/live (<time>, ok, remote github.com)
· already in sync
```
<!-- /example -->

## A teammate's task or `@handle` does not show up

Lore fetches once per command; a read reuses that fetch for 5 minutes, a write for 60 seconds (`live.fetch_ttl: 5m`). `lore sync` always fetches, and it also refreshes the store link index, so a link a teammate just made shows up in `lore whoami` after it. So a row a teammate wrote seconds ago may not be in your view yet. Also, `--assign @alice` fails with `E_NOT_FOUND: no person or team with handle @alice` until Alice (an agency developer) has registered and you have fetched since. Run `lore sync`, which always fetches:

<!-- example: small-team#assign-across-branches only=2,3 -->
```console
# bob, in billing
$ lore sync && git switch -q -c feat/payments
lore live: pushed waiting live writes commit dfd8dc8 to origin refs/lore/live
lore live: 1 row(s) left live (main holds them)

# alice, in billing
$ git switch -q -c feat/login && lore task list --mine
(no tasks)
```
<!-- /example -->

## `E_CONFIG_INVALID`

Every command refuses to run while `~/.lore/config.yaml` is broken. `lore config check` lists every problem and where it is:

<!-- example: errors#config-invalid -->
```console
# alice, in ~
$ lore config check
ERROR: [E_CONFIG_INVALID] ~/.lore/config.yaml is not valid: orgs[0] "agency": stores[0].branch "release/2026": a store branch may not contain "/" (refs/lore/live/<branch> must never clash with another branch)
  hint: fix the problems listed; nothing else in lore reads an invalid config
(exit 20)

# alice, in website
$ lore whoami
ERROR: [E_CONFIG_INVALID] ~/.lore/config.yaml is not valid: orgs[0] "agency": stores[0].branch "release/2026": a store branch may not contain "/" (refs/lore/live/<branch> must never clash with another branch)
  hint: run `lore config check` for every problem with its location
(exit 20)
```
<!-- /example -->

Fix the listed key (here: a store branch may not contain `/`) and run `lore config check` again.

The same check refuses an org name, a store's project folder name or a personal-store folder name that Windows cannot check out: a device name in any case, with or without an extension (`con`, `prn`, `aux`, `nul`, `com1` to `com9`, `lpt1` to `lpt9`, so `NUL.txt` too), or a name ending in `.` (Windows drops the dot, so `web.` and `web` would be one folder). It is refused on every system, because a store is shared and one teammate's folder would break every Windows clone of it. Pick another name. A folder of such a name that already exists in a store stays readable where it is. Names that differ only in upper and lower case (`App` and `app`) are not refused; avoid them yourself, because Windows and macOS see them as one folder.

## `E_NOT_A_STORE`

A **store** is a separate private repo that holds only lore notes, like a locked filing cabinet next to the code. A repo listed under `stores:` is not a lore store: it has no `lore-store.yaml`, or it holds code. Lore refuses to clone or write to it:

<!-- example: errors#not-a-store -->
```console
# alice, in website
$ lore whoami
ERROR: [E_NOT_A_STORE] github.com/client2/docs (branch main) is listed under stores: but is not a lore store (no lore-store.yaml; it holds non-lore files: AGENTS.md, package.json, src/index.ts)
  hint: point stores: at a repo made with `lore store init --name <name> --url <url>`, or remove the entry from ~/.lore/config.yaml
(exit 19)

# alice, in ~
$ lore store doctor
stores this repo and machine use:
  none (no .lore/stores.yaml entry, no org store, no personal store)
clones of the org stores in ~/.lore/config.yaml (orgs[].stores):
✗ git@github.com:client2/docs  (entries agency; branches main)
    fail: [E_NOT_A_STORE] github.com/client2/docs (branch main) is listed under stores: but is not a lore store (no lore-store.yaml; it holds non-lore files: AGENTS.md, package.json, src/index.ts)
⚠ git@github.com:agency/notes  (entries agency; branches main)
    warn: unpushed work: refs/heads/main (3 commit(s) the store does not have yet: `lore store push` or `lore sync` sends them; only under push auto does the next write that reaches the store send them too)
summary: 2 store(s) checked: 0 ok, 1 warn, 1 fail
ERROR: [E_INVALID_INPUT] 1 store(s) need attention: git@github.com:client2/docs: [E_NOT_A_STORE] github.com/client2/docs (branch main) is listed under stores: but is not a lore store (no lore-store.yaml; it holds non-lore files: AGENTS.md, package.json, src/index.ts)
  hint: fix each fail line above, then run `lore store doctor` again
(exit 20)
```
<!-- /example -->

Fix: remove the code repo from `stores:`. To make a store, create a new, empty repo and run `lore store init --name <name> --url <url>` on it. A code repo can never be a store.

A repo that has `lore-store.yaml` at its top is never refused this way: files lore does not own that someone pushed into it are skipped, and `lore sync` names them with the commit that added them ([What lore takes from a store](identity-and-stores.md#what-lore-takes-from-a-store-and-from-whom)).

## `E_ORG_AMBIGUOUS`

An **org** is one company setup in your config: its stores, its people and the repos it owns. Here two org entries match the repo at the same rule, so lore will not pick one:

<!-- example: errors#org-ambiguous -->
```console
# alice, in blog
$ lore whoami
org        refused  (the patterns of 2 org entries match this repo (agency, client3) (candidates: agency, client3))
identity   (not resolved: the org is refused above)
machine    mch_98c3dece
agent      none  (no coding agent detected)
project    prj_7a67…9504
remotes    github.com/client/blog
links      known  0 link(s) for this repo (stores of 2 entries scanned)
personal   me -> ~/.lore/personal
ERROR: [E_ORG_AMBIGUOUS] the patterns of 2 org entries match this repo (agency, client3) (candidates: agency, client3)
  hint: choose one with `lore org use --entry <entry>` (or LORE_ORG=<entry> for one command, e.g. `lore init` before the project has an id), or narrow the own:/repos: patterns
(exit 17)
$ lore memory add --body 'the site deploys from the release branch'
ERROR: [E_ORG_AMBIGUOUS] the patterns of 2 org entries match this repo (agency, client3) (candidates: agency, client3)
  hint: choose one with `lore org use --entry <entry>` (or LORE_ORG=<entry> for one command, e.g. `lore init` before the project has an id), or narrow the own:/repos: patterns
(exit 17)
```
<!-- /example -->

Fix, any one of:

- `lore org use --entry <entry>` for this repo on this machine.
- `LORE_ORG=<entry>` for one command.
- Narrow the `own:` / `repos:` patterns so only one entry matches.

A related error, `E_ORG_DISAGREES`, means `LORE_ORG` or `lore org use` names a different org than the store link of this repo. Org-scoped writes are then refused unless you pass `--force-org`.

## `E_LINK_UNKNOWN`

A **link** tells lore that a store folder holds the agency's private notes for this client repo. In a repo that matches a client pattern, lore must know whether it is linked before it decides where a row goes. Sometimes the store cannot be read and there is no saved list of links: a new clone, a new machine, or the store is unreachable. Then writes without `--to` are refused:

<!-- example: errors#link-unknown -->
```console
# bob, in website
$ lore memory add --body 'the client wants weekly demos'
ERROR: [E_LINK_UNKNOWN] cannot tell where this write belongs: org store agency, agency/org has no local copy and cannot be reached
  hint: check which account the key logs in as (`ssh -T git@github.com`); a setup with that store's account (`lore setup`) reaches it through the account's host alias or key, or name the target: --to repo or --to <store>
(exit 18)
```
<!-- /example -->

Fix: retry when the store is reachable (check access with `lore store doctor`), or pass `--to repo`, `--to <org>` or `--to me` to choose the target yourself. Reads still work.

## Store branch does not exist

A staging entry (or a typo in `branch:`) names a store branch that does not exist. Lore never creates one by accident:

<!-- example: errors#store-branch-missing -->
```console
# alice, in website
$ LORE_ORG=agency-stag lore org link --org agency-stag --project client --yes
ERROR: [E_INVALID_INPUT] store branch does not exist: github.com/agency/notes has no branch staging
  hint: the store repo has branches but not this one (an empty repo gets its branch with the first link): to start a separate lore on that branch on purpose, run `lore store init --name <name> --url '<url>?branch=<branch>'`; otherwise check the url and the branch the org lists for it with lore store list, and fix lore-org.yaml then lore org refresh --org <org>
(exit 20)
```
<!-- /example -->

Fix: if you meant it, create the branch once with `lore store init --name <name> --url '<url>?branch=<branch>'` (or attach an existing one with `lore store add --name <name> --url <url> --branch <branch>`); otherwise fix `branch:` in the config.

## `E_OFFLINE` on a claim, heartbeat or done

A **claim** is an agent putting its name on a task, like writing your name on a whiteboard job. A **heartbeat** says "still working" so the claim does not run out. These coordination writes need the remote to confirm them. They are never queued:

<!-- example: errors#offline-claim only=1 -->
```console
# alice, in website
$ lore task claim --id tsk_2ad3…f891 --push
ERROR: [E_OFFLINE] could not confirm the coordination write (remote unreachable): git fetch: '/srv/git/github.com/agency/notes' does not appear to be a git repository
  hint: coordination writes (claims, releases, holds) must reach the remote so two people never hold the same work, and are never queued; run the command again once the remote is reachable (`lore whoami` shows the store's status)
(exit 15)
```
<!-- /example -->

`lore actor register` answers `E_OFFLINE` the same way when the org's store cannot be reached: it needs the latest roster (someone who left is refused) and never decides on the local copy.

Fix: reconnect and run the command again. A fetch or push that fails while the remote still answers (it lost a race with a teammate's write) is not reported this way: lore checks with an `ls-remote`, fetches again and decides again, and only three such failures in a row end in `E_OFFLINE`, naming git's own line instead of "remote unreachable". Ordinary writes behave differently:

- A memory or task written while the store is unreachable is committed in the local clone and pushed by a later command ("1 file(s) offline: committed in the local clone, pushed by the next command").
- Live writes in a code repo wait as "(live, not pushed yet: N waiting)".
- On a network that times out (a train, captive Wi-Fi), lore tries the remote once per command, never twice, and a try that fails is remembered (`.git/lore/fetch-failed`): until `live.fetch_ttl` has passed (5 minutes by default), later reads and writes make no network call at all and run at local speed. A read still names the local commits that wait to be pushed, and a write to a store that pushes only on `lore sync` (the default) still says it was committed locally. `lore sync` always tries the remote, so run it when you are back online to send what waits at once.
- A search that reads a store whose remote does not answer (its fetch failed, or lore backs off after a failure a moment ago) uses this machine's copy and says so: `lore search`, `lore ask`, every `lore <kind> search` and `lore context` end with `notes: unreachable, results from the copy of 2026-11-20 16:20 UTC` (then `lore store doctor` says why) (an empty answer puts the line right under its `searched:` line), `--json` lists the store in the top-level `unreachable` list (`store`, `copy_of`), and `lore doctor` names the date of the copy beside the store it could not reach. The line goes once a fetch reaches the store again (`lore sync`).
- In a repo with no lore data that is linked to its org folder by its remote, offline for longer than `link_index.max_age` (1h), the link cannot be decided, so the folder is not read. Every search, ask and context there, and `lore doctor`, name it: `acme/web: link unknown (offline since 2026-11-20 16:20 UTC, link index older than 1h); not searched`, then the way back (reconnect, then run `lore sync`) (`--json`: `link_unknown`). Once the store answers, `lore sync` reads the link again and the line goes.

`E_CONTENDED` (exit 11) on the same commands is different: the remote answered every time, but another writer got in first on every retry. Nothing was written; wait a few seconds and run the command again.

## `E_LOST_CLAIM`, `E_CANCELLED`, `E_REASSIGNED`

Your claim on a task is gone. Either the lease (the time a claim lasts without a heartbeat) ran out and another agent took the task over, or a person revoked, cancelled or reassigned it. The message says who holds it now. Stop working on that task; see [Agents](agents.md#fail-closed-errors-and-what-to-do).

Before you see `E_LOST_CLAIM`, lore has already checked it is not stale. Lore reuses a fetch for `live.fetch_ttl` (5 minutes by default), so the run may not have fetched. When a coordination command (claim, heartbeat, merged, note, release, revoke, reassign, gate request, gate approve) gets `E_LOST_CLAIM` in such a run, lore fetches once, takes in the teammates' changes and runs the command again. The answer then comes from the remote's task row: `E_CANCELLED` after a person's cancel, `E_REASSIGNED` after a reassign, `E_LOST_CLAIM` again after a revoke (with the revoke's detail). The retry is safe because a refused command wrote nothing.

## `E_NOT_FOUND` on a task id a teammate just added

A task a teammate added after your clone's last fetch is not missing for long. When a command on one task or gate id (claim, heartbeat, merged, note, release, revoke, reassign, gate request and approve, `task show`, `task done`, `task cancel`, checklist, time and recur commands, and every other task or gate command whose first argument is the id) answers `E_NOT_FOUND` in a run that did not fetch, lore fetches once, takes in the teammates' changes and runs the command again. It happens only on that failure path and only once, and never after the command has written anything (the id is looked up before any write). A well-formed id that no row has stays `E_NOT_FOUND` (exit 27) after that one fetch: check the id, or run `lore sync`.

`E_REFUSED` (exit 23) on a claim, cancel, reassign, revoke or done is not about the network: a fixed rule or the task's state says no. An agent with no person behind it (an agent actor whose roster row names no owner) tried a human override (cancelling, reassigning or revoking, or finishing someone else's claim; the `--json` error has `"needs_person": true`; give it an owner with `lore agent start --label <l> --owner @<person>`, or a person runs it; a person's own coding agent acts for them and passes), the WIP limit is reached, the task is poisoned (its claim ran out too many times, so it needs a person), or it is no longer open. Retrying will not help: hand it to a person, or pick other work.

## A row I just wrote is gone on my feature branch

A write printed `lore live: landed on main; this checkout is on <branch>, so those rows show here after you merge main`. The row landed on `main` and left live. Lore reads landed rows from `origin/main` only while the checkout is on the default branch, so on `<branch>` the row shows again once you merge main (`git merge origin/main`). See [How it works › Landing](how-it-works.md#landing).

## `lore sync` keeps my commits and names a roster change I did not make

`lore sync` says `adds a person … to the roster and <you> is not an admin; N local commit(s) kept on this machine, not pushed`, and you added nobody. lore 0.1.80 and earlier could fold a merge of the remote into one of your commits when your clone was behind and a branch kept its own notes, so that commit holds your rows and rows other people pushed. The line then says the commit holds files that came from the store's remote and names the fix: run `lore sync --repair`. It makes your local commits again with only your own rows (nothing of yours is dropped; what it takes out is on the remote already), keeps the old history in the backup ref `refs/lore/backup/repair-<commit>` of the store clone, then merges and pushes as usual. Do not revert the commit: that would drop your own rows. On a clone with nothing to repair it prints `nothing to repair` and syncs as always.

## Notes show an `act_…` id where the writer's name should be

Every row names the actor that wrote it, and that actor's row lives in the store (for a coding agent's session it reads `<person> via <tool>`). When the notes are in the store and the actor row is not, everyone sees the bare id. This happens when a clone of the store was rebuilt by hand (a `git reset` to the remote and a cherry-pick of only the note commits leaves out the commit that registered the actor) and pushed with lore 0.1.80 or earlier, or when rows an agent (or an older identity of yours) wrote were moved into the store with `lore move` by lore 0.1.93 or earlier, which took only the mover's own actor row. A move now takes each writer's actor row with the rows, from the store that holds it, when it is yours to add (a store of no org, an admin of the org, or your own identities and their agents). A member who moves another person's rows into an org's store does not add that person's actor row (only they or an admin of the org may): the member's `lore doctor` shows it as a note with nothing to do, and the admin's shows the warning with `lore doctor --fix`, which copies the row from the store the rows came from. A move also writes your own actor row into each store it takes rows from, since the deletion records it leaves there name you; lore 0.1.94 and earlier did not, so a store you had never written to (an org's second store) named you by id until `lore doctor --fix` on a machine that reads both stores copied your row. `lore doctor` names it: `author_actor: store <store>: N row(s) name act_… as their writer and the store holds no actor row for it`, with the fix. Doctor keeps what it counted per store clone in the lore home (`cache/writerscan/`), so a later run reads only the rows changed since, however big the store. On the machine of the person the actor belongs to, run `lore doctor --fix`, then `lore sync`: the row is committed again from that clone's history. When another store the repo reads still holds the row (the repo or store the rows were moved from), the fix line says so and `lore doctor --fix` copies it, in any clone where it is yours to add. When that clone no longer has the row either, register the actor again under the same label (`lore agent start --label <label> --yes` for an agent started with a label; an agent lore detects by its tool registers itself at its next write to the store), then `lore sync`. Since 0.1.81 `lore sync` does this itself before it pushes: it says `sent the actor row of act_… with your rows`. When the clone holds no trace of the row, notes a person or an agent wrote (notes, rules, decisions, tasks, a batch apply, a promote, a branch landing) are not sent: the sync says `N row(s) to send name act_… as their writer …; M local commit(s) kept on this machine, not pushed. To send them: …` with the same fix, and the next `lore sync` after it sends everything. Rows a system write brought in (`lore migrate run` and the layout commits it makes, `lore store adopt`, a `lore move` of another person's rows, and the project and machine rows of a roster registration) keep writers nobody on this machine can register, so they go out and the sync only names the writer (`N row(s) sent name act_… …`); `lore doctor` lists them. A row whose writer is `unknown` (lore's reserved actor, which `lore migrate run` writes for a lore 0.1.17 row that recorded no writer) never holds a push and is never listed: no store has an actor row for it, and every reader shows it as `unknown`.

## `E_LEAK_BLOCKED`

A **leak** is internal or personal content reaching something the client can read. A commit, a live write to a client repo or a pull request text contains internal content: a row id of another project, a pointer to an internal row, or a run of 8 or more words that also appears in an internal or personal note (a text finding says so: `matches internal note mem_… (12 words in a row; the check blocks a verbatim copy of 8 or more words)`, so a shorter copy that passed is below the line, not missed; `--explain` adds the rule and the note's store, named once). The message names the file and line, the matching note, and the two ways out:

<!-- example: agency#leak-blocked only=2 -->
```console
# alice, in website
$ git commit -m 'add notes'
ERROR: [E_LEAK_BLOCKED] blocked, this commit would share internal content with the client repo:
  commit src/notes.ts:1                    matches internal note mem_c0f3…b5b8 (10 words in a row; the check blocks a verbatim copy of 8 or more words)
  hint: Remove the internal text from src/notes.ts; if that passage is approved public text the note quotes: lore leaks allow --note mem_c0f3…b5b8 --file src/notes.ts --match-hash 1314822779 --reason "<why it is public>"; if every passage listed is public text: lore leaks allow --from-refusal --reason "<why it is public>"
(exit 1)
```
<!-- /example -->

- The text should not be there: remove it, or `lore move --id <id> --to <org>` if a note was filed in the wrong place.
- When the leaking file is a lore row of this repo (a rule, memory or task file), the hint names that row: `lore move --id <row> --to <org>` to keep it internal, or `lore <kind> delete <row> --confirm` to remove it.
- When a `lore <kind> add --to repo` is refused, the hint says "Nothing written": nothing was saved; write it with `--to <org>` instead.
- It really should be shared with the client: `lore move --id <id> --to repo` (it keeps the id; see [Sharing an internal note](use-cases/sharing-a-note.md)).
- The passage is public text the note quotes on purpose (approved product wording, a release note, an error message): run the `lore leaks allow` line the refusal prints, with a reason, or `lore leaks allow --from-refusal --reason "<why it is public>"` for every passage the refusal listed at once (see [Allowing public text a note quotes](how-it-works.md#allowing-public-text-a-note-quotes)). An allow keeps covering its passage after a re-render or a small edit of the shipped text.
- The file names a row id on purpose (`names a row of store me`, a provenance line such as `source_row: prm_…`): run the `lore leaks allow --note <id> --file <path> --match-hash <n>` line the refusal prints, with a reason, or `lore leaks allow --note <id> --phrase <id> --file <path> --reason "<why>"`; it covers that id in that file only.
- `lore check leaks --explain` shows the rule and the matched words.
- A commit's own message never matches its commit link (`cml_…`): the text rule does not read the message `lore link add` copied from git, so a rebase or `git commit --amend` after linking pushes as before.
- When the file is a team profile row (`actor_contacts`, `actor_periods`, `project_members`, `roles` or `contact_types` under `.lore/data/`) or an actor file with a profile field, the message says "team profile rows live only in the org store; remove the file". Remove the file from the commit: those rows belong only in the org's store (see [Team profiles](profiles.md#client-repos)).

The same check runs again at push (the `pre-push` hook), on every commit the push would send; there the fix is to rewrite the commits that carry the text (`git commit --amend`, or `git rebase`). Never bypass either check with `git commit --no-verify` or `git push --no-verify` in a client repo: they skip every local check, and only `lore check leaks --ci` in the client's CI (secrets and ids, not sentences) is left. If something already reached the client, follow [Cleaning up after a leak](use-cases/leak-cleanup.md).

## `E_META_STORE_UNREADABLE`

In a client repo, a write that carries metadata (`--meta` on an add or edit, `lore meta set`, `lore meta unset`) is refused while an org store has no local copy and cannot be reached. Lore has to check the metadata against the store's own keys, so an internal key never ends up in the client repo, and with the store unreadable it cannot. Nothing is written. Go online once (or run `lore sync`) so the store is kept locally, then write again. The same write without metadata answers `E_LEAK_BLOCKED` ("cannot check") for the same reason.

## "live, not pushed yet": the host refuses `refs/lore/*`

Lore shares live rows through a hidden list on the remote that is not a branch (git calls it a ref): `refs/lore/live`. Some git hosts or server hooks accept only branches and tags. Live rows then stay on your machine, and `lore doctor` says why:

<!-- example: errors#refs-refused-by-the-host -->
```console
# bob, in portal
$ lore task add --title 'set up the portal CI'
lore: wrote task_lists/tlt_54fe…28f2 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/portal/.lore/data/task_lists/tlt_54fe…28f2.json is unchanged)
lore: wrote tasks/tsk_05e9…4603 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/portal/.lore/data/tasks/tsk_05e9…4603.json is unchanged)
✓ tsk_05e9…4603 — set up the portal CI [medium]
  created tasklist tlt_54fe…28f2 "default" for tasks added without --tasklist
lore live: (live, kept here: `lore sync` or your next `git push` sends live writes; `lore config set --key live.autopush --value true` sends each write at once)
$ lore live diff
local     86dbae476bd6
tracking  (none)
seen      (none)
pending   2 write(s) not confirmed by the remote
  _root/task_lists/tlt_54fe…28f2.json
  _root/tasks/tsk_05e9…4603.json
$ lore doctor 2>&1 | grep -i -E 'live|refs/lore|push' || true
  - live: tracking refspec installed, not forced into refs/lore/*
  - live: last fetch 15s ago
  - live: 2 live write(s) not pushed yet
  - live: 2 row(s) exist only in live (forks, ZIP downloads and shallow clones do not carry refs/lore/*; open rows reach main at live.max_age)
  - live: live ref: 1 commit(s) since the last compaction (epoch 1; automatic past 1000)
  - live: post-commit and pre-push hook blocks installed
```
<!-- /example -->

`lore sync` says it in one line, with the host's own words: `live: 2 write(s) not pushed: the remote refused refs/lore/live ([remote rejected] (pre-receive hook declined)); kept here; allow pushes to refs/lore/* on origin (…), then run lore sync`. A command tries the push once: a refused or unanswered push is not sent again before the command ends.

Fix: allow `refs/lore/*` on the host (or in its pre-receive hook). Until then, live rows only reach teammates when they land on `main`. `lore land --all` lands them now. Setting `live.autopush: false` (the default) stops the retries after each write.

## A URL shows `<redacted>`

<!-- ds:block id=team-ci-markers-ec4tqnjs -->
lore prints store URLs, org folders and local paths as they are, on a terminal, in a script, in CI (`CI`, `GITHUB_ACTIONS`, `GITLAB_CI`, `BUILDKITE`, `CIRCLECI`, `JENKINS_URL`, `TF_BUILD`, `BITBUCKET_BUILD_NUMBER`) and in an agent's tool call alike: a store's address is not a secret. Only a credential inside a URL is replaced, and only that part: `https://user:<redacted>@host/org/x.git` for a password, `https://<redacted>@host/org/x.git` for a token used as the user name, `?access_token=<redacted>` for a token in the query. If you see `<redacted>` in a URL, the URL in your config holds a credential: remove it and use your git credential helper. The same `whoami` output, run without a terminal:

<!-- example: agency#link only=7 -->
```console
# alice, in website
$ lore whoami
org        agency  (matched by: link in github.com/agency/notes client/, project id + remote)
identity   Alice Doe <human:alice@agency.example>   act_2ad3…f891  @alice  (from: org entry (config.yaml orgs[agency].identity))
repo       client repo  (guards on)
machine    mch_98c3dece
agent      none  (no coding agent detected)
project    prj_162d…9666
remotes    github.com/client/website
stores     git@github.com:agency/notes on branch main  (org folder agency/org: roster, teams, company rules)
internal   github.com/agency/notes client/
reads      agency/client (this repo's link)
links      known  1 link(s) for this repo (stores of 1 entry scanned)
personal   me -> ~/.lore/personal
```
<!-- /example -->

`--share` is kept for older scripts and changes nothing.

## `E_INVALID_ID`

The id you typed does not have the shape of a lore id (a prefix, `_`, then 32 hex characters, such as `tsk_…`): usually a typo or an id cut short. Lore says so (exit 20) instead of answering "not found", so a script can tell a bad id from a row that is really gone (`E_NOT_FOUND`). From the home folder or any folder that is no repo it is checked before anything else: `lore show --id mem_bogus` says `"mem_bogus" is not a valid lore id … (mem_<32 hex>)` and `lore memory show --id mem_bogus` says `memory: "mem_bogus" is not a memory id (mem_…): a memory id is mem_ and 32 hex digits (mem_<32 hex>)`, never that the folder is not a git work tree. Inside a repo the command answers in its own order, so a command that refuses for another reason first keeps that refusal (`lore actor delete --id <id>` is always `E_REFUSED`, actors are never deleted). Copy the id again from `list` output.

## `E_SYMLINK_DB`: a lore file is a symbolic link

Lore never writes its own files through a symbolic link, because a repository can carry a link that points anywhere on your disk. It refuses (exit 23) when any of these is a link: the local cache (under `~/.lore/cache/`, with its side files), the machine store and local state under `~/.lore`, the store lock `.lore/lock`, and the audit files (`.lore/state/audit-v2.jsonl` and the per-store and batch logs). Delete the link; lore rebuilds the cache from `.lore/data` on the next command. Two related files answer `E_REFUSED` instead: `.lore/LORE.md` may be a link only while it stays inside the repository, and `.gitignore` is never written through a link that leads out of it. A folder above these files that is a link (your own layout, such as a repo under a linked `~/work`) is fine.

## Team profile errors

The sections below are about [team profiles](profiles.md), which are in development for lore 0.1.18 and not released yet; their text follows the design, and none has an example produced by the script yet.

### `E_CONTACT_TAKEN`

An identity contact can belong to only one person. `lore actor contact add --actor … --identity` answers `E_CONTACT_TAKEN` when that value (after normalising: `Mira.Patel@Gmail.com` and `mira.patel@gmail.com` are the same) is already an identity contact of another person, or when that email already has its own actor on the roster, which happens when someone committed from it before it was added to their profile.

- Run `lore actor show --id email:mira.patel@gmail.com` (or `github:<login>`, …) to see who holds it.
- It is the same person, recorded twice: rerun the add with `--merge`. Lore shows how many rows the other actor has and asks; without a terminal, rerun with `--merge --yes`. The other actor is marked as merged into this one; no row is rewritten.
- It is the wrong person: remove the contact from them with `lore actor contact remove --id <acn_id>`, then add it again.

`lore doctor` reports "identity contacts held by two actors" when two clones each added the same value to different people. Until that is fixed, lore matches neither of them for that value: it never guesses.

### `E_CONTACT_TYPE`

The contact type is unknown or retired, the value fails the type's check (an email without `@`, a phone with fewer than 7 digits, a URL that is not `http` or `https`), or `--identity` was given on a type that is not an identity type (only `email`, `github`, `gitlab` and types added with `--identity` are). Run `lore contact-type list` to see the types; add one with `lore contact-type add --name <name> --kind email|handle|phone|url|text`, or bring a retired one back with `lore contact-type edit --name <name> --unretire`.

### `E_ROLE_UNKNOWN`

A `--role` name on `lore project member add` or `edit` is not in the role list, or is retired. Run `lore role list`; add the role with `lore role add --name <name>`, or bring a retired one back with `lore role edit --name <name> --unretire`. Role names are compared as written, in snake_case.

### `E_STATUS_CHANGE`

The status change is not one `lore actor status` makes, or the person is in the wrong status for the command. The message names the command to use instead:

| You ran | Use instead |
|---|---|
| `lore actor status --actor <a> --to left` or `archived` on an active or on-leave person | `lore actor offboard --actor <a>` (add `--archive` to archive) |
| `lore actor status --actor <a> --to active` on a left or archived person | `lore actor rejoin --actor <a> --type …` |
| `lore actor offboard` on someone who already left ("already left on <date>") | nothing to do; `lore actor status --actor <a> --to archived` to archive |
| `lore actor rejoin` on someone who is active | nothing to do |
| `lore project member add` for a left or archived person | `lore actor rejoin --actor <a>` first |
| `lore actor register` or `lore agent start` by a person who left or was archived (register fetches the org store first, so an offboard pushed a moment ago counts) | ask an admin to run `lore actor rejoin --actor <a> --type …` |

### `E_PERIOD_OVERLAP`

A date would make two company periods overlap, end a period before it starts, or (offboarding) end the current stint before the day it started; a person also has at most one open stint. Run `lore actor period list --actor <actor>` and pick a date after the last stint ended, or fix a mistyped date with `lore actor period edit --period <apd_id>`. When offboarding someone who began before they were added (their stint starts on the add day), the refusal names the fix: `lore actor period edit --period <period> --started-on <day>` (the stint's apd_ id, or the person's @handle while they have one stint), then offboard again; `lore member add --started-on <day>` gives the right start at add time.

### `E_NEEDS_CONFIRM` on offboard, rejoin or `--merge`

`lore actor offboard`, `lore actor rejoin` and `lore actor contact add --merge` show what they will change and ask first. Without a terminal (a script, an agent, CI) they write nothing and answer `E_NEEDS_CONFIRM` with that preview. Show it to the person, then rerun the same command with `--yes`. With `--json`, the preview is in the error's message.

### `E_POLICY_DENIED` naming `agents.may_manage_people`

An agent ran a command that changes profiles, contacts, statuses, stints, memberships, roles or contact types, and a team set the policy flag `agents.may_manage_people` to false. The flag is true by default (an agent acts for its person), so this refusal only comes from a team's choice; `lore policy show --id agents.may_manage_people` names the level that set it. Hand the change to a person, or have a person unset the flag at that level (`lore policy unset --key agents.may_manage_people --to <store>/org`) if agents should manage people. Reading (`show`, `list`) is always allowed. Creating an org or a team is never refused by the flag's default or by a team's value: the new store has no policy yet. The one exception is this machine's own `policies:` map in `~/.lore/config.yaml` (it can only tighten, and every store's writes on the machine obey it): with `agents.may_manage_people: false` there, an agent saving the team step is refused before anything is written (no store commit, no org entry), and the person saves the step instead.

### `E_POLICY_DENIED` naming `agents.person_only`

An agent ran a command a team keeps to people: `agents.person_only` lists it (`lore policy show --id agents.person_only` names the level that set it). The message names the command, the policy row and what lore saw ("this looks like agent:auto/codex/…"). It applies wherever the agent runs: in a repo with a lore project, and from a git repo lore is not set up in or a plain folder too, where the write names its store with `--to`, and on the commands that open an org store by themselves (`lore task next`, `lore task heartbeat` and `lore hold claim|release` on an org store from a folder with no code repo or with `--store <org>`, `lore actor register|deactivate|merge`, `lore sync` and `lore sync status` from the setup). Hand the command to a person, who runs it in a terminal outside the coding tool (see [A person's command refused as the coding tool](#a-persons-command-refused-as-the-coding-tool)); a person who wants agents to run it removes it from the list at that level (`lore policy set --key agents.person_only --value <commands> --to <store>/org --yes`, listing the commands it keeps).

### `E_POLICY_DENIED` naming `agents.no_write`

An agent or a bot (`LORE_ACTOR=plugin:<label>`, `cron:<label>`, `system:<label>`) tried to write into a folder whose own policies keep it out (`agents.no_write` lists `*`, its key or its label). The message names the folder, the policy row and what lore saw ("this looks like agent:auto/codex/…"); nothing was written. Hand the change to a person, who runs the same command in their own terminal. A person who wants agents back in that folder changes the list there: `lore policy unset --key agents.no_write --to <store>/<folder> --yes` (in an org's company folder only an admin can). The agent itself cannot: removing the policy is a write into the same folder.

### A person's command refused as the coding tool

You typed a person-only command (`lore rule approve`, a command `agents.person_only` lists, a write `agents.no_write` keeps agents out of) into a coding tool's own shell, for example its `!` prompt, and lore refused it as the agent. That is on purpose: a command typed there runs with the tool's environment (its markers, no terminal on stdin), so lore cannot tell it from the tool running it. The refusal says so: "this command must be run by a person in a terminal outside <tool> (lore saw <signal>, …); open a separate terminal in the same folder and run:" and then your exact command, for example `lore rule approve --id <id>`, with the signal it saw (for example `CLAUDECODE=1 in the environment` or `CODEX_THREAD_ID set in the environment`) and your exact command. Open a terminal that is not inside the tool, `cd` to the same folder and paste the command; another way out the refusal offers (a policy change by an admin) follows after "; or". An agent named by `LORE_ACTOR` keeps the plain hint: another terminal does not change that variable.

### "has no person behind it"

A coding agent acts for its person: what it changes on the roster (the team step of an admin setup, `lore actor register`, `lore agent start --label`) is made as that person, and the rows record the agent as the writer. lore refuses only an agent with no person behind it: an agent actor (`LORE_ACTOR=agent:<label>`) whose roster row names no owner. Its person runs the command in their own terminal, or registers the agent with an owner: `lore agent start --label <label> --owner @<person>`. A team that wants roster changes left to people sets `agents.may_manage_people` to false (see above).

### `E_REFUSED` "team profiles live in an org store"

The repo has no org, so its roster is the repo's own committed `.lore/data`, and contacts written there would be published with the code. Profile writes are refused there; reads still work. Create an org with `lore org create --org <name>` or join one (see [Identity and stores](identity-and-stores.md)), then run the command again.

## Where a store's clone lives

[Stores as plain folders](../sync/store-clones.md) walks through a clone step by step; this section is the short version.

Each git store has one clone on your machine, a normal git clone you can open and browse: `~/.lore/stores/<owner>/<repo>/` (the host is not in the path; a git repository on this machine, such as `/srv/git/notes.git`, is cloned at `~/.lore/stores/_local/notes/`, and a second one named `notes` at `notes~2`; a clone an earlier build made at the repository's whole path moves there on the next command). Its files are the store's files; `.git/` inside is git's own, and `.git/lore/` holds what lore keeps for itself: the store lock (`lock`), the pending audit journal (`state/`), and the fetch and push stamps. Nothing of lore's sits among the store's files. A store pinned to a branch is its own clone at `<repo>@<branch>/`. Two stores whose paths agree on different hosts get `<repo>/` and `<repo>~2/`; `~/.lore/state/store-clones.json` records the second one. To use a clone you made yourself (`git clone <url> ~/work/notes`), run `lore store use --path ~/work/notes`; `lore store use --default <store>` goes back to lore's own clone and leaves yours alone.

Inside the clone a folder's rows sit right under it: `client/tasks/tsk_….json`, `client/_meta.json` (the folder's id and repo links), `org/lore-org.yaml` (the org's suggested settings), and the store's own rows (its root folder) in `_store/` (`_store/tasks/`, `_store/memories/`, …, `_store/_meta.json`), so every other top-level folder is a project or the org folder. There is no `.lore/data` inside a store; a code repo keeps its own rows in `.lore/data`, apart from its code. A store folder may not be named like a kind of row, nor start with `_` or `.` (`_store` is lore's): `lore store folder add --store <store> --folder tasks` is refused with the list of reserved names. Lore writes a `README.md` into each store once, with its next commit there, explaining the folders and how to edit a row by hand (`lore edit --id <id>`, `lore path --id <id>`); it never writes it again, and `lore doctor` notes a store without one (`store_readme`). You may edit, add, delete or move row files there by hand, or use plain git: the next lore command checks each change, commits the valid ones as you and refuses a broken file with its line and reason ([Editing by hand](../sync/editing-by-hand.md)); `lore doctor` names files there that are not rows and row files still waiting to be committed (`store_files`). A store that is a plain folder (`file://…`) keeps lore's lock and pending journal in `.lore-state/` at its top.

`lore doctor` names a clone only when lore cannot use it as it is (check `store_clone`), with the command that fixes it: a clone whose git data is broken (`rm -rf` the folder after copying out anything you still need; the next command clones again), a first clone that was cut short before its files were checked out (lore finishes it on the next open, or `lore store forget --url <url>`), or your own clone recorded by `lore store use` whose folder is gone (`lore store use --default <url>`). Doctor never deletes a clone folder itself, `--fix` included. A first clone that fails (a host that does not answer, a repository that does not exist, no access) leaves no folder: the command says why, and the next one that needs the store tries again; each repo's run under `lore fix --all` (whose existing clones were fetched once for the whole run) makes the first clone of a store it never cloned itself, and a read that fetches nothing (a CI read) refuses such a store instead of making an empty clone.

## `E_STORE_LOCKED` naming a git lock file (`.git/index.lock`)

git takes a repository's index by creating `.git/index.lock` and renaming it when done. A git that is killed in between (a closed terminal, a machine that went to sleep) leaves the file, and the next git in that clone cannot start. lore handles it on every git call it makes in a store clone or repo: an empty lock that no git holds is removed, with one line saying so (`lore: removed …/.git/index.lock: a git that ended without releasing it left it there …`), and the command goes on. A lock a running git holds is waited on for 5 seconds; after that the command fails with `E_STORE_LOCKED` naming the file and that git's command and pid, so wait for it to end (or stop it if it hangs) and run your command again. A lock that holds content is never removed by lore: the error names the file and the hint prints the `rm` that clears it. Run it only once no git command runs in that folder, then run your command again.

## "Database is locked" and slow commands

Lore keeps a local cache (under `~/.lore/cache/`) and takes a short lock while it writes. Two lore commands at once in one checkout (a hook and your own command, say) wait for each other. `E_LOCK_HELD` (another lore process holds the project lock), `E_DB_LOCKED` or `E_BUSY_TIMEOUT` means the wait ran out. These three are in the [error reference](../reference/cli-commands.md#errors); unlike the other errors on this page, the example script does not reproduce them. Run the command again; `lore doctor` checks the cache. A claim or a live write is a trip to the remote and back, about one to two seconds. `--trace` shows where the time goes.

## FAQ

**Alice creates a task for Bob (another agency developer) on her branch. Does Bob get it only after a merge to `main`?** No. Tasks are live: Alice's `lore sync` or your next `git push` pushes them to `refs/lore/live` (lore never pushes by itself unless `live.autopush` is on). Every clone then sees them after its next fetch (`lore sync` fetches at once), whatever branch anyone is on. A finished task lands on `main` (is copied into it) on the next `lore sync`.

**Is `refs/lore/live` a branch?** No. It is a git ref outside `refs/heads/`: fetched and pushed like a branch, but `git branch` does not list it and nobody checks it out. It is hidden, not private.

**How can lore push a commit without changing my branch?** A commit does not need a branch; a branch is only a bookmark. Lore builds the commit with git's low-level commands (its own scratch staging area, `commit-tree`) and moves `refs/lore/live` to it. Your branch, staged files and working folder are never touched.

**Will tasks no longer be stored in `.lore/data`?** They will. `main`'s `.lore/data` is the lasting home of every row, tasks included. Live is temporary sharing until the task is finished and landed.

**Can I keep rules and memories only for me?** Yes: `--to me` writes to your personal store, filed by the org you are in. See [Personal notes](use-cases/personal-notes.md).

**The client can read the client repo. How do internal notes stay hidden but still tied to the project?** They live in your company's store, in an internal project linked to the client repo. The link is stored only in the store, and the internal render and cache live outside the checkout. See [Agency with a client repo](use-cases/agency-client-repo.md).

**One store, or one per client?** Both are plain config. One store per client is the way to keep a contractor away from other clients' notes, because GitHub cannot restrict read access to a folder. See [Contractor limited to one client](use-cases/contractor.md).

**How do several repos work as one product?** Link them all to one internal project (a group); each task says which repo it is for. See [Several repos as one product](use-cases/group-project.md).

**Where does the roster live, and how does each person get an id?** In the org folder of the org's store (`actors/`, `teams/`). `lore actor register` adds you; your id comes from your identity key (your email address), so it is the same on every machine.

**I work for two companies. Can their notes mix?** No. A repo loads exactly one org; your personal notes are filed per org. See [One person in two companies](use-cases/two-companies.md).

**Is the cache per repo?** Yes, one file per checkout, `~/.lore/cache/repo/<repo folder>-<hash>.db`, holding this branch's and this repo's live rows only; nothing of it is in the checkout. Store rows are cached per store folder in `~/.lore/cache/stores/<store id>/<branch>/<folder>.db`. Both can be rebuilt from the files at any time.

**What if GitHub's "Download ZIP", a fork or a shallow clone is used?** They do not carry `refs/lore/*`. That is why live rows are temporary and open rows are copied to `main` at their max age (7 days). `lore doctor` warns when rows exist only in live.

**What do hooks not protect against?** `--no-verify`, edits in the GitHub web interface, teammates without lore, reworded text, text pasted into PR bodies or chat without `lore check pr-body`, client-owned machines with your stores configured, and backups of `~/.lore`. The guards catch copy-paste mistakes; they are not a wall.

**Can two agents end up working on the same task?** No. A claim is a compare-and-swap push: git accepts it only if nobody changed the list since lore read it, so exactly one agent wins. A holder whose task was taken over after its lease ran out is fenced out (lore refuses its writes with `E_LOST_CLAIM`) and cannot finish the task; a holder whose lease ran out while nobody took the task keeps it, and its next claim, heartbeat or done renews or finishes it.

**Do heartbeats fill the repo with commits?** No. Signals live on `refs/lore/signals`, which always holds exactly one commit; each heartbeat replaces it.

## Pitfalls

- **Read the hint line.** Every lore error prints its code, a message, and a `hint:` with the next step.
- **Exit statuses mean something.** Scripts and agents should branch on them (see [Commands › error codes](commands.md#error-codes-and-exit-statuses)), not on the message text.

## Related

- [Error codes and exit statuses](../reference/errors.md): every code lore prints.
- [Setup and invite errors](setup-errors.md): `E_SETUP_*` and `E_INVITE_*`.
- [How it works](how-it-works.md): what lore does in git, for reading a `--trace`.
- [Commands reference](commands.md) and [Checking every setup](../operations/doctor-all.md).
