# Commands reference

**In short:** this page lists every team command with its flags, the settings in `~/.lore/config.yaml`, the environment variables, and what each error code and exit status means. Use it to look things up. For step-by-step guides, start at the [team docs index](README.md).

**How this page is made.** The usage and flag blocks below are the real `--help` output of the lore binary. The error table is copied from the generated errors block of [cli-commands.md](../reference/cli-commands.md#errors), which `lore spec docs` writes from the code. `tests/team/docs/paste.py` regenerates them (`LORE_BIN=<lore> python3 tests/team/docs/paste.py`; with `--check` it fails when a block is stale). The environment variable and config key tables are written by hand and cited to the code that defines them, so `ds check` flags them when that code changes. Global flags every command accepts (`--color`, `--trace`, and on most commands `--db`, `--project`, `--read-only`, `--repo`, `--json`) are left out of the blocks.

Contents: [who you are](#who-you-are-and-which-org) · [people and projects](#people-profiles-and-projects) · [stores](#stores) · [live rows](#live-rows-and-landing) · [sharing](#moving-rows-between-audiences) · [leak checks](#leak-checks-context-and-caches) · [tasks and missions](#tasks-and-missions-team-flags) · [agents](#agent-coordination) · [other kinds](#other-row-kinds-team-flags) · [environment variables](#environment-variables) · [config keys](#config-keys) · [error codes and exit statuses](#error-codes-and-exit-statuses)

## Who you are and which org

### `lore whoami`

<!-- help: whoami -->
Show the resolved org, what decided it, your identity and what loads here

```text
Usage:
  lore whoami
  lore whoami <command>

Examples:
  lore whoami
  # every org rule with hit or miss
  lore whoami --explain
  # as if the org were agency-stag
  LORE_ORG=agency-stag lore whoami
  lore whoami --json
  # synced label of this machine ("" clears)
  lore whoami --machine-label "tomas desktop"

Available Commands:
  show        Show the resolved org, what decided it, your identity and what loads here

Flags:
      --explain                print every org rule with hit or miss and why
      --json                   print the result (or the error) as JSON
      --machine-label string   set this machine's label, synced with its profile to our own stores ("" clears)
      --share                  kept for older scripts: whoami always prints store URLs and folders (only a credential inside a URL is masked)
```
<!-- /help -->

The `reads` row names the store place this folder reads, in the `<org>/<folder>` spelling every command takes: in a repo linked to a folder "`<org>/<folder>` (this repo's link)", inside a folder of a store clone "`<org>/<folder>` (this folder of the store clone)", and in an own repo that is not linked but a resource of the org names, that folder and the `lore org link --org <org> --project <folder> --own` that links it. The `stores` row names the org folder as a place too ("org folder `<org>/<folder>`: roster, teams, company rules").

### `lore config check`

<!-- help: config check -->
Validate ~/.lore/config.yaml (orgs, stores, live settings) and list every problem

```text
Usage:
  lore config check

Examples:
  # validate
  lore config check

Flags:
      --json   print the result (or the error) as JSON
```
<!-- /help -->

### `lore identity set`

<!-- help: identity set -->
Persist an identity: the active setup's in ~/.lore/config.yaml (top-level identity: with no setup), or one org's (--org)

```text
Usage:
  lore identity set [--identity <identity>]

Examples:
  # your email
  lore identity set --identity alice@example.com
  # inside one org
  lore identity set --org agency --key human:alice@agency.example --name "Alice Doe" --handle alice

Flags:
      --handle string     roster handle, without @
      --identity string   your email, or "Name <email>", or a name with --key human:<email> (not with --org)
      --json              print the result (or the error) as JSON
      --key string        human:<your email> (with --org: your email in that org)
      --name string       with --org: display name
      --org string        set your identity inside this org entry of ~/.lore/config.yaml
      --yes               answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore org link`

<!-- help: org link -->
Link this repo to an internal project in the org's store

```text
Usage:
  lore org link [--org <org>]

Examples:
  # link to an internal project
  lore org link --org agency --project client
  # one of the org's own repos
  lore org link --org agency --project lore-tools --own
  # the default link of a repo with several, checked first
  lore org link --org agency --project client2 --default --dry-run

Flags:
      --default          the link --to <org> uses when this repo has several
      --dry-run          validate and show the link, write nothing
      --json             print the result (or the error) as JSON
      --org string       the org entry (default: the only org entry on this machine, else the active setup's org)
      --own              this is one of the org's own repos (only for own: patterns)
      --project string   the internal project folder in the store (required)
      --remote string    which remote, when the repo has several
      --store string     which of the org's stores (default: the first)
      --yes              answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore org list`

<!-- help: org list -->
List this machine's org entries: their stores, the setups that use them and each setup's role

```text
Usage:
  lore org list

Examples:
  # every org entry
  lore org list

Flags:
      --json        print the result (or the error) as JSON
      --limit int   at most this many rows (default: all; 50 when --page is given)
      --page int    page number, from 1 (with --limit)
```
<!-- /help -->

### `lore org use`

<!-- help: org use -->
Choose the org entry for this project on this machine (not committed)

```text
Usage:
  lore org use [--entry <entry>]

Examples:
  # work against the staging store branch here
  lore org use --entry agency-stag
  # back to automatic resolution
  lore org use --clear

Flags:
      --clear          forget the choice for this project
      --entry string   the org entry to use for this project on this machine
      --json           print the result (or the error) as JSON
      --yes            answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore org set`

<!-- help: org set -->
Write the committed .lore/org.yaml (only in the org's own repos)

```text
Usage:
  lore org set --org <org>

Examples:
  # name the org for every teammate
  lore org set --org agency --commit
  # the org and its internal project
  lore org set --org agency --commit --project lore-tools

Flags:
      --commit           confirm writing the committed .lore/org.yaml
      --json             print the result (or the error) as JSON
      --org string       the org the committed .lore/org.yaml names (required)
      --project string   the internal project folder (optional)
      --yes              answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore org import`

<!-- help: org import -->
Adopt the org entry a team suggests in its store, with your identity, and join its roster

```text
Usage:
  lore org import --url <url>

Examples:
  # join an org
  lore org import --url git@github.com:agency/notes --key human:me@agency.example --name Me --handle me
  # the suggested entry name is taken here
  lore org import --url git@github.com:agency/notes --key human:me@agency.example --name Me --as agency-2

Flags:
      --as string       entry name, when the suggested one is taken
      --branch string   store branch to read the suggestion from (default: the store's default branch)
      --handle string   your @handle on the roster
      --json            print the result (or the error) as JSON
      --key string      your identity key in this org: human:<your email there> (required)
      --name string     your display name (required)
      --url string      the org's store url (required)
      --yes             answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore actor register`

<!-- help: actor register -->
Put yourself (or, with --kind agent|system|cron|plugin, an agent or bot you own) on the org roster

```text
Usage:
  lore actor register

Examples:
  # register yourself
  lore actor register
  # register an agent you own
  lore actor register --kind agent --label agent-frontend --owner @alice
  # register a nightly job that writes as cron:nightly-sync (you answer for it)
  lore actor register --kind cron --label nightly-sync

Flags:
      --json           print the result (or the error) as JSON
      --kind string    human (default), agent, or a bot: system, cron, plugin (it then writes as LORE_ACTOR=<kind>:<label>)
      --label string   with --kind agent: the session label; with a bot kind: its name
      --owner string   with --kind agent or a bot kind: the owning human as @handle (default: you)
      --read-only      refuse writes (also LORE_READ_ONLY=1)
      --yes            answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore actor deactivate`

<!-- help: actor deactivate -->
Mark someone as gone (active=false, left_at); actors are never deleted

```text
Usage:
  lore actor deactivate --handle <handle>

Examples:
  # someone left the team
  lore actor deactivate --handle @carol
  # stop an agent session (its next write is refused)
  lore actor deactivate --handle @agent-frontend

Flags:
      --handle string   the person's @handle, an agent's @label, or an act_ id (required)
      --json            print the result (or the error) as JSON
      --read-only       refuse writes (also LORE_READ_ONLY=1)
      --yes             answer yes to the confirmation without a terminal
```
<!-- /help -->

## People, profiles and projects

Team profiles are in development for lore 0.1.18 (branch `feat/team-profiles`) and not released yet. Until they are built, the usage lines below are written by hand from the design, not pasted from `--help`; the guide with examples is [Team profiles](profiles.md). `<actor>` is any actor reference: `@handle`, an `act_` id, an identity key (`human:<email>`), an identity contact as `<type>:<value>` (`email:…`, `github:…`) or a bare email. Agents may run every write too (the policy flag `agents.may_manage_people` is true by default); a team that sets it false leaves the writes to people. Reads are open to agents. Writes go to the org's roster store and are refused in a repo without an org (`E_REFUSED`).

| Command | Usage | What it does |
|---|---|---|
| `lore actor show` | `lore actor show --id <actor> [--store s] [--json]` | the profile, contacts, company periods and project memberships |
| `lore actor list` | `lore actor list [--store s] [--status s] [--archived] [--with contacts,teams,profile,projects,periods,meta,all] [--json]` | the roster; archived people only with `--archived`; `--with` joins each person's parts into the list (one call for the whole people list, [Team profiles](profiles.md#memberships)); in a repo nobody ran `lore init` in, it (and `actor show`) reads the org's roster store and leaves the repo untouched |
| `lore actor edit` | `lore actor edit --actor <actor> [--display-name t] [--title t] [--timezone tz] [--location t] [--photo-url u] [--bio t] [--birthday d] [--clear f,f] [--meta k=v]` | change profile fields and custom fields (metadata) |
| `lore actor contact add` | `lore actor contact add --actor <actor> --type <type> --value <value> [--label l] [--primary] [--identity] [--note t] [--merge] [--yes]` | add a contact; `--merge` folds a duplicate actor of that email into this one |
| `lore actor contact edit` | `lore actor contact edit --id <acn_id> [--value v] [--label l] [--primary] [--no-primary] [--identity] [--no-identity] [--note t]` | change a contact |
| `lore actor contact remove` | `lore actor contact remove --id <acn_id> [--reason t]` | remove a contact (restorable from the trash) |
| `lore actor contact list` | `lore actor contact list [--actor <actor>] [--type t] [--identity] [--json]` | one person's contacts, or everyone's |
| `lore contact-type list` | `lore contact-type list [--retired] [--json]` | built-in and added contact types |
| `lore contact-type add` | `lore contact-type add --name <name> --kind email\|handle\|phone\|url\|text [--label t] [--identity] [--url-template t]` | add a contact type |
| `lore contact-type edit` | `lore contact-type edit --name <name> [--label t] [--url-template t] [--retire] [--unretire]` | change or retire a contact type |
| `lore actor status` | `lore actor status --actor <actor> --to active\|on_leave\|archived\|left [--from d] [--until d]` | change a person's status (leave, back, archive) |
| `lore actor offboard` | `lore actor offboard --actor <actor> [--on d] [--reason t] [--note t] [--archive] [--yes] [--json]` | someone leaves: preview, then confirm |
| `lore actor rejoin` | `lore actor rejoin --actor <actor> --type employee\|contractor\|intern\|client_contact [--on d] [--org-role t] [--note t] [--yes] [--json]` | someone comes back: preview, then confirm |
| `lore actor period list` | `lore actor period list --actor <actor> [--json]` | company periods (stints) |
| `lore actor period add` | `lore actor period add --actor <actor> --type t --started-on d [--ended-on d] [--org-role t]` | record a stint by hand |
| `lore actor period edit` | `lore actor period edit --period <apd_id> [--type t] [--started-on d] [--ended-on d] [--org-role t] [--end-reason t] [--note t]` | fix a stint |
| `lore project member add` | `lore project member add --project <project> --actor <actor> --role a,b [--on d] [--note t]` | add someone to a project with roles |
| `lore project member edit` | `lore project member edit --project <project> --actor <actor> --role a,b` | set the current membership's roles |
| `lore project member remove` | `lore project member remove --project <project> --actor <actor> [--on d] [--reason t]` | end a membership (kept, with its dates) |
| `lore project member list` | `lore project member list [--project <project>] [--actor a] [--role r] [--history] [--json]` | members (inside a store clone's project folder, that folder's project by default); `--history` adds ended memberships; with a project, a warning per person of a team the project uses who is no member |
| `lore role list` | `lore role list [--retired] [--json]` | built-in and added roles |
| `lore role add` | `lore role add --name <name> [--label t] [--description t]` | add a role |
| `lore role edit` | `lore role edit --name <name> [--label t] [--description t] [--retire] [--unretire]` | change or retire a role |

New error codes: `E_CONTACT_TAKEN`, `E_CONTACT_TYPE`, `E_ROLE_UNKNOWN`, `E_STATUS_CHANGE` and `E_PERIOD_OVERLAP`; each has a section in [Troubleshooting](troubleshooting.md#e_contact_taken).

## Stores

### `lore store init`

<!-- help: store init -->
Make a git repo or folder a lore store and attach it (me = your personal store); a git url gets the store's first commit pushed

```text
Usage:
  lore store init --name <name> [--url <url>]

Examples:
  # your personal store, a local folder
  lore store init --name me
  # a team store on git
  lore store init --name agency --url git@github.com:agency/notes

Flags:
      --json                print the result (or the error) as JSON
      --name string         the store's name in this repo (me = your personal store) (required)
      --url string          git url, a local git repository's path (/path/to/repo.git) or a folder (file:///path/to/folder; optional for me: default file://~/.lore/stores/_me); a new git store's first commit (its marker) is pushed there at once, which is what creates the store
      --visibility string   internal (default) or shareable: whether its rows may reach client repos
      --yes                 answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore store show`

<!-- help: store show -->
List the configured org stores, their clones and (with --links) the link index; with a store name, its push mode and compaction

```text
Usage:
  lore store show [--store <store>]

Examples:
  # every store
  lore store show
  # the personal store's push mode
  lore store show --store me

Flags:
      --json           print the result (or the error) as JSON
      --links          also print the cached link index of every entry
      --store string   one store (me, team, an org store or a .lore/stores.yaml store name): its push mode, compaction and unpushed commits
```
<!-- /help -->

### `lore store set`

<!-- help: store set -->
Set a store's push mode and history compaction (me, an org store as its admin, or a .lore/stores.yaml store)

```text
Usage:
  lore store set --store <store> --settings <settings>

Examples:
  # batch the personal store's pushes
  lore store set --store me --settings push=batch --settings push_every=10m
  # compact an org store's history older than 30 days
  lore store set --store team --settings compact=on --settings compact_after=30d
  # keep one remote commit per write (a push folds them into one per author by default)
  lore store set --store me --settings squash=off

Flags:
      --json                   print the result (or the error) as JSON
      --settings stringArray   key=value: push=now|batch|manual, push_every=5m, squash=on|off, compact=on|off, compact_after=30d (required)
      --store string           the store: me (personal), an org's store (team, or its name), or a .lore/stores.yaml store (required)
```
<!-- /help -->

How writes to the personal store, an org store or a `.lore/stores.yaml` store reach the remote: see [How writes reach the remote](identity-and-stores.md#how-writes-reach-the-remote).

### `lore store compact`

<!-- help: store compact -->
Squash a store's history older than an age into one snapshot commit (every row is kept; asks first)

```text
Usage:
  lore store compact --store <store>

Examples:
  # see what would be squashed
  lore store compact --store me --before 30d --dry-run
  # compact the personal store
  lore store compact --store me --yes
  # check a compacted store against its archive
  lore store compact --store me --verify
  # see which old agent-signed commits would be signed as their people
  lore store compact --store me --agent-commits --dry-run

Flags:
      --agent-commits            sign the store's old agent-signed commits ("<person> via <tool>", Lore-Agent trailers) as their people instead of squashing; every clone adopts the new history on its next sync
      --before string            squash history older than this age (e.g. 30d; default: the store's compact_after, else 30d)
      --dry-run                  show what would be squashed; change nothing
      --json                     print the result (or the error) as JSON
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --store string             the store: me (personal), an org's store (team, or its name), or a .lore/stores.yaml store (required)
      --undo-epoch string        put back the history the newest compaction archived (the epoch it replaced, e.g. 0) as a new epoch; writes made since are kept
      --verify                   check this clone's compacted history against its archive (fetches it, replays the roster, re-does the rewrite); changes nothing
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore store open`

<!-- help: store open -->
Print the store's own clone of a branch to browse (~/.lore/stores/<owner>/<repo>, or <repo>@<branch>), fetched first

```text
Usage:
  lore store open --url <url>

Examples:
  # browse a store
  lore store open --url git@github.com:agency/notes

Flags:
      --branch string   store branch (default: the entry's branch)
      --json            print the result (or the error) as JSON
      --url string      the store url (any form a configured store uses) or a store name this repo attaches (required)
```
<!-- /help -->

### `lore store forget`

<!-- help: store forget -->
Delete this machine's clone of a store (refused while it holds unpushed work)

```text
Usage:
  lore store forget --url <url>

Examples:
  # drop a clone
  lore store forget --url git@github.com:agency/notes

Flags:
      --json         print the result (or the error) as JSON
      --url string   the store url (or a store name this repo attaches) whose clone this machine drops (required)
      --yes          answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore store doctor`

<!-- help: store doctor -->
Check every store this repo and machine use (stores.yaml, the org, the personal store) and the v0.1.17 org stores: reachable, unpushed commits and their age, refused pushes, the clone folders

```text
Usage:
  lore store doctor

Examples:
  # check
  lore store doctor

Flags:
      --json           print the result (or the error) as JSON
      --store string   only this store and its folders (an org's name, me, team, a .lore/stores.yaml name or a store url); default every store
```
<!-- /help -->

`--store <name>` keeps the check to one store, as every other store command names one: `lore store doctor --store acme` checks acme's stores and their folders (`acme/<folder>`) and their clones; a name no store here answers to is refused (`E_NOT_FOUND`) listing the stores doctor knows. When the named store is none this repo or machine uses, the first section is left out and only its clone is checked. With a setup named (`--setup <name>` or `LORE_SETUP`), the clones section lists only that setup's org stores, never another setup's.

A store whose remote does not answer fails the check with `E_STORE_UNREACHABLE` (exit 15), not `E_INVALID_INPUT`. The line names the store's url (credentials masked) and git's own reason, and tells "cannot reach" (no network: lore keeps working and the commits go out once it answers) from "no git repository at" (a wrong or deleted address: `lore store set-url` fixes it), "cannot read … (permission denied)" (a local folder that exists but this user may not read: the address is right, fix the permissions) and "refused this machine's credentials". A store's unsent commits are a problem only when its push mode sends each write at once (`push now`): under `push manual` (the default) or `push batch` they are the mode working as set, so they are a note (`1 commit(s) not sent yet, the oldest 2m old; push manual: `lore sync` sends them`) and the command exits 0. A folder of a store (`<org>/org`) shares the store's clone and is not counted again.

## Live rows and landing

### `lore live show`

<!-- help: live show -->
List this project's live rows, or print one live file

```text
Usage:
  lore live show [--id <id>]

Examples:
  # every live row
  lore live show
  # one live row's file
  lore live show --id tsk_31

Flags:
      --id string   a live row id: print its file (default: list every live row)
      --json        print the result (or the error) as JSON
```
<!-- /help -->

### `lore live diff`

<!-- help: live diff -->
Local, tracking and remote live ref, and the writes not pushed yet

```text
Usage:
  lore live diff

Examples:
  # what this clone has not pushed yet
  lore live diff

Flags:
      --json   print the result (or the error) as JSON
```
<!-- /help -->

### `lore live log`

<!-- help: live log -->
History of the live ref with its epoch

```text
Usage:
  lore live log

Examples:
  # the last 10 live commits
  lore live log --number 10

Flags:
      --json         print the result (or the error) as JSON
  -n, --number int   commits to show (default 20)
```
<!-- /help -->

### `lore live compact`

<!-- help: live compact -->
Rewrite the live ref to one commit with a higher epoch and force-push it to the code repo's remote, which every clone fetches (keeps every row and a local backup; asks first, --yes without a terminal)

```text
Usage:
  lore live compact

Examples:
  # see what a compaction would do
  lore live compact --dry-run
  # rewrite the live ref to one commit and push it to the remote
  lore live compact --yes

Flags:
      --dry-run   print what would happen, change nothing
      --json      print the result (or the error) as JSON
      --yes       answer yes to the confirmation without a terminal
```
<!-- /help -->

A compaction force-pushes the rewritten ref to the code repo's remote, which every teammate's clone fetches, so it asks first: at a terminal it asks yes or no; without one it answers `E_NEEDS_CONFIRM` with a question naming the rewrite and the remote, changes nothing, and runs only as `lore live compact --yes`. `--dry-run` and a ref with nothing to compact never ask. It never pushes live writes that wait for `lore sync` (`live.autopush` off): while the remote has no live ref yet it compacts on this machine only and says so (`lore sync run` sends the compacted ref); while the remote has one and writes wait, it answers `E_REFUSED`, changes nothing, and names `lore sync run` to run first. Each compaction raises the epoch by exactly one. A live ref that is already one commit with no purged rows to drop has nothing to compact: the command says `nothing to compact: refs/lore/live is already 1 commit with no purged rows (epoch N, unchanged)`, writes nothing and keeps the epoch, so teammates are not sent through the re-apply path for nothing.

### `lore live restore`

<!-- help: live restore -->
Put the live rows back on the remote from the local copy after it was deleted or rewritten (--fresh: push nothing, keep them in a local backup and start a new live ref; a remote with no live ref gets the old rows only with --publish)

```text
Usage:
  lore live restore

Examples:
  # the remote is a new repository: keep the old live rows off it
  lore live restore --fresh
  # the remote ref was deleted (or the repo moved): publish the old live rows there
  lore live restore --publish
  # put the live rows back after the remote ref was rewritten
  lore live restore

Flags:
      --fresh     push nothing: keep the old live rows in a local backup ref and start a new live ref with the next live write
      --json      print the result (or the error) as JSON
      --publish   when the remote has no live ref any more (a new repository at the same url, or the ref deleted there): publish every old live row on it
      --yes       answer yes to the confirmation without a terminal
```
<!-- /help -->

Someone deleted `refs/lore/live` on the server, or the remote was replaced by a new empty repository at the same url (an old repo renamed away and a fresh one made under its name). Lore cannot tell the two apart and pushes nothing there on its own: from then on every live write and `lore land` fail with `E_READ_ONLY`, `lore sync` reports `! live rows not sent` and does the rest, and `lore doctor` says why; writes of rows that are not live (`lore memory add`, rules, …) go on. `lore live restore --fresh` pushes nothing: it keeps the old live rows in a local backup ref (`refs/lore-backup/live/<stamp>`) and the next live write starts a new live ref with only what is written from then on (the safe choice when the new repository must not get the old rows, e.g. it is about to be public). A plain `lore live restore` refuses there and pushes nothing; `lore live restore --publish` is the explicit yes that pushes the local copy back, publishing every live row on that remote. A live ref replaced on the remote by other history (the remote still has one) is put back by a plain `lore live restore`, as before:

<!-- example: live-repair#live-ref-deleted only=3,4,5 -->
```console
# alice, in billing
$ git push -q origin :refs/lore/live && git ls-remote origin
lore live: pushed waiting live writes commit 601d285 to origin refs/lore/live
remote: warning: allowing deletion of corrupt ref        
86dbae476bd6	HEAD
86dbae476bd6	refs/heads/main
$ lore task add --title 'close the books for Q1'
ERROR: [E_READ_ONLY] the remote has no live ref any more: it is a new repository at the same url, or the ref was deleted there; lore stopped writing live rows to it (your local copy is kept as refs/lore-backup/live/20261102T100020)
  hint: to keep your old live rows off that remote, run `lore live restore --fresh` (pushes nothing: they stay in a local backup ref and the next live write starts a new live ref); to publish them there, run `lore live restore --publish`. Writes of rows that are not live go on meanwhile
(exit 23)
$ lore doctor | grep 'no live ref'
  - live: the remote has no live ref any more: it is a new repository at the same url, or the ref was deleted there; live writes are stopped: to keep your old live rows off that remote, run `lore live restore --fresh` (pushes nothing: they stay in a local backup ref and the next live write starts a new live ref); to publish them there, run `lore live restore --publish`. Writes of rows that are not live go on meanwhile
```
<!-- /example -->

<!-- example: live-repair#live-restore -->
```console
# alice, in billing
$ lore live restore
ERROR: [E_REFUSED] the remote has no live ref any more: it is a new repository at the same url, or the ref was deleted there; `lore live restore` would publish every old live row there, so it runs only with --publish; nothing was pushed
  hint: to keep your old live rows off that remote, run `lore live restore --fresh` (pushes nothing: they stay in a local backup ref and the next live write starts a new live ref); to publish them there, run `lore live restore --publish`. Writes of rows that are not live go on meanwhile
(exit 23)
$ lore live restore --publish
✓ restored refs/lore/live: 3 rows (left out 0 already landed or purged)
$ git ls-remote origin refs/lore/live
601d2851af28	refs/lore/live
$ lore task add --title 'close the books for Q1'
lore: wrote tasks/tsk_54fe…28f2 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/billing/.lore/data/tasks/tsk_54fe…28f2.json is unchanged)
✓ tsk_54fe…28f2 — close the books for Q1 [medium]
  on tasklist tlt_7a67…9504 "default" (the default; --tasklist picks another)
$ lore task list
○ tsk_2ad3…f891 send the March invoices [medium]
○ tsk_162d…9666 chase the unpaid February invoice [medium]
○ tsk_54fe…28f2 close the books for Q1 [medium]
```
<!-- /example -->

### `lore live purge`

<!-- help: live purge -->
Remove rows from live for good (leak cleanup): no clone can push them back

```text
Usage:
  lore live purge --ids <ids>

Examples:
  # see what a purge would remove
  lore live purge --ids mem_0c3a --dry-run
  # remove a leaked row from live for good
  lore live purge --ids mem_0c3a --confirm

Flags:
      --confirm           required: purge removes rows from live for good
      --dry-run           show what would be purged; write nothing
      --ids stringArray   the live row ids to remove for good (required)
      --json              print the result (or the error) as JSON
      --yes               answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore land`

<!-- help: land -->
Write live rows to main now (finished rows land; open rows are copied and stay live)

```text
Usage:
  lore land [--id <id>]
  lore land <command>

Examples:
  # see what would land
  lore land run --dry-run
  # land one finished task
  lore land run --id tsk_31

Available Commands:
  run         Write live rows to main now (finished rows land; open rows are copied and stay live)

Flags:
      --all              every live row of this project
      --dry-run          print the plan, change nothing
      --id string        the row to land
      --json             print the result (or the error) as JSON
      --kind string      only rows of this kind (tasks, rules, …)
      --mission string   only the mission and its tasks
      --yes              answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore explain`

<!-- help: explain -->
Show every copy of a row (live, this branch, the default branch), which one wins and why, and its land decision

```text
Usage:
  lore explain --id <id>
  lore explain <command>

Examples:
  # why does this row look the way it does
  lore explain --id mem_<id>

Available Commands:
  run         Show every copy of a row (live, this branch, the default branch), which one wins and why, and its land decision

Flags:
      --id string   the row id (required)
      --json        print the result (or the error) as JSON
```
<!-- /help -->

## Moving rows between audiences

### `lore move`

<!-- help: move -->
Move any row to another store, keeping its id (the old copy is tombstoned)

```text
Usage:
  lore move [--id <id>]

Examples:
  # move a row to your personal store
  lore row move --id mem_0c3a --to me
  # move every row of a folder to another store, one commit per store (list first)
  lore move --from notes/old --to notes/new --dry-run

Flags:
      --copied                   with --from: only the rows --to holds a live copy of (lint's copied_id: same id, lore store adopt and copied row files keep ids); each keeps its newest text, in --to
      --drop-internal            into a client repo: remove the row's internal metadata values instead of refusing
      --dry-run                  with --from: list what would move, write nothing
      --from string              bulk move: every row of this store or folder (<store>[/<folder>], repo or me), in one commit at --to and one at --from
      --id string                any row id (or --from for every row of a store or folder)
      --json                     print the result (or the error) as JSON
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --to string                the target store: repo | me | <store>[/<folder>] (required)
      --where stringArray        with --from: only rows matching this filter (field=value, field~=text, created_at<2026-06-01, table=memories; repeatable, all must match)
      --with-children            a task: move its whole subtree too; every sub-task keeps its id and parent
      --with-time string         totals | none: per-worker time totals for a task moved into a client repo (default: the time.client_share policy, none)
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

## Leak checks, context and caches

### `lore check leaks`

<!-- help: check leaks -->
Check staged files and the commit message (hooks), the tree structure (--ci) or the whole history (--history), for internal or personal content

```text
Usage:
  lore check leaks

Examples:
  # staged files, as the pre-commit hook does
  lore check leaks
  # the commit message
  lore check leaks --commit-msg .git/COMMIT_EDITMSG
  # in the client's CI
  lore check leaks --ci
  # before handing an own repo to the client
  lore check leaks --as-client
  # every stored row with today's secret rules
  lore check leaks --rows
  # every commit of the repo's history
  lore check leaks --history
  # every commit, as the client would read it, before a hand-over
  lore check leaks --history --as-client

Flags:
      --as-client           check the whole repo as the client would see it (before a hand-over); with --history, every file version and commit message too
      --ci                  CI mode: secrets in the files (and names) the pushed commits add or change, ids and structure of .lore/data; no store access, names nothing internal. CI cannot read your private store: a not-a-secret allow kept in a store folder (where a linked repo saves them) is not seen here; the commit and pre-push hooks on each member's machine enforce it, and a committed .lore/data/secret_allows entry or .gitleaksignore line is seen
      --commit-msg string   also check this commit message file (the commit-msg hook's $1)
      --explain             print the rule, the source and the matched words of each finding
      --history             scan every file version and commit message reachable from HEAD for secrets and, in a client repo or with --as-client, internal notes (each version read once), naming the commit that added each one; with --since, only the commits after that one
      --json                print the result (or the error) as JSON
      --rows                re-scan every stored row of every attached store with today's secret rules
      --since string        with --ci: check the commits after this one (the last commit CI checked); default: the CI's own push range (GitHub Actions event, GitLab before-sha), else the commits since origin/HEAD, else the last 50 commits. With --history: check only the commits after this one
      --staged              check the staged files (default unless --commit-msg is given alone)
```
<!-- /help -->

### `lore check pr-body`

<!-- help: check pr-body -->
Check a pull request body or comment before posting it (agents: always)

```text
Usage:
  lore check pr-body --file <file>

Examples:
  # a body file
  lore check pr-body --file body.md
  # from stdin
  gh pr view 12 --json body -q .body | lore check pr-body --file -

Flags:
      --explain       print the rule, the source and the matched words of each finding
      --file string   the body file, or - for stdin (required)
      --json          print the result (or the error) as JSON
```
<!-- /help -->

### `lore context`

<!-- help: context -->
Print the rules, hotfixes and notes for a file, task, topic or prompt (the agent's fetch command)

```text
Usage:
  lore context
  lore context <command>

Examples:
  # what applies to a file
  lore context --for-file services/billing/invoice.go
  # the topic index
  lore context --topics

Available Commands:
  fetch       Print the rules, hotfixes and notes for a file, task, topic or prompt (the agent's fetch command)

Flags:
      --for-file string     rules, hotfixes and notes for this path
      --for-prompt string   rows matching this free text; with --for-file, what the text adds to the rows for that file (one call for a change: the file and what it is for)
      --for-task string     the task, its plan and links, then what applies to the files it names
      --hook string         answer a tool hook (claude_code, codex, gemini_cli)
      --hook-stdin          with --hook: read the hook input JSON from stdin
      --internal            internal, global and personal rows (outside this checkout)
      --json                print the result (or the error) as JSON
      --max-bytes int       cap the output in bytes (default 16000; hooks: context.hook_cap)
      --meta                also print each returned row's metadata (sensitive values masked)
      --search string       with --internal: only rows whose title or body contains this text
      --session-start       with --hook: answer SessionStart (in a repo with no LORE.md the always-on rules first, then in-flight tasks, rows changed since your last session)
      --store string        read this store: <org> (every folder of the org), <org>/<folder>, repo, or a store's name (default every attached store) (also --to)
      --table string        with --internal: only this table (rules, memories, decisions, tasks, …)
      --topic string        every row tagged with this topic
      --topics              list the topics with their counts
```
<!-- /help -->

### `lore cache prune`

<!-- help: cache prune -->
Remove cache files of stores no repo on this machine attaches any more (lists them and asks first)

```text
Usage:
  lore cache prune

Examples:
  # list what prune would delete
  lore cache prune --dry-run

Flags:
      --dry-run   list the cache files prune would delete, with their sizes; delete nothing
      --json      print the result (or the error) as JSON
      --yes       answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore render`

<!-- help: render -->
Render .lore/LORE.md from scoped knowledge and point your AI tools at it

```text
Usage:
  lore render
  lore render <command>

Examples:
  # render and wire the repo's tools
  lore render
  # wire one more tool and keep it in context.targets
  lore render --add-target claude_code
  # CI: fail when LORE.md is over its budget
  lore render --check
  # render an org store folder into a file, from any folder
  lore render --store acme/infra --out ops-notes.md

Available Commands:
  run         Render .lore/LORE.md from scoped knowledge and point your AI tools at it

Flags:
      --add-target stringArray   add tool profiles to the repo's context.targets (keeping the ones it has) and wire them (repeatable, comma-separated)
      --check                    CI check: write nothing, fail when LORE.md would be over the budget or a rendered file is stale (over the warn level: a warning)
      --dry-run                  print the generated body instead of writing it
      --force                    with --store: overwrite an --out file that lore render --store did not write
      --json                     print the result (or the error) as JSON
      --no-pointer               do not stitch the pointer into the agent file
      --out string               generated knowledge file path (default .lore/LORE.md)
      --report                   print the budget report (what is full, what is a line, what moved out) and write nothing
      --scopes                   with --report: one row per generated file per tool, plus the Codex and Claude Code chain sums
      --store string             render this store folder alone, <org>/<folder>, into the file --out names (no repo, link or .lore folder needed; nothing else is written)
      --target stringArray       tool profile name or pointer file to wire (repeatable, comma-separated; default: the repo's tool files, else AGENTS.md)
      --trend                    bytes per render over the last 14 days, growth per day and when LORE.md reaches its budget; writes nothing
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

## Tasks and missions (team flags)

### `lore task add`

<!-- help: task add -->
Add a new task

```text
Usage:
  lore task add [--title <title>]

Examples:
  # add a task
  lore task add --title "Fix the login redirect" --priority high
  # a proposed task, as JSON
  lore task add --title "Try a cache" --commitment proposed --json

Flags:
      --after stringArray        dependencies: <id>[:done|:merged][,…] (default: done in the same repo, merged across repos)
      --arg stringArray          a template argument name=value (repeatable)
      --assign stringArray       assign to @handle or an actor; repeatable: the assignees, the first is the lead (a team sets the assigned team)
      --assigned-to string       actor_id (act_*) the task is assigned to
      --body string              longer description
      --commitment string        accepted | proposed | someday (default accepted for a person; an agent must pass it, a sub-task inherits its parent's)
      --defer-until string       snooze until date (YYYY-MM-DD or a phrase: tomorrow, fri, next fri, in 3d, eom, nov 20, + HH:MM); hides from active list until then
      --dry-run                  with --template: show the tasks that would be added, write nothing
      --due string               due date (YYYY-MM-DD or a phrase: tomorrow, fri, next fri, in 3d, eom, nov 20, + HH:MM)
      --estimate string          estimate: a number >= 0 (2 decimals) in the project's unit (tasks.estimate_unit: points or hours); hours also take 90m; no day unit
      --json                     print the result (or the error) as JSON
      --key string               idempotency key: a re-run with the same key (in the same mission) adds nothing
      --lead string              the lead (@handle or actor); added to the assignees if missing
      --live                     share this row with everyone at once on the live ref (refs/lore/live)
      --meta stringArray         set metadata: key=value, key:type=value, project:key=value (repeatable)
      --meta-json stringArray    set a JSON value: key=<json>, key=@file.json or key=- for stdin (repeatable)
      --meta-stdin string        read the value of this key from stdin (keeps it out of shell history)
      --mission string           mission_id (msn_*) to attach to
      --no-layer                 on a code branch with its own notes (a branch layer), write this row to the shared notes instead
      --no-live                  keep this row with the code (this branch's .lore/data)
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --parent string            the parent task (tsk_…): add as a sub-task, inheriting mission, tasklist, plan, repo, commitment, priority
      --plan string              plan_id (pln_*) to attach to
      --priority string          low | medium | high | urgent (default medium)
      --project string           the project (prj_ id or name; default the repo's one project)
      --read-only                refuse writes (also LORE_READ_ONLY=1)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --recur string             recurrence: every day|weekday|week|month|quarter|year, every N days|weeks|months, every mon[,thu], every month on N|last, every! N days|weeks (from completion); optional until <date> | for N
      --ref stringArray          a pointer to another row (<id> or <project>:<id>) or a commit (commit:<sha>); repeatable
      --relation string          the relation each --ref records (snake_case; default mentions)
      --reopen-parent            the parent is done or cancelled: reopen it to in_progress in the same write
      --repo string              scope to a repo of the project (mount name or rep_ id)
      --role string              plan role matched by task next --role (e.g. coordinator)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --source string            source_kind: where the task came from (manual, agent-proposal, imported, …; empty by default)
      --source-ref string        where it came from: a free-form provenance pointer (a url, ticket, commit, file:line)
      --tasklist string          tasklist_id (tlt_*); default: the project's default list (created on demand)
      --template string          apply this task template (its name or ttp_ id); the title comes from the template
      --timebox duration         time box, e.g. 60m (active lease time summed across holders)
      --title string             the task title (several words are joined; omitted with --template)
      --to string                where the row is written: a name from .lore/stores.yaml, me, <store>/<folder>, or repo (this repo's .lore/data); default: the store folder this repo is linked to (where its reads come from), else the repo (also --store)
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

In a linked client repo, `--assign` takes a person, never a whole team: `--assign @frontend` there is refused, because team names are internal to the agency. Assign a person, or keep the task internal with `--to <org>`.

### `lore task edit`

<!-- help: task edit -->
Edit task fields (only flags you pass are applied)

```text
Usage:
  lore task edit [--id <id>]

Examples:
  # raise the priority
  lore task edit --id tsk_<id> --priority urgent

Flags:
      --add-assignee stringArray      add an assignee (repeatable); the first one on a task with no lead leads
      --add-watcher stringArray       add a watcher (repeatable)
      --after stringArray             dependencies: <id>[:done|:merged][,…] (replaces the list)
      --after-sibling string          place just after this sibling (tsk_…)
      --assign stringArray            set the assignees: @handle or actor, repeatable; the first is the lead (a team sets the assigned team)
      --assigned-to string            actor_id (act_*) to assign to
      --before string                 place just before this sibling (tsk_…)
      --body string                   new body
      --clear-assignee                unassign
      --clear-defer                   un-defer (clear deferred_until)
      --clear-due                     remove due date
      --clear-estimate                remove the estimate
      --clear-mission                 detach from mission
      --clear-plan                    detach from plan
      --clear-tasklist                take the task off its task list (clear tasklist_id)
      --commitment string             accepted | proposed | someday
      --defer-until string            snooze until date (YYYY-MM-DD or a phrase: tomorrow, fri, next fri, in 3d, eom, nov 20, + HH:MM)
      --dry-run                       with --where: list the tasks that would change, write nothing
      --due string                    due date (YYYY-MM-DD or a phrase: tomorrow, fri, next fri, in 3d, eom, nov 20, + HH:MM)
      --estimate string               estimate in the project's unit (tasks.estimate_unit)
      --first                         place first among its siblings
      --id string                     the task id (tsk_…); leave out with --where
      --json                          print the result (or the error) as JSON
      --last                          place last among its siblings
      --lead string                   make this person the lead (added to the assignees if missing)
      --live                          share this row with everyone at once on the live ref (refs/lore/live)
      --meta stringArray              set metadata: key=value, key:type=value, project:key=value (repeatable)
      --meta-json stringArray         set a JSON value: key=<json>, key=@file.json or key=- for stdin (repeatable)
      --meta-stdin string             read the value of this key from stdin (keeps it out of shell history)
      --mission string                attach to mission_id (msn_*)
      --no-layer                      on a code branch with its own notes (a branch layer), write this row to the shared notes instead
      --no-live                       keep this row with the code (this branch's .lore/data)
      --no-parent                     detach: make it a top-level task
      --not-a-secret                  keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --parent string                 move under this task (tsk_…), with its subtree
      --plan string                   attach to plan_id (pln_*)
      --priority string               low | medium | high | urgent
      --read-only                     refuse writes (also LORE_READ_ONLY=1)
      --reason string                 why the detected text is not a secret (with --not-a-secret)
      --recur string                  set or change the recurrence rule (applies to this and later instances)
      --ref stringArray               a pointer to another row (<id> or <project>:<id>) or a commit (commit:<sha>); repeatable
      --relation string               the relation each --ref records (snake_case; default mentions)
      --remove-assignee stringArray   remove an assignee (repeatable); removing the lead needs --lead
      --remove-watcher stringArray    remove a watcher (repeatable)
      --reopen-parent                 the parent is closed: reopen it to in_progress in the same write
      --role string                   plan role matched by task next --role (e.g. coordinator)
      --secret-ref stringArray        replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored               replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --status string                 todo | in_progress | done | cancelled | blocked
      --tasklist string               move to tasklist_id (tlt_*)
      --timebox duration              time box, e.g. 60m
      --title string                  new title
      --where stringArray             bulk edit: every task matching this filter (the task list --where grammar; repeatable, all must match)
      --yes                           answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task list`

<!-- help: task list -->
List tasks

```text
Usage:
  lore task list

Examples:
  # list as JSON
  lore task list --json

Flags:
      --all                   show everything: done/cancelled + proposed/someday + deferred
      --all-repos             every repo of the project (the default)
      --assignee string       only tasks assigned to this person: @handle, email or act_ id (also @me, a stable key or a name); a team's @handle lists the tasks assigned to that team
      --born-branch string    only rows created on this code branch (their origin's git branch; still found after the branch landed)
      --claimed-by string     only tasks claimed right now by this person: @handle, email or act_ id
      --columns stringArray   columns of a table: id,title,estimate,tracked,… (any --where key, time|tracked, elapsed, progress, store); +time / +elapsed alone extend the usual line
      --commitment string     filter: accepted | proposed | someday
      --created-by string     only rows this actor created (act_ id, or unknown for rows from before audit fields)
      --deleted-only          list only rows in the trash
      --everywhere            read every store this machine knows, from any folder: your personal store and every org setup's stores; each row names its place, a store that cannot be read is named and skipped
      --include-deferred      also include deferred (deferred_until in the future)
      --include-deleted       also list rows in the trash (marked in the trash)
      --include-proposed      also include commitment=proposed
      --include-someday       also include commitment=someday
      --json                  print the result (or the error) as JSON
      --lead string           only tasks led by this person: @handle, email or act_ id (also @me, a stable key or a name)
      --leaves                only tasks with no open sub-tasks (what can be worked on)
      --limit int             at most this many rows (default: all; 50 when --page is given)
      --max-time string       only tasks with at most this effort (e.g. 30m)
      --meta stringArray      filter by metadata: key=value, key!=value, key~=text, key>n, key?, key!? (repeatable, all must match)
      --min-time string       only tasks with at least this effort (e.g. 2h)
      --mine                  assigned to me or my team, and unclaimed or claimed by me
      --mission string        filter by mission_id
      --page int              page number, from 1 (with --limit)
      --parent string         only the direct sub-tasks of this task (tsk_…)
      --place string          narrow --meta names to one place: repo, project, org or a scope label (project:acme-hub)
      --project string        only tasks of this project (prj_ id or name)
      --read-only             refuse writes (also LORE_READ_ONLY=1)
      --series string         only the instances of this recurrence series (rcs_…); add --all for closed ones
      --sort stringArray      sort by a task field, urgency, time_spent or elapsed: <key>, <key>:asc or <key>:desc (repeatable; ties keep the default order)
      --status string         filter: todo | in_progress | done | cancelled | blocked (empty = default active set, see --all)
      --store string          only tasks of this store and its folders, <store>/<folder> (default every attached store) (also --to)
      --top                   only top-level tasks
      --under string          only the whole subtree under this task (tsk_…)
      --updated-by string     only rows this actor changed last (act_ id, or unknown)
      --view string           apply a saved task view (name or tvw_ id; lore task view list)
      --where stringArray     filter on a task field: status:todo,in_progress priority>=high due_at<2026-12-01 (= != ~= > >= < <= ? !?; repeatable, all must match)
      --worked-by string      only tasks with time by this actor (@me, act_ id, key or name); add +agents for their agents too
      --worked-since string   only tasks with time on or after this day (YYYY-MM-DD or a date phrase); TIME shows that range
      --worked-until string   only tasks with time on or before this day; TIME shows that range
```
<!-- /help -->

### `lore task show`

<!-- help: task show -->
Show task details

```text
Usage:
  lore task show --id <id>

Examples:
  # show as JSON
  lore task show --id tsk_<id> --json

Flags:
      --expand        fill in ${var:…}, ${res:…}, ${row:…} and ${env:…} references; secrets stay masked
      --from string   the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string     the task id (tsk_…) (required)
      --json          print the result (or the error) as JSON
      --read-only     refuse writes (also LORE_READ_ONLY=1)
      --relations     show every relation, both directions
      --signals       show the claim as seen now (holder, token prefix, expires, renewed_seq)
      --tree          also print the sub-task tree
      --who           who created and last changed it (and, on the writing machine, with which session)
      --why           explain the urgency score term by term
```
<!-- /help -->

### `lore task done`

<!-- help: task done -->
Mark a task done (with the code that finished it)

```text
Usage:
  lore task done --id <id>

Examples:
  # done with a lesson
  lore task done --id tsk_<id> --pr 412 --lesson "invite tokens expire in 48h"

Flags:
      --children string          open sub-tasks: done | cancel them in the same write (required when there are any)
      --commit string            the commit that finished the task
      --force                    close even with unticked checklist items
      --from string              the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string                the task id (tsk_…) (required)
      --json                     print the result (or the error) as JSON
      --lesson string            save a lesson learned (a memory pointing at the task)
      --no-lesson                skip the lesson reminder
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --pr int                   the pull request that finished the task
      --read-only                refuse writes (also LORE_READ_ONLY=1)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --tick-all                 unticked checklist items: tick them in the same write
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task merged`

<!-- help: task merged -->
Record that a done task's work reached the default branch

```text
Usage:
  lore task merged --id <id>

Examples:
  # mark merged
  lore task merged --id tsk_<id>

Flags:
      --from string   the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string     the task id (tsk_…) (required)
      --json          print the result (or the error) as JSON
      --read-only     refuse writes (also LORE_READ_ONLY=1)
      --repo string   scope to a specific repo (mount_name or rep_id)
      --yes           answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task cancel`

<!-- help: task cancel -->
Cancel a task

```text
Usage:
  lore task cancel --id <id>

Examples:
  # cancel with a reason
  lore task cancel --id tsk_<id> --reason obsolete

Flags:
      --children string           open sub-tasks: cancel | done them in the same write (required when there are any)
      --id string                 the task id (tsk_…) (required)
      --json                      print the result (or the error) as JSON
      --not-a-secret              keep a detected secret as a false positive (needs --not-a-secret-why; --yes without a terminal)
      --not-a-secret-why string   why the detected text is not a secret (with --not-a-secret; this command's --reason means something else)
      --read-only                 refuse writes (also LORE_READ_ONLY=1)
      --reason string             close reason: cancelled (default) | duplicate | wont_do | obsolete | stale
      --secret-ref stringArray    replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored           replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --yes                       answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore mission add`

<!-- help: mission add -->
Add a new mission

```text
Usage:
  lore mission add --title <title>

Examples:
  # add a mission
  lore mission add --title "Ship the invite flow" --target 2026-12-31

Flags:
      --approvers stringArray    only these people (@handle or act_…, comma separated) may approve the mission's gates
      --body string              longer description
      --json                     print the result (or the error) as JSON
      --key string               idempotency key: a re-run with the same key adds nothing
      --meta stringArray         set metadata: key=value, key:type=value, project:key=value (repeatable)
      --meta-json stringArray    set a JSON value: key=<json>, key=@file.json or key=- for stdin (repeatable)
      --meta-stdin string        read the value of this key from stdin (keeps it out of shell history)
      --no-layer                 on a code branch with its own notes (a branch layer), write this row to the shared notes instead
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --plan string              plan_id (pln_*) this mission carries out
      --project string           the project (prj_ id or name; default the repo's one project)
      --read-only                refuse writes (also LORE_READ_ONLY=1)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --starts-at string         when the mission's work starts (YYYY-MM-DD or a date phrase)
      --target string            target completion date (YYYY-MM-DD or a date phrase: eom, next fri, in 2w, …)
      --title string             the mission title (several words are joined) (required)
      --to string                where the row is written: a name from .lore/stores.yaml, me, <store>/<folder>, or repo (this repo's .lore/data); default: the store folder this repo is linked to (where its reads come from), else the repo (also --store)
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore mission status`

<!-- help: mission status -->
The whole mission at a glance: ready / waiting / gated / claimed / expired / blocked / done

```text
Usage:
  lore mission status --id <id>

Examples:
  # as JSON
  lore mission status --id msn_<id> --json

Flags:
      --id string   the mission id (msn_…) (required)
      --json        print the result (or the error) as JSON
      --read-only   refuse writes (also LORE_READ_ONLY=1)
```
<!-- /help -->

### `lore mission apply`

<!-- help: mission apply -->
Create a mission and its tasks from a YAML plan; a re-run adds nothing

```text
Usage:
  lore mission apply --file <file>

Examples:
  # apply a plan file
  lore mission apply --file invite.yaml

Flags:
      --dry-run                  show what would be written; write nothing
      --file string              the YAML plan file (required)
      --json                     print the result (or the error) as JSON
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --read-only                refuse writes (also LORE_READ_ONLY=1)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

## Agent coordination

### `lore agent start`

<!-- help: agent start -->
Register an agent actor for this session and print its environment; --tool: record a tool session's details (session hook)

```text
Usage:
  lore agent start

Examples:
  # start a labelled agent
  eval "$(lore agent start --label agent-frontend --owner @alice | tail -1)"
  # from the tool's SessionStart hook
  lore agent start --tool claude_code --hook-stdin

Flags:
      --hook-stdin       session hook: read the tool's hook JSON from stdin
      --json             print the result (or the error) as JSON
      --label string     the agent's label (one actor per label), e.g. agent-frontend
      --model string     session hook: the model the tool reports (never guessed)
      --owner string     the owning person (@handle); default: you
      --session string   session hook: the tool's own session id
      --tool string      session hook: the tool's slug (claude_code, codex, …); records details only
      --yes              answer yes to the confirmation without a terminal
```
<!-- /help -->

Inside a coding tool that names its session (Codex, Claude Code, OpenCode and others), `lore agent start` binds that tool session to the agent: every later command of the session, each one a new shell, writes as the agent without `LORE_ACTOR`, and `lore whoami` says `from: lore agent start in this <tool> session`. Another session of the tool stays `<you> via <tool>`, and `LORE_ACTOR` or `LORE_HUMAN=1` still win. The binding belongs to the person who started the agent: when the same tool session works in a repo where lore answers with another identity (another person, your personal setup, another org), its commands there stay `<that identity> via <tool>`. Started with `LORE_ACTOR` set, or with no stable identity, `lore agent start` binds nothing and prints the prefix instead.

### `lore agent stop`

<!-- help: agent stop -->
End the agent this coding-tool session was bound to by `lore agent start`: its next commands are yours again

```text
Usage:
  lore agent stop

Examples:
  # inside the coding tool, when the agent's work is done
  lore agent stop

Flags:
      --json   print the result (or the error) as JSON
      --yes    answer yes to the confirmation without a terminal
```
<!-- /help -->

The tool's session-end hook (`lore setup --agent-hooks` installs it) ends the binding too.

### `lore task claim`

<!-- help: task claim -->
Claim a task (or coordinate a mission) on the signals ref, with a lease

```text
Usage:
  lore task claim --id <id>

Examples:
  # claim with owned paths
  lore task claim --id tsk_<id> --owns src/routes/invite/

Flags:
      --coordinate         take a coordinator lease on a parent with open sub-tasks
      --from string        the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string          the task or mission id (tsk_…, msn_…) (required)
      --json               print the result (or the error) as JSON
      --owns stringArray   paths this claim owns (directory prefixes ending in / or exact files)
      --push               push the claim now to the remote that shares it (this code repo's refs/lore/signals, or a linked store's signals ref); without it a claim is refused and nothing is written (LORE_PUSH_CLAIMS=1 asks for every claim of the shell or agent)
      --read-only          refuse writes (also LORE_READ_ONLY=1)
      --strict             refuse instead of warning when --owns overlaps another claim
      --yes                answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task next`

<!-- help: task next -->
Show the next ready task and why it is next (resume-first, leaves only, dependencies, gates, urgency); --claim takes it

```text
Usage:
  lore task next

Examples:
  # see what is next (writes nothing)
  lore task next --mission msn_<id> --why

Flags:
      --claim              claim the task shown (resume the one you hold); without it task next only shows it and writes nothing
      --dry-run            rank and explain in the old form, never claiming even with --claim (nothing written)
      --json               print the result (or the error) as JSON
      --mission string     only tasks of this mission
      --owns stringArray   paths the claim owns
      --push               with --claim: push the claim now to the remote that shares it (this code repo's refs/lore/signals, or a linked store's signals ref); without it a claim is refused and nothing is written (LORE_PUSH_CLAIMS=1 asks for every claim of the shell or agent)
      --read-only          refuse writes (also LORE_READ_ONLY=1)
      --repo string        only tasks of this repo (a repo name of the group)
      --role string        plan role (e.g. coordinator)
      --store string       rank the tasks of this org's store, <org> or <org>/<folder>, from any folder (each claim lands on its folder's store signals ref); from the home folder --setup <setup> ranks that setup's org store (also --to)
      --why                explain the urgency score term by term
      --yes                answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task heartbeat`

<!-- help: task heartbeat -->
Renew your claim's lease (alive, not progress); no --push: it renews only what your pushed claim published, on the same remote

```text
Usage:
  lore task heartbeat [--id <id>]

Examples:
  # renew one claim
  lore task heartbeat --id tsk_<id>

Flags:
      --daemon      keep renewing until the claim ends or the parent exits
      --id string   the claimed task (tsk_…); leave out to renew every claim of this session
      --json        print the result (or the error) as JSON
      --read-only   refuse writes (also LORE_READ_ONLY=1)
      --yes         answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task release`

<!-- help: task release -->
Give back a claim you hold; no --push: it pushes only to clear what your pushed claim published (a claim never pushed is on no remote, and nothing is pushed)

```text
Usage:
  lore task release --id <id>

Examples:
  # release
  lore task release --id tsk_<id>

Flags:
      --from string   the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string     the task id (tsk_…) (required)
      --json          print the result (or the error) as JSON
      --read-only     refuse writes (also LORE_READ_ONLY=1)
      --yes           answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task note`

<!-- help: task note -->
Record a progress note on a task (a live row; your next `lore sync` or `git push` sends it)

```text
Usage:
  lore task note --id <id> --text <text>

Examples:
  # a checkpoint note
  lore task note --id tsk_<id> --text "route + loader done, form next"

Flags:
      --everywhere               with --to me: file the note under everywhere/ (loads in every repo)
      --force-org                write even though LORE_ORG or lore org use disagrees with a store link
      --from string              the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string                the task id (tsk_…) (required)
      --json                     print the result (or the error) as JSON
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --read-only                refuse writes (also LORE_READ_ONLY=1)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --text stringArray         the note (several words are joined) (required)
      --to string                where the row goes: repo | <org> | <org>/<folder> | me | me/<org>
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task revoke`

<!-- help: task revoke -->
Drop the current claim on a task (human override; the holder is fenced out)

```text
Usage:
  lore task revoke --id <id>

Examples:
  # revoke
  lore task revoke --id tsk_<id>

Flags:
      --from string   the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string     the task id (tsk_…) (required)
      --json          print the result (or the error) as JSON
      --push          push the revoke now to the remote that shares it (this code repo's refs/lore/signals, or a linked store's signals ref); without it a revoke of a claimed task there is refused (LORE_PUSH_CLAIMS=1 asks for every one)
      --read-only     refuse writes (also LORE_READ_ONLY=1)
      --yes           answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore task reassign`

<!-- help: task reassign -->
Assign a task to someone else, dropping any claim (human override); --from reassigns every open task of a person as one batch

```text
Usage:
  lore task reassign [--id <id>]

Examples:
  # offboarding
  lore task reassign --from @bob --assign @alice --yes

Flags:
      --assign string            the new assignee (@handle)
      --from string              reassign every open task of this person
      --id string                the task id (tsk_…); leave out with --from
      --json                     print the result (or the error) as JSON
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --push                     push the dropped claim now to the remote that shares it (this code repo's refs/lore/signals, or a linked store's signals ref); without it a reassign of a claimed or revoked task there is refused (LORE_PUSH_CLAIMS=1 asks for every one)
      --read-only                refuse writes (also LORE_READ_ONLY=1)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore gate request`

<!-- help: gate request -->
Put a gate on a task (agents stop at it until a person approves)

```text
Usage:
  lore gate request --id <id>

Examples:
  # request a gate
  lore gate request --id tsk_<id>

Flags:
      --from string   the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string     the task id (tsk_…) (required)
      --json          print the result (or the error) as JSON
      --yes           answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore gate approve`

<!-- help: gate approve -->
Approve a gate (a person on the roster, from the identity file, never an agent)

```text
Usage:
  lore gate approve --id <id>

Examples:
  # approve
  lore gate approve --id tsk_<id>

Flags:
      --from string   the source of the id: repo | <org> | <org>/<folder> (also --store)
      --id string     the task id (tsk_…) (required)
      --json          print the result (or the error) as JSON
      --yes           answer yes to the confirmation without a terminal
```
<!-- /help -->

Who may approve: any person (human) on the org's roster, never an agent. A mission's `approvers:` list narrows it to the people listed.

### `lore hold claim`

<!-- help: hold claim -->
Hold a resource exclusively (same lease, token and renew as a task claim)

```text
Usage:
  lore hold claim --name <name>

Examples:
  # hold a test suite
  lore hold claim --name full-suite --ttl 30m

Flags:
      --json           print the result (or the error) as JSON
      --name string    the resource to hold (a test suite, a staging slot) (required)
      --on string      project (the project's signals ref, the default) or machine
      --push           push the hold now to the remote that shares it (this code repo's refs/lore/signals, or a linked store's signals ref); without it a hold is refused and nothing is written (LORE_PUSH_CLAIMS=1 asks for every hold of the shell or agent)
      --store string   hold it on this org store folder's signals ref, <org>/<folder> (or <org> when it has one folder), from any folder; without it the code repo's signals ref (outside a code repo: the store clone here, or the --setup's org store)
      --ttl duration   how long the hold lasts (default: lease.ttl)
      --yes            answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore hold release`

<!-- help: hold release -->
Release a resource you hold; no --push: it pushes only to clear what your pushed hold published (a hold never pushed is on no remote, and nothing is pushed)

```text
Usage:
  lore hold release --name <name>

Examples:
  # release a hold
  lore hold release --name full-suite

Flags:
      --json           print the result (or the error) as JSON
      --name string    the resource to release (required)
      --store string   release the hold taken on this org store folder, <org>/<folder> (or <org> when it has one folder), from any folder
      --yes            answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore handoff add`

<!-- help: handoff add -->
Leave a handoff for someone (shows in their inbox)

```text
Usage:
  lore handoff add

Examples:
  # hand work over
  lore handoff add --for @agent-frontend --task tsk_31 --body "form is half done"

Flags:
      --body string              the handoff text
      --for string               who the handoff is for (@handle, stable key, display name or act_ id)
      --json                     print the result (or the error) as JSON
      --meta stringArray         set metadata: key=value, key:type=value, project:key=value (repeatable)
      --meta-json stringArray    set a JSON value: key=<json>, key=@file.json or key=- for stdin (repeatable)
      --meta-stdin string        read the value of this key from stdin (keeps it out of shell history)
      --no-layer                 on a code branch with its own notes (a branch layer), write this row to the shared notes instead
      --not-a-secret             keep a detected secret as a false positive (needs --reason; --yes without a terminal)
      --project string           the project (prj_ id or name; default the repo's one project)
      --read-only                refuse writes (also LORE_READ_ONLY=1)
      --reason string            why the detected text is not a secret (with --not-a-secret)
      --secret-ref stringArray   replace detected secrets with this vault reference (<manager>://<locator>; repeat once per finding)
      --secret-unstored          replace every detected secret with ${secret:unstored} and add a store-then-rotate task
      --store string             where the row is written: a name from .lore/stores.yaml, me, <store>/<folder>, or repo (this repo's .lore/data); default: the store folder this repo is linked to (where its reads come from), else the repo
      --task string              the task it is about (its mission is recorded too)
      --to string                deprecated alias of --for
      --yes                      answer yes to the confirmation without a terminal
```
<!-- /help -->

### `lore inbox`

<!-- help: inbox -->
What needs you: assignments, handoffs, gates, expired claims, blocked tasks, findings

```text
Usage:
  lore inbox
  lore inbox <command>

Examples:
  # recent items
  lore inbox --since 2h

Available Commands:
  show        What needs you: assignments, handoffs, gates, expired claims, blocked tasks, findings

Flags:
      --ack              mark everything shown as seen
      --everywhere       read every store this machine knows, from any folder: your personal store and every org setup's stores; each row names its place, a store that cannot be read is named and skipped
      --json             print the result (or the error) as JSON
      --since duration   only items newer than this (e.g. 2h)
```
<!-- /help -->

## Other row kinds (team flags)

`lore memory add`, `lore rule add`, `lore decision add` (and the other `add` commands of shared kinds) accept the same team flag:

| Flag | Meaning |
|---|---|
| `--to <store>\|<store>/<folder>\|me` | which store the row is written to: a name from `.lore/stores.yaml`, one folder of it, or your personal store (default: this repo) |

Whether a row is live (seen by everyone at once, whatever branch they are on) depends on its kind, not on a flag: tasks, missions, handoffs and comments are live; rules, decisions and memories travel with the code (`live.defaults.<kind>` below). To send one rule to `main` now, use `lore sync promote --ids <id> --to main`.

## Environment variables

<!-- ds:block id=sync-env-pe9vvf3f -->
<!-- ds:block id=team-env-actor-6rnbrdhr -->
<!-- ds:block id=team-env-org-z6mz7n3q -->
| Variable | Effect |
|---|---|
| `LORE_ORG` | choose the org entry for this shell or one command (rule 1 of org resolution); the only way, with `lore org use`, to select a staging entry |
| `LORE_ACTOR` | the actor for this session; accepted only for **agent** actors on the org's roster (a human key here is ignored with a warning, and gate approvals never come from it). `lore agent start` prints it; inside a coding tool that names its session it binds the session instead, so the tool's commands need no prefix |
| `LORE_SESSION` | the agent session id recorded on claims; printed by `lore agent start` |
| `LORE_LIVE_AUTOPUSH` | `0` = lore never touches the network on its own (same as `live.autopush: false`); live writes wait locally, coordination writes fail with `E_OFFLINE` |
| `LORE_LIVE` | `0` = no live rows at all in this shell: every row behaves as before live rows existed (an escape hatch for a repo that cannot use them yet) |
| `LORE_LIVE_REMOTE` | the remote that carries `refs/lore/*` (default `origin`; for forks and tests) |
| `LORE_TRACE` | `1` = like `--trace`: print every git command lore runs for live rows and every fetch, push and ls-remote to a store, with timing and the host reached (the setup's ssh alias for a store it owns); `lore check leaks` also prints how its leak index answered (kept, updated, or built in full and why) and how many row files it read, and whether its secret rules were kept or read from the open stores (why, and how long) |
| `LORE_RIDE_ACTIVE` | set by lore itself while it makes a ride-along commit, so its own hooks do not run again; never set it by hand |
| `LORE_NOW` | a fixed clock (RFC 3339), read only by test builds (`-tags loretest`); release binaries ignore it |

## Config keys

All keys live in `~/.lore/config.yaml` (mode 0600; `lore config check` validates it and names every problem). Keys under `live`, `lease`, `agents` and `merge_check` may also be set inside one `orgs[]` entry to override the top level for that org. A team suggests its org entry in its store's `<org_folder>/lore-org.yaml` ([its keys](../reference/config.md#org_folderlore-orgyaml)); where rows go in client repos is the team's `routing.client_repos` policy (`lore policy set --key routing.client_repos --value <kind>=<target> --to <store>/org --yes`), whose value wins over a looser personal `defaults.client_repos`.

<!-- ds:block id=team-config-defaults-amp24fsn -->
<!-- ds:block id=team-live-kinds-88j26q7s -->
| Key | Default | Meaning |
|---|---|---|
| `identity.key`, `identity.name` | — | your identity in repos that match no org, once orgs exist |
| `personal.store` | `local` | `local` (`~/.lore/personal`) or the git URL of your own private store |
| `orgs[].name` | — | the entry's name; also the `--to <name>` target |
| `orgs[].identity.key`, `.name`, `.handle` | — | who you are in this org (`human:<email there>`), required when the entry resolves |
| `orgs[].stores[].url` | — | a store repo (must hold `lore-store.yaml`) |
| `orgs[].stores[].branch` | `main` | the store branch this entry uses; no `/`. Not the store's default branch = a staging entry |
| `orgs[].stores[].org_folder` | — | on exactly one store: the folder with the roster, teams and company rules (`.` = the store root) |
| `orgs[].stores[].name` | the url's repo name without `.git` | the store's short name in store list, output, store arguments and `<store>/<folder>` targets; two stores of one org may not share one |
| `orgs[].own` | — | URL patterns of the org's own repos (`*` one path segment, `**` any depth) |
| `orgs[].repos` | — | URL patterns of client repos |
| `orgs[].defaults.client_repos.<kind>` | tasks, memories, plans and every other kind of note: the linked project | where a row goes in a client repo without `--to`: `repo`, `<org>` or `<org>/<folder>`; rules and decisions by an agent or without a terminal always need `--to`; a comment without `--to` goes to the store of the row it is on |
| `orgs[].agent_details` | `internal` | `client` keeps agent work notes in the client repo |
| `live.defaults.<kind>` | tasks, missions, handoffs, comments: `true`; rules, decisions, memories: `false` | which kinds are live |
| `live.max_age` | `7d` | an open live row is copied to `main` this often while it differs |
| `live.fetch_ttl` | `5m` | a read fetches at most this often, a write at most every 60 seconds; `lore sync` always fetches, once per remote |
| `live.autopush` | `false` | `true` pushes each live write at once; unset, they go on `lore sync` or your own `git push` |
| `live.compact_after` | `1000` | commits on a live ref before automatic compaction |
| `live.remote` | `origin` | the remote for `refs/lore/*` |
| `lease.ttl` | `20m` | how long a claim lasts without a heartbeat |
| `lease.renew_every` | `5m` | heartbeat interval; also how long a reader must see an unchanged renewal before calling a claim expired |
| `lease.grace` | `2m` | extra time after `expires` before a claim counts as expired |
| `lease.push_retries` | `5` | fewest retries of a push that lost a race; lore keeps retrying with random waits for about 15 s in all |
| `agents.max_claims_per_agent` | `1` | claims one agent session may hold at once; a person's claims count per worktree; may only lower the team policy of the same name (`lore policy set --key agents.max_claims_per_agent --value <n>`) |
| `agents.max_attempts` | `3` | holders a task may have before it becomes `blocked` |
| `merge_check.adapter` | `none` | `github` asks `gh` whether a done task's pull request merged |
| `default_branch` | from `origin/HEAD` | override the default branch |
| `repo_orgs.<project-id>` | — | written by `lore org use`: this machine's org choice for one project |
| `link_index.max_age` | `1h` | how old a cached link index may be when the store cannot be read; past it a repo linked only by its remote is not linked, and its reads name the folder as `link unknown ...; not searched` |
| `untrusted_hosts` | — | hostname patterns of client-owned machines; `lore doctor` warns when stores are configured there |
| `access` | — | this machine's way to canonical store urls: items of `url` (the prefix shared config uses) and `via` (yours, such as an ssh alias), applied as `-c url.<via>.insteadOf=<url>` to each git call that reaches the store (fetch, push, ls-remote), never to a read of the clone |

## Error codes and exit statuses

Agents and scripts can branch on the exit status without parsing text. These numbers are a contract: they are never renumbered. Every other error exits 1.

<!-- ds:block id=team-exit-codes-eqpyx54h -->
<!-- errors -->
| Code | Exit status | Meaning |
|---|---|---|
| `E_NO_WORK` | 10 | no ready task |
| `E_CONTENDED` | 11 | every claim attempt lost a race; retry after a short wait |
| `E_LOST_CLAIM` | 12 | your claim is no longer held; stop work on this task |
| `E_CANCELLED` | 13 | a person cancelled the task while you held it |
| `E_REASSIGNED` | 14 | a person reassigned the task while you held it |
| `E_OFFLINE` | 15 | the remote could not be reached; nothing was queued |
| `E_AMBIGUOUS_ID` | 16 | the id exists in two loaded sources; name one with --from |
| `E_ORG_AMBIGUOUS` | 17 | two org entries match this repo at the same rule |
| `E_ORG_DISAGREES` | 17 | the selected org differs from the store link |
| `E_LINK_UNKNOWN` | 18 | lore cannot tell whether this repo is a client repo |
| `E_NOT_A_STORE` | 19 | the repo or url is not a lore store |
| `E_LEAK_BLOCKED` | 19 | the write would put internal content where the client can read it |
| `E_CYCLE` | 19 | the write would create a cycle |
| `E_OLD_LORE` | 19 | this lore binary is below the project's min_lore_version or does not know one of its features; run lore upgrade (reads still work) |
| `E_CONFIG_INVALID` | 20 | a config file failed validation |
| `E_REFUSED` | 23 | a fixed lore rule refuses this; the message names the rule and what to do instead |
<!-- /errors -->

## Related

- [Concepts](concepts.md): the words these commands use (live row, landing, store, link).
- [How it works](how-it-works.md): what each command does in git.
- [Agents](agents.md): the claim, renew and done loop for coding agents.
- [Identity and stores](identity-and-stores.md), [Team profiles](profiles.md) and [Setups from the command line](setup-cli.md).
- [Troubleshooting](troubleshooting.md) and [Error codes and exit statuses](../reference/errors.md).
- [Full CLI reference](../reference/cli-commands.md): every command and flag.
