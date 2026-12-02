# Rules, memories and decisions

**In short:** a *rule* is an "always" or "never" ("Run the tests before you push"). A *memory* is something you learned ("The client replies faster on WhatsApp than email"). A *decision* is a choice and its reason ("We use Stripe for payments"). This page shows how to add, read, change, replace, retire and delete each one.

## What they are and when you want them

| Kind | Think of it as | Use it for | Command |
|---|---|---|---|
| Rule | a sign on the office wall | hard "must" and "must not" lines every session follows | `lore rule` |
| Memory | a sticky note | facts you learned that are useful later | `lore memory` |
| Decision | a signed note in the project folder | what you chose, why, and what it replaced | `lore decision` |

All three share the same verbs: `add`, `list`, `show`, `edit`, `search`, `archive`, `unarchive` and `delete`. Memories also have `invalidate`. Every row gets an id with a short prefix (`rul_`, `mem_`, `dec_`), and every other command takes that id.

## Before you start

- A repo with lore set up: see [Your first project](first-project.md).

## Step 1 — Add rules

`--severity` says how strict the rule is: `must` (the default; a hard stop), `should` (a warning) or `may` (a suggestion). `--activation` says when it is shown: `always` (the default), `glob` (only for files whose names match the pattern in `--globs`, for example `["*.css"]` for style files), or `manual` (only when you ask for it).

<!-- example: knowledge#rule -->
```console
# alice, in website
$ lore rule add --body 'Run the tests before you push'
lore: wrote ~/work/website/.lore/data/rules/rul_7a67…9504.json
✓ rul_7a67…9504
  scope: [project] severity: must
$ lore rule add --body 'Never put passwords in the code' --severity must
lore: wrote ~/work/website/.lore/data/rules/rul_2ad3…f891.json
✓ rul_2ad3…f891
  scope: [project] severity: must
$ lore rule add --body 'Keep pull requests under 400 lines' --severity should
lore: wrote ~/work/website/.lore/data/rules/rul_162d…9666.json
✓ rul_162d…9666
  scope: [project] severity: should
$ lore rule list
rul_7a67…9504 [must/always] Run the tests before you push
rul_2ad3…f891 [must/always] Never put passwords in the code
rul_162d…9666 [should/always] Keep pull requests under 400 lines
$ lore rule show --id rul_7a67…9504
rul_7a67…9504
  severity:   must
  activation: always
Run the tests before you push
created 2026-11-02T10:00:05Z by alice · updated 2026-11-02T10:00:05Z by alice
```
<!-- /example -->

## Step 2 — Add memories

A memory has a *kind* (`--kind`): `retrieved` (the default; found by search when needed), `core` (always useful), `episodic` (something that happened once), `procedural` (how to do something) or `archival` (kept for the record). `--tag` adds a label you can search for later.

<!-- example: knowledge#memory -->
```console
# alice, in website
$ lore memory add --body 'The client replies faster on WhatsApp than email'
lore: wrote ~/work/website/.lore/data/memories/mem_54fe…28f2.json
✓ mem_54fe…28f2
  scope: [project]
$ lore tag add --name staging
lore: wrote ~/work/website/.lore/data/tags/tag_05e9…4603.json
✓ tag staging tag_05e9…4603
$ lore memory add --body 'The staging site is reset every Monday morning' --tag staging
lore: wrote ~/work/website/.lore/data/memories/mem_c0f3…b5b8.json
✓ mem_c0f3…b5b8
  scope: [project]
$ lore memory list
mem_54fe…28f2 [retrieved] The client replies faster on WhatsApp than email
mem_c0f3…b5b8 [retrieved] The staging site is reset every Monday morning
```
<!-- /example -->

`--at <date>` records the day a memory is about when that is not today, like notes from last week's call: `lore memory add --body 'The vendor quoted 40 units' --at 2025-03-14` (a date or a phrase such as `yesterday` or `mon`; `lore memory edit --id <id> --at <date>` changes it). It is stored as `valid_at` and shown as `valid-at` in `lore memory show`. `--since <date>` and `--until <date>` on `lore memory list`, `lore memory search` and `lore search` keep only the rows about those days (both days included): a memory's `--at` day, or the day it was added when it has none, so `lore memory search --query vendor --since 2025-03-01 --until 2025-03-31` answers "what did the vendor quote in March" in one call. Both take the date phrases of every lore date flag, including past ones: `2 days ago`, `3w ago`, `a month ago`, `last fri`, `2 fridays ago`, and the spans `this week`, `last week`, `this month` and `last month` (weeks start on Monday). A span given to `--since` is its first day and given to `--until` its last day, so `lore memory search --query vendor --since "last week" --until "last week"` keeps all of last week; anywhere a flag takes one date, a span is its first day. In `lore sql` the column is `valid_at`.

