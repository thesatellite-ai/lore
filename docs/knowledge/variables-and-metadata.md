# Variables and metadata

**In short:** a variable is one named value (a host name, a number of minutes) that notes point at with `${var:<name>}`, so you change it in one place and every note shows the new value. Metadata is a set of extra fields on any row (`client=acme`, `cost_hours=3`) that you can filter, export and check. `lore vars` manages the first, `lore meta` the second.

## What they are and when you want them

Use a **variable** when the same fact appears in several notes and will change: the API host, a port, the number of minutes a cache lives. The note keeps the text `${var:api_host}`; `lore show --id <id> --expand` fills in today's value. Renaming a variable keeps the old name as an alias, so notes written with the old name still resolve. Variables never hold secrets: for a password use the `secret_ref` type, which holds only a vault locator.

Use **metadata** when you want to sort or count rows by something lore has no field for: which client a task is for, how many hours it cost, a billing plan. Any row (task, memory, decision, resource, and a person or team on an org's roster) can carry metadata. The first time you set a key, lore adds it to the repo's key registry with the type it saw; you can also declare a key up front with a fixed list of allowed values, so a typo is refused instead of saved.

| | Variables | Metadata |
|---|---|---|
| What it is | one named value, its own row (`var_…`) | key=value pairs on another row |
| Where it is used | `${var:<name>}` inside any text field | filters (`--where`), `meta get`, `meta export`, `lore sql` |
| Types | text, number, url, dns, ip, cidr, email, date, datetime, duration, secret_ref | text, number, bool, date, datetime, list, json and more |
| Commands | `lore vars set · list · show · rename · rm · where` | `lore meta set · get · unset · keys · add · edit · rename · export · import · lint · history · …` |

## Before you start

- A repo with lore set up: see [Your first project](first-project.md).
- Run every command inside the repo. Variables and metadata keys are written to the repo's store (`.lore/data`) unless you pass `--to` with another place; in a repo linked to a store folder (`lore org link`) they go to that folder by default, like every other write with no `--to`.

## Step 1 — Set a variable

`lore vars set --name <name> --value <value>` adds a variable, or changes its value if it already exists in that place. `--type` checks the value (a `dns` value must be a host name, a `number` a number); the default type is `text`. Names are snake_case.

<!-- example: meta#vars-set -->
```console
# alice, in website
$ lore vars set --name api_host --value api.example.com --type dns --description 'The shop API the website reads'
lore: wrote ~/work/website/.lore/data/vars/var_7a67…9504.json
Added var_…9504 api_host = api.example.com (dns) in repo (not shareable: clients see ${var:<name>}).
$ lore vars set --name cache_minutes --value 5 --type number
lore: wrote ~/work/website/.lore/data/vars/var_2ad3…f891.json
Added var_…f891 cache_minutes = 5 (number) in repo (not shareable: clients see ${var:<name>}).
$ lore vars list
NAME	VALUE	TYPE	WHERE
cache_minutes	5	number	repo
api_host	api.example.com	dns	repo
$ ls .lore/data/vars | wc -l
2
```
<!-- /example -->

Each variable is one row file under `.lore/data/vars`, so it is committed and shared like every other note.

## Step 2 — Use it in a note

Write `${var:<name>}` anywhere in a text field. `lore show --id <id>` prints the text as written; `--expand` fills in the values and lists every reference it resolved.

<!-- example: meta#vars-use -->
```console
# alice, in website
$ lore memory add --body 'Products come from ${var:api_host} and are cached for ${var:cache_minutes} minutes'
lore: wrote ~/work/website/.lore/data/memories/mem_162d…9666.json
✓ mem_162d…9666
  scope: [project]
$ lore show --id mem_162d…9666
mem_162d…9666  memories  repo
  body: Products come from ${var:api_host} and are cached for ${var:cache_minutes} minutes
  created_by_actor_id: act_54fe…28f2
  kind: retrieved
  project_id: prj_05e9…4603
  source_kind: manual
  trust_score: 0.5
  tx_at: 2026-11-02T10:00:00.000000001Z
created 2026-11-02T10:00:25Z by alice · updated 2026-11-02T10:00:25Z by alice
$ lore show --id mem_162d…9666 --expand
mem_162d…9666  memories  repo
  body: Products come from api.example.com and are cached for 5 minutes
  created_by_actor_id: act_54fe…28f2
  kind: retrieved
  project_id: prj_05e9…4603
  source_kind: manual
  trust_score: 0.5
  tx_at: 2026-11-02T10:00:00.000000001Z
created 2026-11-02T10:00:25Z by alice · updated 2026-11-02T10:00:25Z by alice
references:
  ${var:api_host}  api.example.com  (var_7a67…9504)
  ${var:cache_minutes}  5  (var_2ad3…f891)
```
<!-- /example -->

## Step 3 — Change the value once

Set the variable again with `lore vars set --name <name> --value "<new value>"`. Every note that points at it shows the new value the next time it is expanded; no note is rewritten. The type stays what it was. [Try it](#try-it) below shows this step with real output.

## Step 4 — Rename a variable

`lore vars rename --id <old> --new-name <new>` changes the name and keeps the old one as an alias, so the memory written with `${var:api_host}` still resolves. `lore vars where --id <name>` lists every place that defines the name (the repo, a store folder, your personal store); the nearest definition wins.

<!-- example: meta#vars-rename -->
```console
# alice, in website
$ lore vars rename --id api_host --new-name shop_api_host
lore: wrote ~/work/website/.lore/data/vars/var_7a67…9504.json
✓ renamed variable api_host → shop_api_host (old name kept as an alias) (var_…9504)
$ lore vars list
NAME	VALUE	TYPE	WHERE
cache_minutes	10	number	repo
shop_api_host	api.example.com	dns	repo
$ lore show --id mem_162d…9666 --expand
mem_162d…9666  memories  repo
  body: Products come from api.example.com and are cached for 10 minutes
  created_by_actor_id: act_54fe…28f2
  kind: retrieved
  project_id: prj_05e9…4603
  source_kind: manual
  trust_score: 0.5
  tx_at: 2026-11-02T10:00:00.000000001Z
created 2026-11-02T10:00:25Z by alice · updated 2026-11-02T10:00:25Z by alice
references:
  ${var:api_host}  api.example.com  (var_7a67…9504)
  ${var:cache_minutes}  10  (var_2ad3…f891)
$ lore vars where --id shop_api_host
NAME	VALUE	TYPE	WHERE
shop_api_host	api.example.com	dns	repo
```
<!-- /example -->

## Step 5 — Remove a variable

`lore vars rm --id <name> --yes` removes it and keeps a tombstone. A note that still points at it is left as written: `--expand` prints the reference as `dangling`, so you can find and fix it.

<!-- example: meta#vars-rm -->
```console
# alice, in website
$ lore vars rm --id cache_minutes --yes
lore: wrote ~/work/website/.lore/data/vars/var_2ad3…f891.json
✓ removed variable cache_minutes (var_…f891) from repo
$ lore vars list
NAME	VALUE	TYPE	WHERE
shop_api_host	api.example.com	dns	repo
$ lore show --id mem_162d…9666 --expand
mem_162d…9666  memories  repo
  body: Products come from api.example.com and are cached for ${var:cache_minutes} minutes
  created_by_actor_id: act_54fe…28f2
  kind: retrieved
  project_id: prj_05e9…4603
  source_kind: manual
  trust_score: 0.5
  tx_at: 2026-11-02T10:00:00.000000001Z
created 2026-11-02T10:00:25Z by alice · updated 2026-11-02T10:00:25Z by alice
references:
  ${var:api_host}  api.example.com  (var_7a67…9504)
  ${var:cache_minutes}  dangling  no such target; left as written
```
<!-- /example -->

## Step 6 — Put metadata on a row

`lore meta set --id <id> --pair key=value` sets one field. Add a type with `key:type=value` (here `cost_hours:number=3`); without one a new key is `text`, except the two keys lore reads itself: `fact_evidence` starts as a list and `fact_verified_at` as a date ([facts about code that go stale](rules-memories-decisions.md)). The first use of a key adds it to the repo's registry and the output says so. `lore meta get --id <id>` lists a row's fields. Commands that add rows take `--meta key=value` too (`lore task add --title 'Fix it' --meta client=acme`).

<!-- example: meta#meta-set -->
```console
# alice, in website
$ lore task add --title 'Fix the Safari checkout button'
lore: wrote task_lists/tlt_c0f3…b5b8 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/task_lists/tlt_c0f3…b5b8.json is unchanged)
lore: wrote tasks/tsk_76bd…3f10 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_76bd…3f10.json is unchanged)
✓ tsk_76bd…3f10 — Fix the Safari checkout button [medium]
  created tasklist tlt_c0f3…b5b8 "default" for tasks added without --tasklist
lore live: (live, kept here: `lore sync` or your next `git push` sends live writes; `lore config set --key live.autopush --value true` sends each write at once)
$ lore meta set --id tsk_76bd…3f10 --pair client=acme
lore: wrote meta_keys/mky_d431…313a on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/meta_keys/mky_d431…313a.json is unchanged)
lore: wrote tasks/tsk_76bd…3f10 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_76bd…3f10.json is unchanged)
tasks tsk_…3f10: set client = acme
new keys in repo: client (text)
$ lore meta set --id tsk_76bd…3f10 --pair cost_hours:number=3
lore: wrote meta_keys/mky_b4f4…a5b0 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/meta_keys/mky_b4f4…a5b0.json is unchanged)
lore: wrote tasks/tsk_76bd…3f10 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_76bd…3f10.json is unchanged)
tasks tsk_…3f10: set cost_hours = 3
new keys in repo: cost_hours (number)
$ lore meta get --id tsk_76bd…3f10
client	acme
cost_hours	3
```
<!-- /example -->

`lore meta keys` lists every key the repo knows, its type and how many rows use it:

<!-- example: meta#meta-keys -->
```console
# alice, in website
$ lore meta keys
KEY	SCOPE	TYPE	ROWS	VALUES
client	repo	text	1	
cost_hours	repo	number	1	
```
<!-- /example -->

## Step 7 — Declare a key with allowed values

`lore meta add --name <name> --type <type>` declares a key before anyone uses it. `--values` gives a closed list and `--strict` turns a wrong value into a refusal (without `--strict` it is a warning). `--description` says what the key means, `--sensitive` hides its values from agents, render and lists, and `--internal` keeps it out of client repos. A key name is snake_case and not one of lore's own words: `id`, `meta`, a name starting with `_`, `mky` or `val`, a type word (`text`, `number`, `date`, …), a level word (`repo`, `project`, `org`) or a column of a lore table (`state`, `status`, `title`, …); the refusal (`E_META_RESERVED`) lists them all and names a name that passes (`item_state`). Allowed values are snake_case too (a-z, 0-9 and _, starting with a letter); a value such as `atlas-feeds` is refused with the corrected flag (`use --values atlas_feeds,raw`). Registering a name that another place this repo reads already holds (the store's own registry and one of its folders) works, but warns and names both definitions: a row that sees both needs the definition named (`mky_<id>=value` or a scope form), or `meta set` answers `E_META_AMBIGUOUS`.

<!-- example: meta#meta-add -->
```console
# alice, in website
$ lore meta add --name priority_band --type text --strict --values low,normal,urgent --description 'How fast the client needs it'
lore: wrote 4 row file(s) in ~/work/website/.lore/data
added mky_…7ab0 priority_band (text, strict, values low, normal, urgent) to this repo (not internal)
$ lore meta set --id tsk_76bd…3f10 --pair priority_band=urgent
lore: wrote tasks/tsk_76bd…3f10 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_76bd…3f10.json is unchanged)
tasks tsk_…3f10: set priority_band = urgent
$ lore meta set --id tsk_76bd…3f10 --pair priority_band=asap
ERROR: [E_META_VALUE] "asap" is not an allowed value of priority_band; allowed: low, normal, urgent
  hint: lore meta value add --key priority_band --value <value>
(exit 20)
```
<!-- /example -->

The refusal names the allowed values and the command that adds a new one (`lore meta value add --key priority_band --value <value>`).

## Step 8 — Set a field on many rows at once

`--where key=value` picks every row whose metadata matches (repeat it to AND several). Run it with `--dry-run` first to see the rows (on one row, `lore meta set --id <id> --pair key=value --dry-run` checks the row, its kind and every key name as the write does and writes nothing); the real run is one batch you can undo with `lore batch undo`. `lore meta export` prints the values as CSV (or JSON lines with `--format json`), ready for a spreadsheet; `lore meta import --file <file>` reads the same shape back as one batch.

<!-- example: meta#meta-where -->
```console
# alice, in website
$ lore task add --title 'Update the footer links' --meta client=acme && lore task add --title 'Add dark mode' --meta client=globex
lore: wrote tasks/tsk_28f8…03df on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_28f8…03df.json is unchanged)
✓ tsk_28f8…03df — Update the footer links [medium]
  on tasklist tlt_c0f3…b5b8 "default" (the default; --tasklist picks another)
lore: wrote tasks/tsk_4c59…6c38 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_4c59…6c38.json is unchanged)
✓ tsk_4c59…6c38 — Add dark mode [medium]
  on tasklist tlt_c0f3…b5b8 "default" (the default; --tasklist picks another)
$ lore meta set --where client=acme --id billing=monthly --dry-run
would set billing on 2 rows (tasks 2): tsk_76bd…3f10, tsk_28f8…03df
dry run: nothing written
$ lore meta set --where client=acme --id billing=monthly --yes
lore: wrote meta_keys/mky_3b62…e913 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/meta_keys/mky_3b62…e913.json is unchanged)
lore: wrote tasks/tsk_76bd…3f10 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_76bd…3f10.json is unchanged)
lore: wrote tasks/tsk_28f8…03df on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_28f8…03df.json is unchanged)
set billing on 2 rows; batch bat_f147…5139 (undo: lore batch undo --id bat_f147…5139)
new keys in repo: billing (text)
$ lore meta export --key client,billing
id,key,value
tsk_76bd…3f10,billing,monthly
tsk_76bd…3f10,client,acme
tsk_28f8…03df,billing,monthly
tsk_28f8…03df,client,acme
tsk_4c59…6c38,client,globex
```
<!-- /example -->

## Step 9 — Rename a value or a key

`lore meta edit --id <key> --rename-value old=new` renames an allowed value; its id stays, so the rows keep pointing at it. `lore meta rename --id <key> --new-name <new>` renames the key itself; `--rewrite-rows` also rewrites the label stored on every row now, in one batch, without changing any value or date. Without it (and for a value rename, which has no `--rewrite-rows`), each row's label catches up on that row's next write (any `meta set`, `meta unset` or edit of the row).

<!-- example: meta#meta-edit -->
```console
# alice, in website
$ lore meta edit --id priority_band --rename-value urgent=asap
lore: wrote ~/work/website/.lore/data/meta_values/val_2537…6bbb.json
priority_band: renamed value val_…6bbb urgent → asap; row labels refresh on each row's next write; no values changed
$ lore meta get --id tsk_76bd…3f10 --key priority_band
priority_band	urgent
$ lore meta keys --key priority_band
KEY	SCOPE	TYPE	ROWS	VALUES
priority_band	repo	text	1	asap, low, normal
```
<!-- /example -->

<!-- example: meta#meta-rename -->
```console
# alice, in website
$ lore meta rename --id client --new-name customer --rewrite-rows
lore: wrote 4 live row(s) on this clone's refs/lore/live (not pushed yet; their files are unchanged)
renamed client → customer in the registry; rewrote 3 row labels (batch bat_b69e…5ed7; labels only, no values or dates changed)
$ lore meta get --id tsk_76bd…3f10
billing	monthly
cost_hours	3
customer	acme
priority_band	urgent
```
<!-- /example -->

## Step 10 — Remove a field, check and look back

`lore meta unset --id <id> --key <key>` removes one field from a row (`--where` removes it from many). `lore meta lint` lists values that do not fit their key and registry problems, and `lore meta history --id <id>` reads the dated changes of a row's metadata from git history.

<!-- example: meta#meta-unset -->
```console
# alice, in website
$ lore meta unset --id tsk_76bd…3f10 --key cost_hours
lore: wrote tasks/tsk_76bd…3f10 on this clone's refs/lore/live (a live row, not pushed yet; ~/work/website/.lore/data/tasks/tsk_76bd…3f10.json is unchanged)
tasks tsk_…3f10: removed cost_hours
$ lore meta get --id tsk_76bd…3f10
billing	monthly
customer	acme
priority_band	asap
```
<!-- /example -->

<!-- example: meta#meta-lint -->
```console
# alice, in website
$ lore meta lint
no metadata problems
```
<!-- /example -->

<!-- example: meta#meta-history -->
```console
# alice, in website
$ lore meta history --id tsk_76bd…3f10
2026-11-02 10:01  alice           client  set acme
2026-11-02 10:01  alice           cost_hours  set 3
2026-11-02 10:02  alice           priority_band  set urgent
2026-11-02 10:02  alice           billing  set monthly
2026-11-02 10:03  alice           cost_hours  unset (was 3)
```
<!-- /example -->

## Try it

After Steps 1 and 2, change `cache_minutes` from 5 to 10 and expand the memory again. The body follows the variable; the stored text never changes.

<!-- example: meta#vars-change -->
```console
# alice, in website
$ lore vars set --name cache_minutes --value 10
lore: wrote ~/work/website/.lore/data/vars/var_2ad3…f891.json
Changed var_…f891 cache_minutes = 10 (number) in repo (not shareable: clients see ${var:<name>}).
$ lore vars show --id cache_minutes
var_2ad3…f891 cache_minutes = 10 (number) in repo
created 2026-11-02T10:00:10Z by alice · updated 2026-11-02T10:00:40Z by alice
$ lore show --id mem_162d…9666 --expand
mem_162d…9666  memories  repo
  body: Products come from api.example.com and are cached for 10 minutes
  created_by_actor_id: act_54fe…28f2
  kind: retrieved
  project_id: prj_05e9…4603
  source_kind: manual
  trust_score: 0.5
  tx_at: 2026-11-02T10:00:00.000000001Z
created 2026-11-02T10:00:25Z by alice · updated 2026-11-02T10:00:25Z by alice
references:
  ${var:api_host}  api.example.com  (var_7a67…9504)
  ${var:cache_minutes}  10  (var_2ad3…f891)
```
<!-- /example -->

## Pitfalls

- **A type is checked on every set.** `--type email` refuses a value that is not an address, with `E_INVALID_INPUT`:

<!-- example: meta#vars-type -->
```console
# alice, in website
$ lore vars set --name support_email --value not-an-email --type email
ERROR: [E_INVALID_INPUT] vars set: "not-an-email" is not a email
(exit 20)
```
<!-- /example -->

- **A value label shown by `meta get` can lag behind a rename.** After `meta edit --rename-value` the registry has the new name at once (`lore meta keys` shows it) while `meta get` still prints the label stored on the row until that row's next write (any `meta set`, `meta unset` or edit of it); after that write the row answers to the new name. For key names, `lore meta rename --rewrite-rows` refreshes every row now.
- **Variables are not secrets.** A value that looks like a password is stopped by the secret check, like any other note. Store the secret in your password manager and keep only its locator in a `secret_ref` variable.
- **`--where` matches metadata keys only.** `--where status=open` is refused with `E_META_UNKNOWN` because `status` is a task field, not a metadata key; the error lists the keys you can use.
- **A removed variable leaves its references dangling.** `lore vars rm` never edits the notes that use it; search for `${var:<name>}` and fix them, or set the variable again.

## Related

- [Rules, memories and decisions](rules-memories-decisions.md): the rows you most often put metadata on.
- [Tasks](../tasks/tasks.md): `--meta` on `lore task add`.
- [Search](search.md): finding rows by text.
- [Comments and tags](comments-and-tags.md): tags are the other way to group rows.
- [Error codes](../reference/errors.md#metadata): every `E_META_*` code.