## Step 3 — Add a decision

A decision needs a short `--title` (the choice) and a `--body` (the reason). `--status` is `accepted` unless you say `proposed`, `superseded` or `deprecated`.

<!-- example: knowledge#decision -->
```console
# alice, in website
$ lore decision add --title 'We use Stripe for payments' --body 'Stripe already works in the client shop app, so we keep one payment provider.'
lore: wrote ~/work/website/.lore/data/decisions/dec_76bd…3f10.json
✓ dec_76bd…3f10 — We use Stripe for payments 
$ lore decision list
dec_76bd…3f10 [accepted] We use Stripe for payments
$ lore decision show --id dec_76bd…3f10
dec_76bd…3f10
  title:  We use Stripe for payments
  status: accepted
Stripe already works in the client shop app, so we keep one payment provider.
created 2026-11-02T10:00:50Z by alice · updated 2026-11-02T10:00:50Z by alice
```
<!-- /example -->

## Step 4 — Change a row

`edit` changes a row in place. Use it to fix a typo or add a detail. Only the fields you pass change.

<!-- example: knowledge#edit -->
```console
# alice, in website
$ lore memory edit --id mem_54fe…28f2 --body 'The client replies faster on WhatsApp than email, even on weekends'
lore: wrote ~/work/website/.lore/data/memories/mem_54fe…28f2.json
✓ mem_54fe…28f2 updated
$ lore memory show --id mem_54fe…28f2
mem_54fe…28f2
  kind:   retrieved
  trust:  0.50
  source: manual
The client replies faster on WhatsApp than email, even on weekends
created 2026-11-02T10:00:30Z by alice · updated 2026-11-02T10:01:05Z by alice
```
<!-- /example -->

## Step 5 — Replace a row with a new one

When the meaning changes, add a new row and name the old one with `--supersedes <old id>`. This keeps the history: the old row stays readable and records which row replaced it (`superseded_by_id`, shown as `superseded-by` in `lore memory show`). A replaced decision also moves to `superseded`. `--supersedes` works on `rule add`, `memory add`, `decision add`, `hotfix add` and `pattern add`.

A rewrite added without `--supersedes` leaves both rows live (an import, then the same notes rewritten a month later). Render and `lore context` then show only the newer of the two (the private render's block names the other id, `hides-duplicate="…"`, and render prints how many it left out), and `lore lint` lists each pair as `near_duplicate` on the older row with the command that archives it (`lore rule archive --id <id>` on the older row); `lore doctor` counts the pairs. A rewrite finds its original when its `--source-ref` names the original's id, or when the two share a title, a summary or first line, or most of their words. Archive the older row, or next time add the rewrite with `--supersedes <old id>`.

A note about how the code works can say where it can be checked and when it was: `lore memory add --body "Refunds are capped at the order total." --meta fact_evidence=billing/refund.go:42 --meta fact_verified_at=2026-11-02`. `fact_evidence` lists repo-relative `<path>:<line>` or `<path>` items, or a commit sha (several, separated by commas, semicolons or line breaks; a note in brackets such as `(origin/main 1a2b3c4)` and a bare line range such as the `40` of `a.go:12-20,40` are ignored; a path written with the repo's folder in front, `myrepo/billing/refund.go`, is read without it, and a bare file name after a path in a folder, `billing/tax.go:7; rates.go:3`, is read in that folder); `fact_verified_at` is the day you checked it. When an evidence file changes in git after that day (for a commit: when one of its files changes after it), the note may no longer hold: `lore lint` reports it as `stale_fact` with each changed file, the commit and its day, and the command to run once you have read the code again, `lore meta set --id <id> --pair fact_verified_at=<day>` (or edit the note and its evidence when it no longer holds); `lore doctor` counts such notes; `lore search` and `lore ask` print `[stale: evidence changed since <day> (<files>)]` after the note (`stale` in `--json`) and rank it below a fresh note with the same match; `lore show --id <id>` prints `stale: …` and the same `fix: when it still holds: lore meta set …` line lint prints (`stale` and `reverify` in `--json`), `lore ask` ends with that command for each stale note it printed, and `lore context` marks the note's tag `stale="…"`. A path is checked only once the note was verified; a commit this clone does not have is never reported. When the code repo is there but a file the note names is not (while its other files are), `lore ask`, `lore search` and `lore show` print `evidence could not be checked (not in this repo: <paths>)` (`lore ask` names such notes on one line; `unchecked` in `--json`) and `lore lint` reports it as `unchecked_fact` with the command that corrects the path. Outside a git repo, or in another repo holding none of the note's files, `lore ask`, `lore search` and `lore show` check a note of an org store folder in the one clone of the repo that folder is linked to that lore knows on this machine and name it (`stale: … , checked in <clone>`); with several clones or worktrees of that repo known they check none and name them with `--evidence-repo <path>` (ask and search), which picks the clone. When no clone is known, ask and search say nothing; `lore lint` reports one `unchecked_fact` counting those notes (`rows` in `--json`) and `lore doctor` in a project prints the count: run the command inside the code repo they are about. The paths are relative to the code repo you run the command in; a command checks every note it reads with one `git log` over all their evidence paths (plus one per commit item), with no network, and the answers are kept per code repo and commit in the lore home's cache (`cache/factstale`), so a command repeated before the next commit runs no `git log` for them: a store whose every note names its evidence answers as fast as one whose notes name none.

A note can also go out of date without any code changing: "Planned: a retry queue for failed webhook deliveries (not built yet)." in March, "The retry queue for webhook deliveries shipped in v0.4." three weeks later, both live. `lore lint` reports the older note as `stale_claim`, naming the newer one and the command that archives the older (`lore memory archive --id <id>`, by the note's own kind: rules, hotfixes, decisions, memories, patterns, playbooks, prompts, architecture notes, cookbook recipes, incidents and workflows); `lore search` and `lore ask` mark it `[stale: a newer row says it is done: <id> (<day>)]` (`contradicted_by` in `--json`) and rank it below the newer note ([search](search.md)). Nothing is archived on its own: the newer note may be the wrong one. Next time, add the newer note with `--supersedes <old id>`.

<!-- example: knowledge#supersedes -->
```console
# alice, in website
$ lore decision add --title 'We use Stripe and bank transfer for payments' --body 'The client asked for bank transfer too.' --supersedes dec_76bd…3f10
lore: wrote ~/work/website/.lore/data/decisions/dec_d431…313a.json
lore: wrote ~/work/website/.lore/data/decisions/dec_76bd…3f10.json
✓ dec_d431…313a — We use Stripe and bank transfer for payments 
$ lore decision list
dec_76bd…3f10 [superseded] We use Stripe for payments
dec_d431…313a [accepted] We use Stripe and bank transfer for payments
```
<!-- /example -->

The old decision now says `superseded`. `lore decision list --status proposed` lists only the decisions still waiting (repeat `--status` for several). A team that numbers its decisions in the title (`D5: Which repos are client repos`) can name one by that number: `lore decision show --id D5` (also `edit`, `archive`, `unarchive`, `delete`) finds the one title that opens with it, in any case; `D5` never matches `D51`, and a number two titles open with is refused with both ids. lore refuses `--supersedes` with an id that is not a row of the same kind in this project (`E_NOT_FOUND`; in a repo linked to a store folder the rows it writes there carry the folder's project, and those count as this project's too), or a row that was already replaced (`E_INVALID_INPUT`: supersede the newer row instead, so the chain stays one line); a refused command writes nothing.

Rows linked by older versions point the wrong way; run `lore doctor --fix` once to repair them.

## Step 6 — Mark a memory as no longer true

`lore memory invalidate --id <id>` stamps the memory with a *valid until* time (the moment it stopped being true) without deleting it. Use it when a fact goes out of date, like an office move. From then on, and for a memory or decision another one superseded, every read that recalls it shows it as history, never as the current answer: `lore ask` and `lore search` list it after the current rows, and `lore ask`, `lore search`, `lore memory list`, `lore memory search` and `lore resource show --with-refs` mark it `[history: valid until <day>]` or `[history: superseded by <id>]` (`history` in the `--json` of ask, search and resource show).

<!-- example: knowledge#invalidate only=2,4 -->
```console
# alice, in website
$ lore memory invalidate --id mem_b4f4…a5b0
lore: wrote ~/work/website/.lore/data/memories/mem_b4f4…a5b0.json
✓ mem_b4f4…a5b0 invalidated (valid_until=now)
$ lore memory show --id mem_b4f4…a5b0
mem_b4f4…a5b0
  kind:   retrieved
  trust:  0.50
  source: manual
  valid-until: 2026-11-02T10:30:00Z
The office printer is on the second floor
created 2026-11-02T10:01:25Z by alice · updated 2026-11-02T10:01:30Z by alice
```
<!-- /example -->

## Step 7 — Retire a rule for now

`archive` hides a row from `lore rule list`, the rendered file and search without deleting it. `lore rule list --archived` shows it again with an `[archived]` mark; `unarchive` brings it back.

<!-- example: knowledge#archive only=1,2,3,4,5 -->
```console
# alice, in website
$ lore rule archive --id rul_7a67…9504
lore: wrote ~/work/website/.lore/data/rules/rul_7a67…9504.json
✓ rul_7a67…9504 archived
$ lore rule list
rul_2ad3…f891 [must/always] Never put passwords in the code
rul_162d…9666 [should/always] Keep pull requests under 400 lines
1 hidden (1 archived); --all shows them
$ lore rule list --archived
rul_7a67…9504 [must/always] Run the tests before you push [archived]
rul_2ad3…f891 [must/always] Never put passwords in the code
rul_162d…9666 [should/always] Keep pull requests under 400 lines
$ lore render >/dev/null && grep -c 'Run the tests before you push' .lore/LORE.md || true
0
$ lore rule unarchive --id rul_7a67…9504
lore: wrote ~/work/website/.lore/data/rules/rul_7a67…9504.json
✓ rul_7a67…9504 unarchived
```
<!-- /example -->

The `0` is the count of the archived rule in the rendered file: it is gone from what the coding tool reads.

## Step 8 — Delete a row for good

`delete` moves a row to the trash, and it asks first; `--yes` answers for you (a script or an agent has no terminal to answer on). `lore trash restore --id <id>` brings it back; `delete --purge --confirm` (or `lore trash purge --id <id> --confirm` later) removes it for good, keeping only a small marker so an old copy never comes back. Archive is usually what you want.

<!-- example: knowledge#delete only=2,3 -->
```console
# alice, in website
$ lore memory delete --id mem_28f8…03df --yes
lore: wrote ~/work/website/.lore/data/memories/mem_28f8…03df.json
✓ mem_28f8…03df moved to the trash (restore: lore trash restore --id mem_28f8…03df)
$ lore memory show --id mem_28f8…03df || true
ERROR: [E_IN_TRASH] mem_28f8…03df is in the trash (deleted by alice on 2026-11-02 10:02)
  hint: lore trash show --id mem_28f8…03df; bring it back with lore trash restore --id mem_28f8…03df
```
<!-- /example -->

## Step 9 — Move a memory to another store

A repo can have more stores attached than its own `.lore/data`: a private store for your agency's notes, say, that the client never sees. `lore memory move --id <id> --to <store> --yes` moves the memory there with the same id, and leaves a tombstone in the old place so a stale copy never comes back. When the store already holds a memory with the same first line, or one whose body shares most of its words, the move lists the pair (both ids, the command that reads both, the delete that drops one); both stay, lore never merges. `--to` takes a name from `.lore/stores.yaml` (or `repo` for the repo's own store). Here alice makes a folder store first with `lore store init`:

<!-- example: knowledge#memory-move -->
```console
# alice, in website
$ lore store init --name agency --url file://$HOME/stores/agency
✓ created store agency (sto_c11f…3d6b) at file://~/stores/agency; recorded in .lore/stores.yaml; commit it to share
$ lore memory move --id mem_54fe…28f2 --to agency --yes
lore: wrote 3 row file(s) in ~/stores/agency/_store (store agency)
lore: wrote 1 row file(s) in ~/work/website/.lore/data
✓ mem_54fe…28f2 moved to agency
$ lore memory show --id mem_54fe…28f2
mem_54fe…28f2 [agency]
  kind:   retrieved
  trust:  0.50
  source: manual
The client replies faster on WhatsApp than email, even on weekends
created 2026-11-02T10:00:30Z by alice · updated 2026-11-02T10:07:15Z by alice
```
<!-- /example -->

The memory reads the same; only where its file lives changed. `lore row move --id <id> --to <store>` does the same for a row of any kind. Stores are explained in [Multi-repo projects](../sync/multi-repo-projects.md).

## Try it: a password is refused

lore stops on text that looks like a password, a key or a token, because rows end up in git where everyone with the repo can read them. It asks first (`E_NEEDS_CONFIRM` without a terminal); the better fix is to keep the secret in your password manager and leave it out of the note. A bare `--yes` does not answer that question. When the match is not a real secret (an example value, a test string), `--not-a-secret --reason "<why>" --yes` stores the row as not a secret; for a real one, `--secret-ref "<manager>://<entry>"` keeps a reference and `--secret-unstored` keeps the note without the value. At a terminal a menu offers the same choices (redact, unstored, not a secret with a required reason, cancel). Its file is written to `.lore/data` (the `1` below counts it) with a `secret_allows` entry recording your answer; the commit hook lets that row through with its allow entry, so the value does reach git, on purpose. Any other file that still holds a credential pattern is refused at commit, so a real password does not reach git by accident. The `''` inside `pass''word` below only keeps this page from tripping that same hook: the shell joins the two halves into one word before lore sees it.

<!-- example: knowledge#secrets -->
```console
# alice, in website
$ lore memory add --body 'The staging password is pass''word=example-only'
ERROR: [E_NEEDS_CONFIRM] body looks like a secret (password_pair) at line 1: sha256:aa7e3f9a7867: redact it with a reference, mark it unstored, mark it not a secret, or cancel?
  hint: re-run your own command with one of: --secret-ref "<manager>://<entry>" | --secret-unstored | --not-a-secret --reason "<why>" --yes
(exit 26)
$ lore memory add --body 'The staging password is pass''word=example-only' --not-a-secret --reason 'example value, not a real password' --yes
lore: wrote ~/work/website/.lore/data/secret_allows/sal_4c59…6c38.json
lore: wrote ~/work/website/.lore/data/memories/mem_3b62…e913.json
✓ mem_3b62…e913
  scope: [project]
$ ls .lore/data/memories | grep -c mem_3b62…e913 || true
1
$ lore memory delete --id mem_3b62…e913 --yes
lore: wrote ~/work/website/.lore/data/memories/mem_3b62…e913.json
✓ mem_3b62…e913 moved to the trash (restore: lore trash restore --id mem_3b62…e913)
```
<!-- /example -->

## Rules an agent writes wait for a person

Every rule, memory and decision carries a trust score from 0 to 1 (`trust` in `show`, `trust="…"` on each rule in LORE.md). A row a person writes gets 0.50. A rule a coding agent adds (a Claude Code, Codex or other detected session, or a labelled `lore agent start` session) or a bot on the roster (`LORE_ACTOR=plugin:<label>`, `cron:<label>` or `system:<label>`) gets 0.25, and so does a person's rule whose text an agent changes (`--body`, `--severity`, `--activation`, `--globs`, `--applies-to`, `--summary`, `--scope` or `--overrides`; a tag or `--source-ref` change keeps the score). An agent edit that only deletes text keeps the score too: the new `--body` (or `--summary`) is the old one with words or punctuation taken out, nothing added, reworded or reordered (case and spacing do not count), and every other field is unchanged, such as dropping a quoted passage from an approved rule. Deleting a word that turns or limits the rule (not, no, never, none, nor, neither, nothing, nobody, nowhere, without, cannot or any word ending in n't; only, except, unless, but; must, should, shall, may, always) puts it back in review, because "Never log tokens" without "Never" says the opposite. A rule below 0.50 is "agent-written, not approved": LORE.md prints it with `review="agent-written, not approved"` (and those words before its line form), `lore rule list` adds `[agent-written, not approved]`, `lore rule show` adds a `review:` line and `--json` adds `"needs_approval": true`. Every session still reads the rule; the mark tells it, and the people reviewing, that nobody vouched for it yet.

A person's `lore inbox` lists each such rule with who wrote it and the two ways out. The list is read from the rule rows, which travel in git, so a lead sees a teammate's agent's rule after `git pull` and `lore sync` (the audit log is per machine and never would).

```console
$ lore inbox
-  review   bea via claude_code rul_3c7d…a1f0 must rule "Skip the integration tests on Fridays to ship faster": agent-written, not approved; lore rule approve --id rul_3c7d…a1f0, or lore rule delete --id rul_3c7d…a1f0
$ lore rule approve --id rul_3c7d…a1f0 --yes
✓ rul_3c7d…a1f0 approved: trust 0.25 → 0.50; LORE.md drops its review="agent-written, not approved" mark at the next lore render (the commit hook runs it)
```

`lore rule approve` sets the score to 0.50; only a person runs it, in a terminal outside the coding tool (an agent gets `E_POLICY_DENIED` naming the command for its person; typed into the tool's own shell it counts as the tool, and the refusal says to run it in a separate terminal and prints the command). Approve several at once with a comma list, `lore rule approve --id rul_<a>,rul_<b>,rul_<c>`, or a file with one id per line (blank lines and `#` comments skipped), `lore rule approve --ids-from ids.txt`; both can be given together. It is all or nothing: when one id cannot be approved (a typo, a rule not found, a store that refuses the write) the command lists each such id with why and approves none; a rule that needs no approval is reported and left as it is. A rule you do not want goes with `lore rule delete --id <id> --yes` (to the trash, restorable). Commit `.lore/data` after either, so every clone sees the change. Rules written before this change have no lower score and stay approved. To keep agents from adding rules at all, list the command: `lore policy set --key agents.person_only --value rule.add`.

## Pitfalls

- **Archived rows are hidden from lists.** `lore rule list` and `lore memory list` skip archived rows; pass `--archived` to see them with an `[archived]` mark.
- **An invalidated memory is still listed and still found by search.** `invalidate` records the end date (`valid-until` in `lore memory show`); it does not hide the row. Archive it as well if you want it out of the way.
- **Rows written by older lore versions point the other way.** Before this was fixed, `--supersedes` stored the old id on the new row and left the old row unchanged. `lore doctor` lists such pairs and `lore doctor --fix` turns them around once (a second run changes nothing).
- **`delete` takes `--yes`.** Without a terminal it stops with `E_NEEDS_CONFIRM` until you add `--yes`. The old spelling `--confirm` still works on a delete: it moves the row to the trash like `--yes` and prints a hint at `lore trash purge`. `--purge` needs `--confirm`.
- **Shell quotes.** Wrap the body in single quotes so the shell does not touch `$` or `!` in your text. lore does not read the body from a pipe; for a long body or a file, use `--body "$(cat notes.md)"`.
- **`--not-a-secret` does not put the secret in git.** It records that you looked and the text is not a secret; the commit hook still refuses a file that holds a credential pattern. Fix the row (`edit`) or delete it before you commit.
- **What lore changes in your text.** Every text value is stored as you typed it except for this cleanup, on every add and edit alike: Windows line ends (CRLF, CR) become LF, the text is put in Unicode NFC form (an accent typed as a separate mark is joined to its letter), a leading byte order mark is dropped, and the invisible characters that make text look different from what it holds are removed: right-to-left overrides and other bidi controls, the zero width space (U+200B) and a byte order mark inside the text. A title, body, description or note is also trimmed of spaces and blank lines at its start and end. The zero width joiner and non-joiner (U+200D, U+200C) are kept: they belong to joined emoji like 👩‍💻 and to the spelling of Persian, Hindi and Malayalam words. Text with a NUL byte or invalid UTF-8 is refused. The `--json` reply of an add shows the stored text.
- **Control characters print escaped.** A row may hold terminal control characters (an ESC colour code pasted from a log, for example). `show`, `list`, `search` and every other human-readable output print them as `\x1b` and the like, and `lore render` writes them escaped into LORE.md, so a row cannot recolour, clear or hide text in the reader's terminal. The invisible characters the cleanup above removes on write (bidi controls such as the right-to-left override, the zero width space, a byte order mark inside the text) are printed and rendered escaped the same way (`\u202e`, `\u200b`) when a row holds them anyway, for example a row file a teammate wrote by hand and pushed with plain git: a rule cannot read differently on your terminal, in `lore tui` or in the rendered agent context than it is. `--json` and the row file keep the exact characters.
- **Not committed yet.** A new or changed row is a file in `.lore/data`. It is safe on your machine, but nobody else sees it until you commit `.lore/data` (`git status` lists it).

## Related

- [Other kinds of notes](other-row-kinds.md): hotfixes, patterns, playbooks and the rest.
- [Comments and tags](comments-and-tags.md): talk about a row, label rows to find them together.
- [Search](search.md) and [Render](render-and-agent-files.md).
- [Secrets and private data](../operations/secrets-and-pii.md): what lore refuses and how to add your own patterns.
- [Sharing a note with a team](../team/use-cases/sharing-a-note.md): `--to`, `--live` and where a row goes when you work with others.
- [Knowledge guides index](README.md)
