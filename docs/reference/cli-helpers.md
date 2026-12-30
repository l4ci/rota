# `rota` verb reference

`rota` is the single binary behind every rota skill. Skills call it for all
backlog, knowledge, plan, status, git and release bookkeeping, and you can call
it directly when scripting against `.rota/`. There is no helper copy to refresh in a
project. Install `rota` (see [install](../install.md)).

```sh
rota item create --kind bugs --title "Crash on save" --tag P1 --desc "Why."
rota backlog list --json
rota knowledge query "Auth & Sessions"
```

## Quick index

Verbs are not skills: skills are the `/rota-*` slash commands (see [skills](../skills/README.md)); these are the `rota` binary's own verbs. Where to find the common ones:

- **Start and set up.** [`rota init`](#rota-init) scaffolds `.rota/`; `rota setup` (same section) adds the config walkthrough. [`rota config`](#rota-config) reads and changes settings. [`rota skills`](#rota-skills) writes and refreshes the skills. [`rota update`](#rota-update) checks for a newer release. [`rota migrate`](#rota-migrate) moves the backlog or milestones.
- **Bare `rota`.** It prints `missing command` with a hint to run `rota --help` and exits 2, in a terminal and out of one. Use [`rota orchestrate`](#rota-orchestrate) to launch the orchestrator and `rota setup` to set a project up.
- **Start and finish a work cycle.** [`rota work start`](#rota-work) does the guard, branch, status entry and claim that open `/rota-work`; [`rota ship finish`](#rota-ship) does the status, item and nudge bookkeeping that closes `/rota-ship`. Round workers and umbrella projects use the step-by-step skill path instead.
- **Run a round.** [`rota orchestrate`](#rota-orchestrate) starts the orchestrator. [`rota round`](#rota-round) takes the lease, assigns issues, waits, summarizes cost (`round summary`) and winds down. [`rota worker`](#rota-worker) holds the slot registry and the merge gate (`rota worker gate <PR>` gates any open PR by number).
- **Keep a round healthy.** [`rota doctor`](#rota-doctor) preflights the machine. [`rota reap`](#rota-reap) removes leftovers. [`rota layout`](#rota-layout) folds panes into a split view or back into tabs. [`rota keepalive`](#rota-keepalive), [`rota limit`](#rota-limit), [`rota hook`](#rota-hook) and [`rota statusline`](#rota-statusline) cover unattended rounds. [`rota verdict`](#rota-verdict) records review and QA verdicts.
- **Agents and projects.** [`rota agents write`](#rota-agents) writes the role subagent files; [`rota prompts`](#rota-prompts) versions team overrides of their report formats. `rota projects` (under [`rota init`](#rota-init)) lists the projects registered on this machine.

See [parallel rounds](../usage/parallel-rounds.md) and [unattended rounds](../usage/unattended-rounds.md).

## Conventions

- **Global flags.** `--json` prints one JSON envelope on stdout, `-C <dir>` runs
  as if started in `<dir>`, `--repo <name>` scopes a verb to an umbrella
  sub-repo, `-h` prints help for any group or verb. Repeated globals keep the
  last value across command words and the verb, including aliases, explicit
  false values such as `--json=false` and empty values such as `--cwd=`.
- **No prompts.** `rota` never asks anything. A missing decision is exit 2 naming
  the flag. Skills do the asking. The exception is `rota setup`, which prompts only on a terminal.
- **Bodies on stdin.** Any flag that takes a file path also accepts `-`
  (`--body-file -`).
- **Project root.** Verbs walk up from the working directory to the nearest
  `.rota/`. Verbs such as `rota init` (with `check` and `umbrella`), `rota setup`, `rota projects`, `rota version`,
  `rota update`, `rota doctor` and `rota skills` run without one.
- **PR references.** <a id="pr-references"></a>Wherever a verb takes a PR (`rota worker gate`, `rota worker train`, `rota worker dispatch --pr`, `rota verdict add --pr`), the reference is a number (`12`), `#12`, GitLab's `!12` or a full `http(s)` PR/MR URL (`/pull/12`, `/merge_requests/12`). At most one prefix and one trailing `/` are read. Anything else has no number and is refused: `12/foo`, `12?x`, `#https://…` and a scheme-less URL such as `github.com/o/r/pull/12`. One grammar (`tracker.PRNumber`) serves these verbs. `rota round report --pr` is narrower: a number, `#12` or a URL, and `!12` exits 2.
- **Idempotent writes.** A mutating verb reports `changed: true|false`. A no-op
  is exit 0.

| Exit | Meaning |
|---|---|
| 0 | Success, including idempotent no-ops |
| 1 | The verb ran and the answer is no (a guard or check failed) |
| 2 | Usage error: unknown verb or flag, missing argument |
| 3 | Something named could not be resolved (item, plan, sub-repo, base branch, `.rota/` itself) |
| 4 | A mutating verb refused to break an invariant |
| 5 | An external dependency is missing or failing (`git`, `gh`, `glab`, network), or a config file you own does not parse (the message names the file) |
| 6 | Transient: rate limit or lock timeout, retry later |
| 70 | Bug in `rota`; report it |
| 130 | Interrupted: SIGINT or SIGTERM cancelled the verb. Not a bug, nothing is reported |

Not a stable API across major versions, but `--json` shapes only change
additively within one. Full rules:
[CLI conventions](../contributing/contract/cli-conventions.md). Per-verb `data` shapes,
exit codes and repo scope: [verb contract](../contributing/contract/README.md).
`rota <group> --help` lists a group's verbs, `rota <group> <verb> --help` its flags.

## Verbs

## `rota version`

| Usage | What it does |
|---|---|
| `rota version [--drift]` | print the rota version |

## `rota update`

| Usage | What it does |
|---|---|
| `rota update` | check for a newer rota release |

## `rota config`

| Usage | What it does |
|---|---|
| `rota config show [<key>]` | effective value and source of config keys |
| `rota config set <key> <value>` | set one key in .rota/config.json |
| `rota config unset <key>` | remove one key so it reads as its default again |
| `rota config check` | compare .rota/config.json with the schema |
| `rota config fill` | write the schema default for every missing key |
| `rota config show\|set\|unset\|edit --global` | the same verbs on the machine-wide global config; no project needed |
| `rota config save-global` | merge `.rota/config.json` into the machine-wide global config |

## `rota repo`

| Usage | What it does |
|---|---|
| `rota repo which` | the registered sub-repo the working directory is in |
| `rota repo resolve [<name>…]` | names to registered sub-repo paths |
| `rota repo umbrella` | is this an umbrella project |
| `rota repo add <path> [--name <name>]` | register one sub-repo in the umbrella registry |
| `rota repo rm <name>` | unregister one sub-repo; warns on open items and active streams |

## `rota id`

| Usage | What it does |
|---|---|
| `rota id next --kind <bugs\|features\|tasks\|milestones>` | mint the next counter ID |

## `rota item`

| Usage | What it does |
|---|---|
| `rota item create --kind <bugs\|features\|tasks> --title <text> [--tag <tag>] [--desc <text>] [--body-file <path\|->] [--depends-on <refs>] [--related <text>] [--milestone <text>] [--repos <csv>] [--subsystem <text>] [--captured <YYYY-MM-DD>] [--force] \| --kind <kind> --raw-file <path\|->` \| `--batch-file <path\|-> [--force]` | capture one item, or a JSON array of records (kind, title, tag, desc, body, dependsOn, related, milestone, repos, subsystem, captured) checked for title, kind and field shape up front, then filed in order (a failure part-way reports the ids already filed); the title must be 3+ words in a batch, and never a placeholder (x, tbd, todo, title, untitled); an unknown milestone ID is refused with exit 3 (in a batch, at that record, after the ones before it are filed); a title filed in the last 10 minutes, or a batch over 25 records, is refused with exit 4 before anything is filed unless `--force` |
| `rota item template --kind <bugs\|features\|tasks> [--tag <tag>]` | print the per-kind body skeleton, with required/recommended/optional section comments; create warns on missing required or recommended sections, while round assignment refuses a feature missing Acceptance or Out of scope |
| `rota item show <ID>` | status block of an issue-mode item |
| `rota item claim <ID> --as <claim-id>` | take an item so two agents never work it at once |
| `rota item release <ID> --as <claim-id>` | give a claimed item back |
| `rota item ready <ID>` | is the item specified well enough to start |
| `rota item state <ID> --to <in-progress\|needs-review\|changes-requested\|none>` | set the workflow state label of an item |
| `rota item comment add <ID> --kind <question\|answer\|decision\|feedback\|relay> --body-file <path\|->` | append a comment |
| `rota item comment list <ID> [--kind <question\|answer\|decision\|feedback>]` | list comments |
| `rota item note add <ID> --kind <proof\|design\|plan> --body-file <path\|->` | write a note |
| `rota item note show <ID> --kind <proof\|design\|plan>` | print a note |
| `rota item note rm <ID> --kind <proof\|design\|plan>` | delete a note |
| `rota item field get <ID> --name <title\|detail\|related\|milestone\|repos\|subsystem\|since\|reason\|note>` | print one field of an item |
| `rota item field set <ID> --name <milestone\|related\|repos\|subsystem\|detail> --value <text>` | set, replace or clear a field of an open item; an unknown milestone ID is refused with exit 3 on both backends, clearing needs none |
| `rota item section set <ID> --name <heading> --body-file <path\|->` | replace or add one `## <heading>` section of an issue-mode body, fields block kept |
| `rota item field list <ID>` | every field of an item |
| `rota item complete <ID> [--commit <hash>] [--reason <done\|handed-off\|blocked\|dropped>] [--note <text>] [--no-proof] [--gist <text>]` | close an item; a decision item needs `--gist`, its line in the milestone's `## Decisions` |
| `rota item reopen <ID>` | restore a completed item |
| `rota item rm <ID>... [--scrub-archive] [--apply]` | remove items with their cross-references and files |
| `rota item shipped <title>...` | look for evidence that titles already shipped |

## `rota backlog`

| Usage | What it does |
|---|---|
| `rota backlog list [--grep <pattern>]` | open items as sorted tables, with clusters |
| `rota backlog ids --milestone <id>` | IDs of the open items tagged with a milestone |
| `rota backlog milestones <ID>...` | milestones the given items are tagged with |
| `rota backlog drift` | open items that commits already mention |
| `rota backlog backfill` | stamp Since: on open items that lack it |
| `rota backlog archive [--days <n>]` | move old completed items to ARCHIVE.md |
| `rota backlog stale --kind <map\|knowledge\|todo> [--days <n>]` | stale map, knowledge or backlog entries; `knowledge` reads one scope's file (`--repo`, else the sub-repo you are in, else the umbrella); `todo` reads the selected tracker and lists items it could not date under `skippedUndated` (`--json`) |

## `rota summary`

| Usage | What it does |
|---|---|
| `rota summary` | compact project state |

## `rota issues`

| Usage | What it does |
|---|---|
| `rota issues label <issue> (--add <name> \| --remove <name>)` | add or remove a label on an upstream issue |
| `rota issues imported [--for-repo <name>] [--open-only]` | backlog items that point at upstream issues |
| `rota issues close <issue> --commit <sha> [--item <ID>]` | close an upstream issue naming the shipping commit |
| `rota issues provider` | github, gitlab or local for the origin remote (an origin naming no forge is github, with a note) |

## `rota status`

| Usage | What it does |
|---|---|
| `rota status add <branch> --items <csv> [--worktree <path> \| --repos <csv> --worktrees <csv>] [--if-absent]` | record an active work stream; in umbrella mode `--repos` names the sub-repos and `--worktrees` gives one path per name |
| `rota status rm <branch>` | end a work stream and drop its handoff note |
| `rota status show [<branch>]` | every active stream (branch, repo, items, worktree, start time), or one branch's stream |
| `rota status handoff <branch> [--canonical]` | path of a branch's handoff note |

## `rota work`

| Usage | What it does |
|---|---|
| `rota work start <ID>[,<ID>…] [--branch <name>]` | the start of `/rota-work` in one call: clean-tree guard, sweep of the `.uid`, `.import` and `.meta` files beside tracked files, rota's own backlog files and the target's design or plan file into commits, branch `rota/<id>-<slug>` (or `--branch`) cut from the base branch, fast-forwarded to its remote when it is only behind, per `work.isolation`, `status add`, and on a tracker `item ready` and `item claim`; an item another worker holds is dropped and the rest go on; exit 1 on other uncommitted changes (`data.dirty`), 4 when every item is held, for a round worker (`ROTA_SLOT`) or in an umbrella project; an item already in work resumes its own branch, and `--branch` with another name is exit 4 (`active`); running it again changes nothing |

## `rota refactor`

| Usage | What it does |
|---|---|
| `rota refactor age` | features and bugs completed since the last refactor |
| `rota refactor reset` | zero the since-refactor counters |
| `rota refactor targets` | what a refactor can cover |

## `rota migrate`

| Usage | What it does |
|---|---|
| `rota migrate hv [--apply] [--verbose] [--skip-skills]` | move a project from the old state folder and names to `.rota/` and rota (preview unless --apply) |
| `rota migrate issues [--apply] [--limit <n>]` | move the file backlog onto the issue tracker (preview unless --apply) |
| `rota migrate labels [--apply]` | main only: relabel open legacy support issues to `machine:<round.support>` (preview unless `--apply`); migrate the configured legacy value, falling back to `site:support`; successful apply retires the tracked `issues.labels.support` key, which `config fill` preserves until then (local config stays); without `round.support`, apply may retire it when no open issue uses the old label; conflicts with another pin remain untouched and keep the key |
| `rota migrate external-knowledge [--apply]` | move trailing `(seen on Godot 4.6)` suffixes of the external knowledge bullets into `seen:` stamps (preview unless --apply); skip sub-index entries and fenced examples; `--apply` is one commit landed by the repo's policy |
| `rota migrate milestones [--apply]` | rename `## Acceptance criteria` to `## Acceptance` and make each bullet a checkbox (preview unless --apply) |
| `rota migrate milestone-files [--apply]` | move `.rota/milestones/*.md` left from file mode to `.rota/archive/milestones/` when milestones live on the tracker (preview unless --apply); refuses, preview included, when the archive already holds a file of the same name |

## `rota knowledge`

| Usage | What it does |
|---|---|
| `rota knowledge query <topic>… [--tier provisional\|confirmed\|deprecated] [--include-deprecated] [--external [--all \| --match "<words>"]]` | print topic sections, tier-aware; `--external` reads the [external knowledge base](../usage/external-knowledge.md) instead (fetched and fast-forwarded first; no tiers); `--all` (external only) adds a section per subtopic of a split topic; `--match "<words>"` (external only; topics optional) prints only the bullets whose title or body hold every word, across topics and subtopics, and `--json` adds `matches`; `--external` marks a bullet `(seen on <tool> X, project on Y: recheck)` when the project runs a newer tool version, and `--json` carries the `recheck` key |
| `rota knowledge split --external --topic <T> [--plan <path\|->]` | split an oversized [external](../usage/external-knowledge.md#split-a-big-topic) topic into subtopics behind a README sub-index, in one commit that keeps every bullet line; the `--plan` JSON (`{"subtopics":[{"name","hook","titles"}]}`) is checked in full first; with no plan it folds a stray flat file an older rota left beside an already-split topic; lands by the repo's policy |
| `rota knowledge stats` | bullet count and size per topic |
| `rota knowledge topics [--external]` | list topic headings with bullet counts; `--external` lists the external base's `README.md` |
| `rota knowledge add --topic <T> --title <S> --body-file <path\|-> [--date YYYY-MM-DD] [--sha <hex>] [--path <glob>]... [--external [--hook <text>] [--seen <tools>]]` | add a bullet under a topic (a title with a line break, `-->` or `*`, or a `--date` that is not a real day, is refused; body text that spans more than one line or contains `-->` exits 4, and so does the local topic `Glossary`, here and in `amend` and `rename-topic --to`: use `rota glossary write`); each `--path` glob follows the shared rule (`*` within a segment, `**` as a whole segment, no leading `/`, no braces, no empty segment except one trailing `/`, no `**` inside a segment) and a glob that breaks it exits 2; `--seen` (external only) stamps the tools it was seen on (`tool@version`, a bare tool takes the project's version); `--external` writes to the external base (new topic: file and `README.md` line), then pushes or opens a PR by its `rota-knowledge.json` policy |
| `rota knowledge amend --topic <T> --fragment <F> [--mode append --body-file <path\|->] [--external [--seen <tools>] [--date YYYY-MM-DD]]` | append text to an existing bullet (text that spans more than one line or contains `-->` exits 4); `--mode`/`--body-file` are optional when `--seen` or `--date` is given (external only: `--seen` replaces the whole tool list, `""` drops it; `--date` sets the stamp date); `--external` amends the external base |
| `rota knowledge replace --topic <T> --old <text> --new <text> [--external]` | replace text inside the one bullet that contains it (a `--new` that spans more than one line or contains `-->` exits 4, as does a title the topic already holds); a changed bold title keeps its tier entry, a removed one drops it |
| `rota knowledge rm --topic <T> --title <title> [--external]` | delete one bullet and its tier entry; the title matches ignoring case and surrounding space, and two bullets differing only in case are refused (exit 4) with both named |
| `rota knowledge rename-topic --from <X> --to <Y> [--title <T>]` | rename a topic or move one bullet; a `--title` that matches more than one bullet, or that the target topic already holds, exits 4 |
| `rota knowledge harvest [--round <n>] [--mark <commentId>[,…]]… [--mark-all]` | list `learning` comments on issues merged in the round and not yet marked; `--mark` records one or several (repeated or comma-separated) as harvested and `--mark-all` records the whole listed set, one tracker comment per issue (`--mark` is refused on a support machine; issue backends only; only comments by authors with write access count, and a forge that cannot say is refused `blockedBy: forge`: the listing exits 1, `--mark` exits 4) |
| `rota knowledge hit --topic <T> --title <S> [--external]` | register a consulted bullet (exit 3, nothing recorded, when a local bullet is missing from `KNOWLEDGE.md`); buffered in the gitignored `knowledge-hits.jsonl` until `tier fold`; `--external` appends to a per-machine log in the rota state dir instead (no clone write, no network, exit 3 when the bullet is not in the base) and `stats --external` reports the counts |
| `rota knowledge tier get --topic <T> --title <S>` | show one bullet's tier |
| `rota knowledge tier set --topic <T> --title <S> --tier provisional\|confirmed\|deprecated` | set one bullet's tier |
| `rota knowledge tier fold` | fold buffered hits into the tracked sidecar and empty the buffer (main checkout only; exit 4 in a linked worktree) |
| `rota knowledge tier list [--tier provisional\|confirmed\|deprecated]` | list tracked bullets |
| `rota knowledge contradiction add --topic <T> --title <S> --text <text>` | queue a contradiction candidate |
| `rota knowledge contradiction list` | list the queue |
| `rota knowledge contradiction clear [--topic <T> --title <S>]` | empty the queue, or drop one pair |
| `rota knowledge contradiction has --topic <T> --title <S>` | exit 0 when the pair is queued |

## `rota decisions`

| Usage | What it does |
|---|---|
| `rota decisions query <topic>…` | print topic sections |
| `rota decisions topics` | list topic headings with decision counts |
| `rota decisions stats` | decision count and size per topic |

All writes target the umbrella `.rota/DECISIONS.md`, reject `--repo`, and refresh the decisions index. The body file for `add` / `supersede` holds the rule, `*Why.*`, `**Forbids.**` and `**Permits.**` in order; inline text and bullet lists are accepted. Existing optional paths comments are preserved. For `amend`, supply only the selected part's contents, without its marker.

| Usage | What it does |
|---|---|
| `rota decisions add --topic <T> --title <S> --body-file <path\|-> [--date YYYY-MM-DD]` | validate and insert an entry at the top of its topic, creating the topic when missing |
| `rota decisions amend --topic <T> --title <S> --part rule\|why\|forbids\|permits --body-file <path\|->` | replace one part of one active entry |
| `rota decisions check` | validate every entry; malformed entries exit 1, missing date stamps warn without failing |
| `rota decisions retire --topic <T> --title <S> --reason <text> [--date YYYY-MM-DD]` | lift a boundary and keep its entry as history |
| `rota decisions supersede --topic <T> --title <S> --new-title <S> --body-file <path\|-> [--date YYYY-MM-DD]` | atomically replace a boundary within its topic and mark the old entry superseded |

## `rota glossary`

| Usage | What it does |
|---|---|
| `rota glossary read <term>…` | print term entries; a term matches by name or alias |
| `rota glossary write <term> --def <text> [--alias <a,b>] [--not <n,m>] [--touch]` | add or update one term |
| `rota glossary import --body-file <path\|-> [--touch]` | add many terms atomically |

## `rota block`

| Usage | What it does |
|---|---|
| `rota block <key> [--body-file <path\|->]` | regenerate a managed block in the instructions file |
| `rota block skills` | regenerate the skills block |

## `rota instructions`

| Usage | What it does |
|---|---|
| `rota instructions init` | make AGENTS.md the instructions file, CLAUDE.md its importer |

## `rota map`

| Usage | What it does |
|---|---|
| `rota map query <name>…` | print subsystem files |
| `rota map index` | regenerate the map block |
| `rota map stats [--cap]` | size and broken-reference counts |

## `rota qa`

| Usage | What it does |
|---|---|
| `rota qa query <target>…` | print QA target files |
| `rota qa index` | regenerate the QA block |

## `rota milestone`

For stored milestone, plan, design, spike and debug session documents, `show`
exits 3 when the file is missing and 5 (`unavailable`) for other filesystem
errors. Document stat or removal errors from `plan rm`, `design rm` and
`debug session rm` follow the same rule. The error names the path and OS error.

| Usage | What it does |
|---|---|
| `rota milestone add --title <text> --summary <text> [--depends M01,M02] [--kind <delivery\|decision>]` | mint a milestone; title as for `design add` (exit 2 on one front matter cannot read back); `--kind decision` adds `kind: decision` and empty `## Decisions` and `## Not yet specified` sections |
| `rota milestone list` | list milestones |
| `rota milestone show <id>` | print a milestone |
| `rota milestone put <id> --body-file <path\|->` | replace a milestone's text |
| `rota milestone overview --body-file <path\|->` | replace the MILESTONES.md overview text |
| `rota milestone status <id> --to <planned\|active\|shipped\|archived> [--branch keep\|delete]` | change a milestone's status and create or retire `milestone/<id>` |
| `rota milestone active` | IDs of active milestones |
| `rota milestone check <MNN> [--strict]` | check a milestone's feature issues against its capabilities and acceptance criteria (--strict fails on uncovered criteria; on a tracker it also regenerates the tracking issue's child list and reports drift; on the file backend it regenerates the milestone files' `## Items` sections) |
| `rota milestone index` | regenerate the overview and vision block |

## `rota plan`

| Usage | What it does |
|---|---|
| `rota plan add <milestone>-<unit> --title <text> [--design <ID>] [--repos a,b] [--milestone <M01> [--slice]]` | create a plan stub (issue mode: `<#N>`, `<B7>` or, in an umbrella, `<repo>:<N>` item key, milestone optional); refuses (exit 2, nothing written) a title that front matter could not read back, as `design add` does; `--slice` with `--milestone` drops the key and mints the next `S<NN>` one |
| `rota plan list [--milestone M01]` | list plans |
| `rota plan show <key>` | print a plan |
| `rota plan put <key> --body-file <path\|->` | replace a plan's text; refuses (exit 2, nothing written) a blank body |
| `rota plan rm <key>` | delete a plan |
| `rota plan validate-docs <key>` | check doc-by-path deliverables; a missing plan exits 3, while a read failure exits 5 with its OS cause |
| `rota plan rename-check <old> [-- <pathspec>…]` | files that mention a name |
| `rota plan uncertain <ID>` | uncertainty pre-flight for an item |
| `rota plan check <key>` | issue mode: every acceptance criterion of the item has a task, every task serves a criterion and has a Verify step; exit 1 lists the gaps |
| `rota plan pass <key> <AC-n> (--proof <sha>:<check> \| --decision <comment>)` | issue mode: mark one acceptance criterion met by a proof row (as `rota proof show` prints them), or by a decision-marker comment on the item (its id or URL, authored by someone with write access; any other comment, or a tracker that cannot report access, exits 4; exclusive with `--proof`) |

## `rota design`

| Usage | What it does |
|---|---|
| `rota design add <ID> --title <text>` | create a design stub; refuses (exit 2, nothing written) a title that front matter could not read back (a line break, surrounding space, or a string wrapped in `[ ]`) |
| `rota design list` | list designs |
| `rota design show <ID>` | print a design |
| `rota design put <ID> --body-file <path\|->` | replace a design's text; refuses (exit 2, nothing written) a blank body |
| `rota design rm <ID>` | delete a design |
| `rota design amend <ID> --section <heading> --mode <append\|replace> --body-file <path\|->` | amend one section of a design |

## `rota spike`

| Usage | What it does |
|---|---|
| `rota spike add <name> --question <text>` | create spike/<name> and its file |
| `rota spike finish <name>` | mark a spike done |
| `rota spike list` | list spikes |
| `rota spike show <name>` | print a spike file |

## `rota proof`

| Usage | What it does |
|---|---|
| `rota proof add <ID> --check <text> --result <PASS\|FAIL> --evidence <text> [--sha <commit>]` | append a proof row; a `--check` or `--sha` that contains ` · ` (the row's field separator) exits 2; in an umbrella, run it in the item's sub-repo or pass `--sha` |
| `rota proof record <ID> [--base <ref>] -- <cmd>...` | run the command and append a proof row measured, not typed: PASS for exit 0, FAIL otherwise; exits 0 or 1 to match; a command text (the row's check) that contains ` · ` exits 2, as for `proof add`; in an umbrella, run it in the item's sub-repo: the command runs at the top of that checkout; prints a `cwd:` line (`data.cwd`); PASS and FAIL both save combined stdout and stderr in a mode-0600 log under the gitignored project temp root, print its path on stderr and return `data.log`; FAIL also keeps the `data.logPath` alias and prints the last 20 lines of output (`data.outputTail`) and `log: <path>`; a log-write failure warns without changing the verdict or row and omits `data.log`; when the row cannot be saved it exits 5 and the message still names the command's exit code (and the log path when available) |
| `rota proof show <ID> [--count]` | list an item's proof rows |

## `rota debug`

| Usage | What it does |
|---|---|
| `rota debug counter init <bugId>` | start the counter for a bug |
| `rota debug counter record-attempt --hypothesis <text> --commit <hash>` | record a pending fix attempt |
| `rota debug counter fail` | mark the last attempt failed |
| `rota debug counter pass` | mark the last attempt passed |
| `rota debug counter show` | print the counter state |
| `rota debug counter summary` | Iron Law halt note |
| `rota debug counter clear` | delete the counter |
| `rota debug verdict <bugId> --verdict <PASS\|FAIL> [--body-file <path\|->]` | record whether a fix held and route on the item's failed-fix count |
| `rota debug reset <bugId> --reason <text> --confirm --confirm-note <answer>` | start an item's failed-fix count again (manual gate) |
| `rota debug work-fix attempt <ID> [--task <N>]` | record a `/rota-work` Step 7 fix attempt; exit 4 on the fourth since the last PASS or reset |
| `rota debug work-fix pass <ID> [--task <N>]` | a verify passed: start the item's attempt count again |
| `rota debug work-fix reset <ID> [--task <N>] --reason <text> --confirm --confirm-note <answer>` | start the attempt count again (manual gate) |

## `rota worker`

| Usage | What it does |
|---|---|
| `rota worker pool init --slots <n> [--base <branch>] [--session <name>]` | create the slots' worktrees and register them |
| `rota worker pool list` | list the registered slots |
| `rota worker pool reap (<slot>... \| --all)` | remove slots, their worktrees and branches |
| `rota worker reset <slot> [--task <id>] [--check-only]` | refuse a slot that holds work, else cut a fresh task branch |
| `rota worker inbox <slot> [--ack [--upto <seq>] \| --handled <seq> --reason <text> \| --returned <seq> --reason <text> \| --all]` | the relays `round review-relay` and the base retarget wrote to the slot's durable inbox; `--ack` marks them read (`--upto` bounds it to what the listing showed) without resolving an actionable request; `--handled` or `--returned` resolves one REVIEW/BASE request with a reason; `--all` lists history, returned requests included. `worker done` refuses (exit 4) while mail is unread or an actionable request is pending |
| `rota worker reply <slot> --body-file <path\|->` | answer a reviewer on the slot's PR through the tracker; the comment carries a `worker-reply` marker |
| `rota worker dispatch <slot> --body-file <path\|-> [--task <id>] [--relay [--pr <ref>]] [--round <n>] [--boot-timeout <s>] [--kind <claude\|codex>]` | send a brief into a slot's session; with `--relay` the relay is logged against the queued PR it names (`--pr <ref>` picks it, a [PR reference](#pr-references)), and a body that names several of the slot's queued PRs exits 4 until `--pr` says which one; refuses (exit 5) a human draft on the prompt line, and any dialog except the autocompact picker (`blockedBy: dialog`), which it dismisses once with Escape |
| `rota worker poll [<slot>] [--settle <seconds>] [--lines <n>]` | classify slot states from their panes |
| `rota worker done <slot> [--base <ref>] [--attempt <id>] [--outcome done\|partial\|failed] [--summary-file <f>] [--require-red] [--final-slice]` | the last step before `ROTA-DONE`, after the PR is open and pushed; exit 4 on a dirty worktree or when `origin/<branch>` is absent or not HEAD (`data.dirty`, `data.unpushed`; `--outcome failed` skips both); warns (exit 4 with `--require-red`) when `work.tdd` is on, non-test Go changed and no proof row is a FAIL, and likewise when that diff cannot be computed (`data.noRedUnchecked`); `--outcome` with a three-line summary types how it ended (`partial`/`failed` skip the `test.fast` proof check and hold the PR out of the gate until a relay or transfer, except a `partial` whose criteria are all met, which the gate lifts and audits); with `--proof`, prints a `proof cwd:` line (`data.proofCwd`) and a failed proof's refusal carries the output tail; exit 4 on a stale `--attempt` (the id from your brief; the assignment was reclaimed or transferred) or unless the slot's item has a PASS `test.fast` proof row at the branch HEAD (`rota proof record`), exit 4 on unmet explicit `AC-n` criteria for tracker items the PR closes across the lead and open bundle members (lists each criterion and its `rota plan pass` command; non-closing slices and file-mode items keep their existing flow); partial/failed outcomes disclose unmet ids and reasons on the summary's third line and skip that refusal; a slot holding a round-minted architecture-review item skips the push, proof and acceptance checks, since that worker ends with filed issues, not a PR (a matching title alone does not count); else mark the slot done |
| `rota worker send <slot> (--blocked <question> \| --question <text> \| --heartbeat)` | a worker's typed event on its own slot, read by `round wait` and `worker poll` before the pane: `--blocked` and `--question` mark the slot blocked with the text as evidence and write a ledger row, `--heartbeat` only refreshes the stall clock; works on herdr, tmux and solo |
| `rota worker gate <slot> --base <branch> [--check-only] [--no-verify] [--final-slice] [--ignore-autopilot] [--confirm --confirm-note <answer> \| --approval <escalation> \| --escalate]` | merge gate for one slot's branch or PR; exit 4 while an autopilot watch is armed (`blockedBy: autopilot-armed`, because the tick trains reviewed PRs itself; `--ignore-autopilot` overrides), when `ship.mergeApproval` needs a human or `test.full` is empty (`blockedBy no-verify`, unless `--no-verify`) or the PR body does not close the slot's issue (`blockedBy closes`, unless the issue is labelled `partial-slice`), or the forge says a PR closes a `partial-slice` issue (`blockedBy closes`, unless `--final-slice`; a forge that cannot report closing references skips this and notes `CLOSING-REFS-UNKNOWN`), `--escalate` asks on the thread, `--approval` cites the answer; the change tier can swap `test.full` and `test.e2e` for `test.docs` or `test.small` (note `GATE-TIER`; `--json` gains `tier`, `tierReason`, `skipped`); a PR is named as a [PR reference](#pr-references) |
| `rota worker train <slot\|PR>... --base <branch> [--plan] [--order <list>] [--land-green] [--on-fail stop\|bisect] [--no-verify] [--final-slice <member>]... [--integration <name> [--onto <name>]] [--ignore-autopilot] [--confirm --confirm-note <answer> \| --approval <escalation> \| --escalate]` | merge several PRs in a conflict-minimising order (or `--order`) in a scratch tree (refused with exit 4, `blockedBy: autopilot-armed`, while an autopilot watch is armed, unless `--ignore-autopilot`), verify once, land them all on a pass; a red train bisects to the first member that breaks it, or with `--on-fail stop` ends at the failed run with no culprit; `--plan` previews the conflicts and the largest conflict-free subset with a ready train line, running nothing; the highest member change tier can swap `test.full` and `test.e2e` for `test.docs` or `test.small` (note `GATE-TIER`; `--json` gains `tier`, `skipped`); `--integration <name>` lands nothing on the base (`--on-fail stop` ends a red verify at the failed tests; `--no-verify` builds and pushes without the verify, leaving it to the gate): it merges the PRs into the pushed `integration/r<round>-<name>` branch, verifies it, files an interaction item on a conflict or interaction, and on a pass opens one PR to the base; `--onto <name>` stacks the branch on another open integration branch, its PR targeting that branch until it lands (`--json` gains `integration`; see [integration branch](../usage/parallel-rounds.md#integration-branch) and [stacking](../usage/parallel-rounds.md#stack-an-integration-branch)); a PR is named as a [PR reference](#pr-references) |
| `rota worker refs <integration>` | run `test.refs` in a scratch tree at an integration branch's pushed tip and push one commit of the files it changed, only behind a `look` PASS verdict at that tip (`rota verdict add <branch> --kind look --verdict PASS --sha <tip>`; `verdict add` resolves the remote-only integration branch through `origin/<branch>`). Exit 3 for an unknown or deleted branch, 5 for an unreachable remote, 4 and nothing committed when the approval is missing (`refs-no-look`), a command changed a file outside `test.refsPattern` (`refs-outside`) or failed (`refs-failed`), or `test.refs` / `test.refsPattern` is unset or invalid; `refs-clean` when nothing changed (`--json`: `verdict`, `branch`, `tip`, `commit`, `files`, `changed`; see [renew reference files](../usage/parallel-rounds.md#renew-reference-files)) |
| `rota worker train cancel --request-id <id> [--wait <duration>]` | stop the running train that holds the request id, the same path as SIGINT or SIGTERM: its tests and their process tree stop, its scratch tree goes, the land lock is freed, and its receipt settles as `cancelled` (verdict `cancelled`, `landed` exact, `log` kept). Exit 3 for an unknown id, 4 for one that already settled; nothing is cancelled then. `round status` lists running trains and their ids |
| `rota test run <fast\|full\|e2e> [--base <ref>]` | run `test.<tier>` in order, stopping at the first failure; `{files}` expands to the files changed against base; exit 3 when the tier is empty |
| `rota test lock -- <cmd> [<arg>...]` | run any command holding a slot of the machine-wide test lock (`test.slots`, default 1), queued in arrival order behind earlier waiters (a killed waiter drops out of the line), passing stdin, stdout and stderr through; the exit code is the command's |
| `rota test ledger check` | report expired and malformed entries in `.rota/test-ledger.json`; exit 1 when there are any |
| `rota test flakes` | rank the flaky command and test pairs recorded in `.rota/flakes.jsonl` by repeat count; see [flaky checks](../usage/parallel-rounds.md) |
| `rota test-audit [--check]` | report recorded suite durations and flakes, the Playwright run matrix from `playwright test --list`, test files per module, repeated helpers, test scripts no `test.*` command references and README counts that drift from `--list`; runs no suite. A complete run records an audit checkpoint under the git common dir. `--check` reads only recorded data and the checkpoint and sets `data.telemetry.suggestMaintenance` when `test.audit.maxFullGateSeconds` or `test.audit.prsBetweenAudits` is exceeded; `rota round start` runs the same check and reports it as `data.testAudit`; see [test maintenance](../usage/parallel-rounds.md#test-maintenance) |
| `rota worker prompt-check [--key <file>]` | Codex UserPromptSubmit hook: pass only signed or maintainer input |
| `rota worker session check [--session <name>]` | inside a managed host session? (exit 1 when outside) |
| `rota worker session ensure [--session <name>] [--body-file <path\|->] [--boot-timeout <s>]` | hand the orchestrator off into a host session |
| `rota worker account list` | list accounts with their usage verdict |
| `rota worker account pick [--exclude <name>[,<name>...]]` | name the account with the most headroom |
| `rota worker account assign <slot> [--account <name>]` | put an account's config dir on a slot |

## `rota orchestrate`

| Usage | What it does |
|---|---|
| `rota orchestrate [--dry-run]` | launch the orchestrator: an agent under `rota keepalive run` that starts `/rota-orchestrate`; `--dry-run` runs `rota doctor` and prints what would start |

The agent comes from `orchestrator.harness`.

## `rota skills`

| Usage | What it does |
|---|---|
| `rota skills install [--scope <user\|project>] [--agent <claude\|codex\|all>] [--overwrite] [--current-account] [--stub \| --full]` | write the skills into the agent skill directories; the default for fresh roots (`--stub`) writes each `SKILL.md` as a stub that tells the agent to run `rota skills get <name>` and drops the skill's other files, which `get` serves from a cache keyed by version and digest; `--full` writes the full text for harnesses that cannot run a command when a skill loads; reinstall keeps the manifest's recorded mode unless a mode flag is given; both flags exit 1 |
| `rota skills status [--scope <user\|project>] [--agent <claude\|codex\|all>] [--current-account]` | compare the installed skills with this binary and list edited, missing and unmanaged paths (a file rota never wrote where a skill file belongs); a stub root is compared on its skill set and frontmatter and the changed skills are named; it lists the agents it cannot install for; a corrupt manifest exits 5 (`rota skills install` repairs it) |
| `rota skills list` | name the skills embedded in this binary and its version |
| `rota skills get <name> [--references \| --reference <file>]` | print an embedded skill's `SKILL.md` as the binary carries it (first line `Base directory for this skill: <dir>` in the cache keyed by version and digest, last block `Files this skill links to:` with absolute paths; a cache failure prints the text with a warning), list its reference files, or print one; exit 2 on an unknown name or reference (the known ones are listed) or when both flags are given |
| `rota skills layout <skills-dir>` | list the files under each `rota-*/` folder of a source tree that the supported skill layout rejects (anything but `SKILL.md`, flat sibling markdown and `agents/*.yaml`), plus any symlinked `rota-*` folder; one `<skill>/<path>` per line, `--json` gives `{"violations": []}`; `test/validate-skills.py` and `scripts/codex-plugin.sh` read the rule through it; exit 1 on an unreadable directory, 2 without one |
| `rota skills files <skills-dir>` | list what the binary ships for each skill of a source tree: its own files plus the references it reaches, one `<skill>/<path>` and its source path (TAB-separated) per line, `--json` gives `{"files": [], "pairs": [{"path", "source"}]}`; `scripts/codex-plugin.sh` copies exactly this list; exit 1 on an unreadable tree, 2 without a directory |
| `rota skills links <file>...` | print the relative link targets of each markdown file, the same set `skills get` lists in its footer (code spans, fences, URLs and anchors excluded; `x.md#sec` is `x.md`); one target per line for a single file, `<file>\t<target>` for several; `--json` gives `{"files": [{"file", "links", "siblings"}]}` (`siblings` is the flat-markdown-sibling subset, `skills.FlatSibling`); `test/validate-skills.py` reads links through it; exit 1 on an unreadable file, 2 without one |
| `rota skills update [--scope <user\|project>] [--agent <claude\|codex\|all>] [--overwrite] [--current-account] [--stub \| --full]` | refresh the skill directories that already have a manifest, each in its recorded mode unless a flag switches it (a manifest with no mode is full); both flags exit 1; a corrupt manifest exits 5 and nothing is rewritten (`rota skills install` repairs it) |
| `rota skills uninstall [--scope <user\|project>] [--agent <claude\|codex\|all>] [--overwrite] [--current-account]` | remove what rota installed; a corrupt manifest exits 5 and nothing is removed (`rota skills install` repairs it) |

Link scanning skips fenced examples until a closing fence uses the same character
and at least as many backticks or tildes as the opening fence. Shorter nested fences
leave the example's links excluded.

## `rota round`

The orchestrator's verbs for a [parallel round](../usage/parallel-rounds.md). All of them read and write `.rota/workers.json` and the round lease.

| Usage | What it does |
|---|---|
| `rota round start [--scope <slate\|milestone\|next\|open>] [--items <ID>[,<ID>…]] [--slots <n>] [--base <branch>] [--holder-pid <n>] [--consume-handoff]` | take the orchestrator lease, provision the roster, list candidates; report the `/rota-pause` orchestrator note (`--consume-handoff` archives it) |
| `rota round candidates [--scope <slate\|milestone\|next\|open>]` | list the items the round's scope allows, with readiness |
| `rota round architecture [--check] [--skip --note <text>] [--holder-pid <n>]` | show the architecture-review counter; when a review is due, mint one item per area and assign them to idle slots. `--skip --note` skips the cycle: it restarts the counter and records the note, which the counter output then shows |
| `rota round scope <ID> --body-file <path\|->` | record the scope an explorer inferred for an item with no `## Touches` or `Subsystem:`: up to ten bullets and a last line `scoped.` (else exit 4), stored as a comment of kind `scope`; overlap compares it warn-only (`candidates --json` shows each item's `scopeSource`) |
| `rota round assign <ID> [--agent <name>] [--tier <light\|standard\|heavy>] [--tier-reason <text>] [--kind <claude\|codex>] [--model <id>] [--settled-file <path\|->] [--siblings <ID>[,<ID>…]] [--bundle <ID>[,<ID>…]] [--check-only] [--accept-overlap] [--accept-open-pr] [--accept-cross-milestone] [--accept-needs-human] [--accept-batch] [--holder-pid <n>]` | check an item's readiness and hand it to a slot; without `--agent` it skips a slot a running gate or train holds when another free slot exists; with `--agent`, a done slot may take the next issue while a gate or train holds its own PR (the PR moves to the review list first); `--accept-open-pr` allows a redo for the same agent or a head outside the round-branch naming scheme; another agent's round head refuses with `blockedBy: open PR` and a `round transfer <ID> --to <agent>` hint, creating no branch, claim or slot binding, unless no slot holds the issue: then `--accept-open-pr --agent <slot>` adopts that PR as `round transfer` does (not with `--check-only`, `--bundle`, `--take-over` or `--reclaim-stale`, nor past a hold on the item); accepted redos await the worker's own done; the issue's `harness:`/`model:` labels pick the harness and model; an issue that mentions a smoke section (and a project that sets `test.smokeSectionsDir`) gets the next free number reserved on the slot and named in the brief; a `best-of:2` issue goes to two slots at once (see `round pick`); `--bundle` hands the slot member issues beside `<ID>` as one unit, at most `round.bundleMax`; an item labelled `needs-human` or `needs-info`, or a deferred finding whose source PR is open, is `not ready` unless `--accept-needs-human` (see [Bundles](../usage/parallel-rounds.md#bundles-one-worker-several-small-issues)) |
| `rota round wait [<slot>…] [--timeout <seconds>] [--settle <seconds>] [--lines <n>]` | block until a worker needs attention; adds an assignment line (`assignNudge`; start a due reviewed landing first, then assign while it runs; file backends assign first) for a done slot with a ready candidate and a `nudge train` line (`trainNudge`) when two or more reviewed PRs wait on one base (conflicting pairs get a `nudge train-conflict` line and are left out of the named train) |
| `rota round watch [--heartbeat <seconds>] [--poll <seconds>] [--forge-poll <seconds>] [--settle <seconds>] [--lines <n>] [--autopilot [--base <branch>] [--holder-pid <n>]]` | background watch: exit on a slot, PR or escalation change, or at a heartbeat, with the same nudges as `round wait`; `--autopilot` runs a tick on every wake; an autopilot watch exits when `round.roster` changes, so a new roster takes effect on the next arm |
| `rota round tick [--observe] [--base <branch>] [--holder-pid <n>]` | one autopilot pass: repair safe drift, merge finished PRs behind the gate, assign ready items (`autonomy.level: auto` only; exit 4 otherwise). `--observe` lists what the pass would do without doing it, under any level. A round already stopped by `round wind-down` (or without a lease) when the pass starts is refused; a stop that lands mid-pass halts the later phases, keeps the state of the work already done and exits 0 with `stopped: true` and `stoppedReason`, so the merges it made are reported |
| `rota round status` | list the round's slots with host, PR and drift, plus the support queue when configured; a bundled slot shows as `1559 (+#1563, +#1564)` |
| `rota round summary [--round <n>]` | the round's issues, slots and accounts: wall time, lead times split into waiting for review, review, waiting to land and verify, red-train rate, bounces per merged PR and by cause, flake recoveries and quota share |
| `rota round reconcile [--apply]` | report drift between registry, host, git and forge; `--apply` repairs the safe kinds, including parking slots whose PR merged |
| `rota round report <slot> --state <done\|blocked\|idle\|dead\|limited> [--evidence <text>] [--pr <url\|number> \| --issues <#a,#b>] [--attempt <id>]` | record a solo worker's result: state and PR (or, for a review item, the issues it filed); `--pr` takes a number, `#N` or a URL (not `!N`, so narrower than a [PR reference](#pr-references)); exit 4 on a stale `--attempt` |
| `rota round escalate send <number|key> [--pr] [--slot <name>] --title <text> --body-file <path\|-> --options <text>… --recommend <n> [--cost-if-wrong <text>] [--timeout <seconds>]` | ask the human on an issue or PR thread; exit 4 without at least two `--options` and a `--recommend` |
| `rota round escalate check [<id>…]` | look for the human's answers; a bare `ok`, `yes` or option number resolves to that option |
| `rota round return <slot> --reason <text> [--note-file <path\|->] [--holder-pid <n>]` | a worker hands its issue back: park, comment, release |
| `rota round transfer <issue> --to <slot\|human> [--tier <light\|standard\|heavy>] [--tier-reason <text>] [--kind <kind>] [--model <id>] [--cap-reason <ambiguous-criteria\|tier>] [--note-file <path\|->] [--settled-file <path\|->] [--accept-overlap] [--holder-pid <n>]` | move an assigned issue (a bundle lead takes its members along; the brief carries the assign's settled answers plus any `--settled-file` text, added after them) to another slot or to the human; `--kind`/`--model` override the issue's `harness:`/`model:` labels as in `round assign` (exit 2 with `--to human`); at the bounce cap `--cap-reason` records why (`ambiguous-criteria` with `--to human`, `tier` with a slot) and `round summary` counts it; an issue handed to the human with `--to human` goes back to a slot the same way (the receiver claims it and the `needs-human` label goes); a receiver whose held PR already merged is parked, a dirty worktree salvaged; the work branch is checked out in the receiver before the claim moves, detached first from the freed sender's worktree, and a branch held by any other worktree refuses with `blockedBy: slot busy` before anything moves; an issue no slot or queued PR holds, whose open round PR lost its slot (reaped) or its claim (released), is adopted: the receiver takes the PR, its branch and the issue's claim, the gone owner's claim is released and the bounce count stays; a live slot's or the support machine's claim refuses, as do an orphaned bundle PR and two orphaned PRs |
| `rota round switch <slot> [--account <name>] [--kind <kind>] [--model <id>] [--note-file <path\|->] [--holder-pid <n>]` | move a slot that holds work to another account (with `--kind`, another harness) in place: commit the dirty paths as `wip: checkpoint before switch` with the slot's `Rota-Attempt` trailer, push, record the account and relaunch the slot with its own brief plus the checkpoint; issue, claim, attempt, bundle, branch and PR stay; an account at its limit refuses with `blockedBy: limited` before anything is written; `rota limit watch` calls it when no idle slot can take a limited slot's issue |
| `rota round reclaim <slot> [--force] [--note-file <path\|->] [--holder-pid <n>]` | free a dead or stalled slot and make its issue assignable; an `unverifiable` slot (host unreachable, pane unreadable, stale handle) exits 4 with the reason unless `--force`, and `--force` still refuses when the host cannot be asked at all |
| `rota round review-relay <slot>` | relay new review input on a done slot's PR to its worker as a counted bounce (`REVIEW` relay); at `round.freshAt` transfer to a free slot instead, with the open findings in the brief and the waiting comments in its inbox; at `round.maxBounces` escalate on the PR instead, exit 4; never gates or merges |
| `rota round bounce <ID> [--head <sha>] [--slot <slot>]` | count one by-hand review bounce of an item; without `--head`, use the holding slot or queued PR's branch tip when available; the same explicit or inferred head twice counts once; `--slot` names the slot holding the bounced PR so a best-of attempt gets its own ledger row; exit 4 when `--slot` names a slot outside the pool (nothing written), or once the item is at `round.maxBounces`, then transfer it to a higher tier or `--to human` |
| `rota round accept <ID> [--issues <#a,#b>] [--gist <text>]` | close a finished round-minted architecture-review item, or a `decision:research` item with a finding comment, with no PR: comments the filed issues (or the gist), completes it without proof, releases its claim and frees the slot; `--issues` supplies them when the slot recorded none; a research item needs `--gist`, the line for the milestone's decision log; a repeat on a closed item is `changed: false` |
| `rota round pick <ID> --pr <N> --reason-file <path\|-> [--holder-pid <n>]` | `best-of:2` issue: name the winning PR; close the other attempt's PR with the reason, keep its branch |
| `rota round support offer <ID>… [--withdraw]` | main only, with `round.support` set: pin issues `machine:<round.support>` for the support machine, or take the pin back with `--withdraw`; exit 4 `blockedBy: site` if offering would overwrite another machine’s pin (remove it first), `blockedBy: claimed` for an issue a main slot or claim holds (offer or withdraw); a withdraw also releases the support machine's own claims, `blockedBy: config` with `round.support` empty, `blockedBy: role` on a support machine |
| `rota round support return <ID> --reason-file <path\|->` | support machine only: hand an offered issue back to main. Posts the reason as a `feedback` comment and removes the `machine:<round.support>` pin, so main's candidates list the issue again; exit 4 `blockedBy: role` on main, `config` with `round.support` empty or no issue tracker, `claimed` while a slot of this round holds the issue; an issue without the label is a no-op |
| `rota round support enable <name>` / `disable` | main only: write `round.support` (the support machine's name) to the tracked `.rota/config.json`, or remove it; commit the change so the support machine gets it; exit 2 for the reserved name `main` or a name that is not lowercase letters, digits and `-`, exit 4 `blockedBy: backend` when `issues.source` is `file`, `blockedBy: role` on a support machine |
| `rota round wind-down [--no-verify] [--holder-pid <n>]` | re-verify the base, park every slot, release the lease |
| `rota receipt show <request-id>` | after a lost response: report whether the call under that id applied, as `completed` (with the stored `result`), `cancelled` (a train stopped by `worker train cancel` or a signal; settled, with the stored `result`), `pending` or `absent`; `absent` is not proof nothing happened |

**Request ids.** `round assign`, `round transfer`, `round reclaim`, `round pick`, `round return`, `round report`, `round tick`, `round escalate send`, `worker gate` and `worker train` take `--request-id <id>` and keep a receipt per call in `.rota/receipts.json` (gitignored, pruned by `round wind-down`). Without the flag the verb mints an id and prints it as `requestId` in `--json`. A retry with the same id and the same inputs (arguments, the content of `--settled-file`/`--body-file`/`--note-file`/`--reason-file`, and for `gate` and `train` the head of each branch judged) returns the first result and applies nothing (`replayed: true`, `changed: false`). The same id with other arguments exits 4 with `blockedBy: request-id`. A gate or train that ends in a verdict (`verify-failed` and the like, exit 1) is finished, not pending: a replay returns the verdict with exit 1. This includes environmental verdicts (`base-moved`, `verify-timeout`, `check-broke`, `merge-failed`, `ci-not-run`): a retry under the same id replays the stored failure, it does not rerun. After a push the same id is refused (exit 4, `blockedBy: request-id`), since the head is part of the fingerprint. To rerun, make a fresh call without `--request-id`, after a push if the head should change. A call that failed part way (a flaky `gh`, a lost pane) records `failedStage` and `residualResources`, and its error hint names the stage and the id; the retry runs again and resumes from the stage that failed (`resumedFrom` in the result). A call that wrote nothing (exit 2 to 4, or `--check-only`) leaves no receipt.

After a lost response (a timeout, a broken pipe, a `write | jq || write` whose `jq` failed), run `rota receipt show <request-id> [--json]` with the id of the first call, never the same write again. It reads `.rota/receipts.json` and exits 0 with `state`: `completed` (the call applied; `result` holds the stored data), `pending` (it stopped part way; replay it with the same id and arguments) or `absent`. `absent` is not proof that nothing happened: a call still running, a pruned receipt, a call that wrote nothing or a receipt that failed to record all leave none, so inspect the affected state before you re-run.

`round escalate check` is read-only and has no id. Two concurrent calls with one id run the mutation once: the second waits on a claim lock (`.rota/receipts.json.<hash>.lock`, at most 10 minutes, then a retry error) and replays. A reused `round tick` id replays the first tick, so give each tick a fresh one. `gate` and `train` take the branch head from the gate's own target resolution, so a queued or adopted PR gets a real head (a bare external PR's head comes from the forge). A push under the same id is refused, not replayed.

A second `round start` is refused (exit 4) while another orchestrator holds the lease. `round wait` exits 1 on `--timeout` with `data.timedOut: true`, which is an answer, not a fault.

## `rota agents`

| Usage | What it does |
|---|---|
| `rota agents write [--check]` | write `.claude/agents/rota-{explorer,implementer,reasoner}.md`, and `.codex/agents/rota-*.toml` when Codex is configured, from the `roles.*` and `round.tiers.*` config |

Idempotent. Exit 4 when a target exists without the generated-by-rota header (nothing is written) or a role's effort is one Codex cannot express. `--check` writes nothing and exits 1 when a file is missing or has drifted. See [configuration](../usage/configuration.md#roles-keys-and-rota-agents-write).

## `rota prompts`

| Usage | What it does |
|---|---|
| `rota prompts list` | list the reporting sections with their saved revision and upstream status |
| `rota prompts show <section>` | print the effective text, the revision, the recorded baseline, the current default, the override and the history |
| `rota prompts save <section> --expect <n> --body-file <path>` | save a reporting override as revision `n+1` |
| `rota prompts adopt <section> --expect <n>` | follow the current built-in default as revision `n+1`, keeping the history |
| `rota prompts restore <section> --expect <n> --revision <r>` | copy revision `r` as revision `n+1`, with the baseline it recorded |

Team overrides of the agent report formats, stored in the tracked `.rota/prompts.json`. The sections are `agents.explorer.report`, `agents.implementer.report` and `agents.reasoner.report`; any other name exits 2. A save never changes the agent files: `rota agents write` activates it. A write whose `--expect` is not the current revision exits 4 and leaves the store and the draft untouched; so does a write to a removed section. Status is `default` (never saved), `unchanged` (also a latest revision that adopts the default, which follows it), `changed` (the built-in default moved since the override's baseline) or `removed`. A malformed or symlinked `.rota/prompts.json` exits 1 on every verb and is never rewritten. See [configuration](../usage/configuration.md#team-report-overrides).

## `rota doctor`

| Usage | What it does |
|---|---|
| `rota doctor` | preflight: git, host, forge, accounts, herdr hook, orchestrator hooks, skills, codex |

Read-only, runs without `.rota/`. Exit 1 when any check fails; every failure carries a `hint` with the fix. See [preflight](preflight.md#rota-doctor).

## `rota reap`

| Usage | What it does |
|---|---|
| `rota reap [--kind <process\|worktree\|branch\|tab\|lease\|skillcache\|tmp\|systmp>[,…]] [--apply]` | list, and with `--apply` remove, what a round left behind that nothing live owns (orphaned processes in rota-owned paths stay listed only unless `process` is explicitly named in `--kind`), the extracted skill trees of other rota versions and your leaked `rota-smoke.*`/`rota-gate-tmp.*`/`rota-review-*` dirs in the system temp dir (so a bare `--apply` deletes there too) |

Previews by default. It never kills a running agent and never deletes work: a candidate that holds uncommitted changes or unmerged commits is listed with `held` and left alone. A worktree the main checkout's `node_modules` links into (npm or pnpm symlinks) is held too, with the repair to run, and so is one whose links cannot be verified. Exit 1 under `--apply` when a deletion failed. Exit 5, with nothing listed or deleted, when `.rota/workers.json` exists but does not parse; `rota worker pool reap` refuses the same way.

## `rota layout`

| Usage | What it does |
|---|---|
| `rota layout [--project <dir>]` | show each project's panes as `split`, `tabs` or `mixed` |
| `rota layout split [--project <dir>]` | fold the live workers into the orchestrator's tab as one grid (wide screen) |
| `rota layout tabs [--project <dir>]` | give every worker a tab of its own again, labelled with its slot (narrow screen) |

`split` and `tabs` are remembered for the round (`layout` in `.rota/workers.json`): later spawns join the grid while it is `split`. A new round starts in tabs.

herdr only; a tmux or solo round is skipped. Moves live panes without restarting or typing into them, and never steals focus. See [parallel rounds](../usage/parallel-rounds.md#layout).

## `rota hook`

| Usage | What it does |
|---|---|
| `rota hook install [--scope <project-local\|project\|user>] [--wrap-statusline]` | merge the hooks and the statusline into a Claude Code settings file; a symlinked file stays a link (its target is written) and keeps its mode; a `user` scope link may point anywhere, a `project` or `project-local` scope link only inside the project (the same holds for the instructions file rota writes managed blocks into); a link out of the project, or into a missing or read-only directory, exits 5 naming the link and its target, and is left alone |
| `rota hook uninstall [--scope <project-local\|project\|user>]` | remove what install wrote and restore a wrapped statusline |
| `rota hook stop` | Stop hook: block above the context threshold until a handoff is written, or while workers run with no watch armed |
| `rota hook prompt` | UserPromptSubmit hook: one-line round digest and a missing-watch reminder |
| `rota hook session-start` | SessionStart hook: inject and consume the handoff |
| `rota hook guard` | PreToolUse hook on `Bash\|Edit\|Write`: recall matching path-scoped knowledge and decisions once per session before Edit/Write; deny destructive git and forge merges for worker Bash calls (`ROTA_SLOT` set), exit 2 with a one-line reason |

`install` and `uninstall` are the ones you run; `stop`, `prompt`, `session-start` and `guard` are what Claude Code calls. Default scope is `project-local` (`.claude/settings.local.json`). `install` exits 4 rather than replace a statusline you already have unless you pass `--wrap-statusline`. `stop`, `prompt` and `session-start` always exit 0; `guard` exits 2 to refuse a worker's command. `install` warns when the guard sits only in `project-local` scope, which worker worktrees do not read. See [the worker guard](../usage/parallel-rounds.md#worker-guard).

## `rota statusline`

| Usage | What it does |
|---|---|
| `rota statusline dump [--then <command>]` | record the session state from stdin, then run `--then` with the same input |

A statusline command, not a query: it prints nothing of its own, always exits 0 and takes no `--json`. `rota hook install --wrap-statusline` sets it up around the statusline you have.

## `rota keepalive`

| Usage | What it does |
|---|---|
| `rota keepalive run [--max-restarts <n>] [--breaker <n>] [--backoff <seconds>] [--prompt <text>] [--first-prompt <text>] [--config-dir <path>] [--no-limits] -- <command> [<arg>…]` | run the orchestrator as a supervisor and restart it when it exits with a fresh handoff; `--first-prompt` is appended to the command on the first start only, `--config-dir` sets `CLAUDE_CONFIG_DIR` for it (default: the inherited one) |
| `rota keepalive status` | show the supervisor state and the round lease |

`run` blocks for the life of the orchestrator. Exit 0 when it stopped on `no-handoff` or `interrupted`, 1 on `max-restarts` or `breaker`, 4 when the lease is held by someone else.

## `rota limit`

| Usage | What it does |
|---|---|
| `rota limit watch [--timeout <seconds>] [--settle <seconds>]` | watch the orchestrator and the slots for a usage limit and sleep through it or switch accounts |
| `rota limit status` | show the usage-limit log |

`keepalive run` already runs the watcher; use `watch` for an orchestrator started another way. It refuses (exit 4) under a live supervisor or without the lease.

## `rota verdict`

| Usage | What it does |
|---|---|
| `rota verdict add [<branch>] --kind <review-spec\|review-quality\|second-opinion\|qa\|look> --verdict <verdict> [--sha <sha>] [--body-file <path\|->] [--file-deferred --pr <ref>]` | record a verdict for a branch; `--sha` binds it to the reviewed commit and is refused (exit 4) unless that is the head of `origin/<branch>`; `--pr` is a [PR reference](#pr-references); `--file-deferred` adds each deferred (non-blocking, above `info`) finding to the one follow-up task item for the PR (floor: `review.fileDeferred`) |
| `rota verdict show [<branch>]` | latest verdict of each kind for a branch |
| `rota verdict route [<branch>] --for <ship-review\|ship-second-opinion\|ship-qa\|queue>` | next step for a consumer of a branch's verdict |

Verdicts are `PASS`, `CONCERNS` or `FAIL` (`qa` also takes `INFRA-FAIL`). They live in `.rota/verdicts.json`, which `/rota-ship` routes on.

`rota verdict add --help` prints the complete `--body-file` schema and a copyable JSON example. Save only the bare JSON object to the body file, without Markdown fences. Optional line numbers must be positive integers; omit them when unknown. The body verdict, when present, must match `--verdict`.

The submitted verdict is preserved even when findings are present. A `review-spec` or `review-quality` record also stores the worse of its verdict and the latest verdict of the other of the two at the same commit as `combined`, so recording order does not matter. When that changes the displayed verdict, text output explains the combination; JSON output includes `combinedWhy` alongside `verdict` and `combined`.

A reviewer block (`review-spec`, `review-quality`, a lens, `second-opinion`) that does not parse, or names another verdict than `--verdict`, exits 2 naming the field; resend the error to the same reviewer session once. The verb counts rejected blocks per branch and kind in `.rota/review/reask.json`, and a second one exits 4 (record nothing, tell the orchestrator); the refusal resets the count for the next dispatched reviewer. `qa`, `behaviour` and `review-cross` are never counted and stay at exit 2.

If `.rota/verdicts.json` does not parse, `verdict add` exits 4 with a repair hint instead of overwriting the file: fix or delete the file, then record the verdict again. `rota worker gate` and `ship` refuse with exit 4 too, because an unreadable store would hide a failing verdict. So do the verbs that decide on a fix count (`debug counter init`, `debug counter record-attempt`, `debug reset`, `debug work-fix reset`), because the Iron Law could not halt on an empty read. Other read verbs treat an unparseable store as empty. A missing file is empty everywhere.

## `rota tracker`

| Usage | What it does |
|---|---|
| `rota tracker call [--provider auto\|github\|gitlab] -- <cli-arg>...` | run gh or glab with list limits and rate-limit handling |
| `rota tracker suggest-upstream --title <text> --body-file <path\|-> [--upstream-repo <owner/repo>] --confirm --confirm-note <answer>` | file a rota issue from a learning (manual gate) |

## `rota git`

| Usage | What it does |
|---|---|
| `rota git base` | print the resolved base branch |
| `rota git guard clean [--context <text>]` | fail when the working tree is dirty |
| `rota git guard feature-branch [<branch>]` | fail on the base branch or a detached HEAD |
| `rota git branch <name> --repos <a,b,...>` | create one branch in several sub-repos, or in none |
| `rota git worktree-path <branch>` | print the umbrella worktree path of a sub-repo branch |
| `rota git tmp-dir` | print the project temp root (`.rota/tmp` of the main checkout), created on first use |

## `rota change`

| Usage | What it does |
|---|---|
| `rota change classify [<branch>] [--base <ref>] [--json]` | put a branch's diff against the base in a tier (`docs`, `small` or `full`) from `change.*` and its PR body's `Door:` line, and say why; the tier picks what the gate and train run and the review depth. Read-only; an unreadable input gives `full`, not an error |

## `rota review`

| Usage | What it does |
|---|---|
| `rota review scope [<branch>]` | commits, files, item IDs and origin entries of a branch |
| `rota review brief [<branch>]` | fresh-eyes second-opinion brief for a branch |
| `rota review scaffolding [<branch>] [--base <branch>]` | added diff lines that look like leftover task scaffolding |
| `rota review package [<branch>] [--base <ref>] [--since <sha>]` | write a branch's commits, `--stat` and full diff (`-U10`) to `.rota/review/<branch>.md` and print the path (`data.head` is the branch sha it diffed, the sha to pass `verdict add --sha`); `--since` packages only the branch's own commits after a sha (a merge of the base inside the range is left out); refuses (Resolution) a local head that differs from `origin/<branch>` |
| `rota review prepare <commit>` | prepare a disposable archive tree at the resolved SHA; returns `data.path` and `data.head`, creates `.review/` for caller inputs, and refuses incomplete setup without a checkout fallback; a local branch name whose head differs from `origin/<branch>` is refused (push or fetch first) |
| `rota review cleanup <workspace>` | validate ownership and remove only the prepared workspace; report cleanup failures without widening removal |
| `rota review depth [<branch>] [--labels <a,b>]` | review depth `ship.review` picks for a branch (`full`, `light`, `none`) from its diff size, change tier and the labels given, and why; the diff is against the open PR's base when there is one (`REVIEW-BASE` line; `--json` adds `baseSource`, `pr` or `default`) |
| `rota review queue` | open issues waiting for review |

Scope, brief, scaffolding, package, depth and change classification use the open PR's base when it resolves here, then fall back to the slot or project base. An explicit `--base` wins where accepted. For an open integration branch, all use its fix range; package's `--since` can override it.

## `rota ship`

| Usage | What it does |
|---|---|
| `rota ship body [<branch>]` | build a PR body from a branch's commits: summary, items resolved, and an evidence table from the items' proof rows |
| `rota ship pr <branch> --title <text> --body-file <path\|-> [--items <ID>[,<ID>…]]` | push a branch and open a PR or MR, or reuse the branch's open one; never removes a slot, the current directory or a worktree with changes |
| `rota ship merge <branch> --body-file <path\|-> [--confirm --confirm-note <answer>]` | merge a branch into the base branch with --no-ff; exit 4 when `ship.mergeApproval` needs a human |
| `rota ship pr-merge <pr> [--items <ID>[,<ID>…]] [--confirm --confirm-note <answer> \| --approval <escalation> \| --escalate]` | merge a PR in issue mode; exit 4 when `ship.mergeApproval` needs a human; `--escalate` asks on the approval thread, `--approval` cites the answer; give only one of the three |
| `rota ship finish [<branch>] [--commit <sha>]` | the end of `/rota-ship` in one call: drops the branch's status entry and handoff note, completes still-open items on the file backend (while the PR is open, one that the branch did not close stays open and is named), and reports whether the learn, docs and release triggers fired; it decides and never dispatches a skill; exit 4 when a referenced item has no proof row, for a round worker or in an umbrella project; running it again reports `already finished` |
| `rota ship undo [--cycle <hash>] [--allow-post-merge] [--apply]` | roll back the last cycle merge on the base branch |

## `rota release`

| Usage | What it does |
|---|---|
| `rota release version [--level patch\|minor\|major \| --to <X.Y.Z>]` | print the version file, and the next version with --level or --to |
| `rota release bump (--level patch\|minor\|major \| --to <X.Y.Z>) [--file <path>] [--kind <kind>]` | write the next version into the version file |
| `rota release host` | print the hosting kind of origin |
| `rota release notes --from commits [--since <ref>]` | release notes from commits |
| `rota release changelog <X.Y.Z> --body-file <path\|-> [--path <file>]` | add a release section to the changelog; refuses (exit 3) a leftover `## Unreleased` or `## [Unreleased]` section: fold it into the notes and delete it first |
| `rota release pending` | how much has landed since the last release tag |
| `rota release milestone-check <MNN>` | list the open issues that block a milestone release, then one informational `check:` line with fault and uncovered-criterion counts (`data.check`) |
| `rota release close-milestone <MNN> --release <X.Y.Z>` | close out a released milestone |
| `rota release push <X.Y.Z> [--branch <name>] [--tag-only\|--branch-only] --confirm --confirm-note <answer>` | push the release tag and branch to origin, or one of them (manual gate) |
| `rota release publish <X.Y.Z> --title <text> --body-file <path\|-> [--draft] --confirm --confirm-note <answer>` | create the GitHub or GitLab release, or finish the draft the release workflow made (manual gate) |

## `rota bugreport`

| Usage | What it does |
|---|---|
| `rota bugreport add --summary <text> [--expected <text>] [--verb <verb>] [--harness <name>] [--model <name>]` | record a mistake rota made in `.rota/bugreports.jsonl` |
| `rota bugreport list` | list the open records, redacted |
| `rota bugreport draft <id> [--harness <name>] [--model <name>]` | print the redacted report for a record |
| `rota bugreport duplicates <id>` | search the open issues on the rota repo for a likely duplicate |
| `rota bugreport file <id> --confirm --confirm-note <answer> [--comment <number>]` | file the report on the rota repo, or comment on a duplicate (manual gate) |
| `rota bugreport dismiss <id>` | drop a record without filing it |

A verb that fails with exit 70 writes a record by itself. See [`/rota-bugreport`](../skills/rota-bugreport.md).

## `rota gate`

| Usage | What it does |
|---|---|
| `rota gate list` | list every manual gate and the verbs that enforce it |

A gated verb refuses with exit 4 (`blockedBy: "manual gate"`) at every autonomy level unless `--confirm` and `--confirm-note` carry the human's answer, and appends each approval to `.rota/gate-audit.jsonl`. See [`references/manual-gates.md`](../../skills/references/manual-gates.md).

## `rota init`

| Usage | What it does |
|---|---|
| `rota init [--force]` | create or refresh `.rota/`, the managed blocks and `.gitignore`; in your home directory (no `.rota/` there or above) it refuses and points at `rota projects`, and `--force` inits there anyway; an unset global `test.slots` is seeded from the roster size so round workers do not queue on one test slot (`data.testSlotsSeeded`); `rota setup` offers the same value with its global defaults |
| `rota projects` | list the projects registered on this machine; `rota init` registers, a missing path is marked, not pruned |
| `rota projects cleanup` | delete temporary entries and entries whose directory is gone or has no `.rota/`; mark temporary removals in text and include a JSON `reason`; no preview |
| `rota projects remove <dir>` | drop one registry entry; the directory stays |
| `rota connect add <name> --kind jira\|linear [--site <url>] [--user <u>] [--deployment cloud\|datacenter] --token-stdin` | add or `--replace` a machine-wide tracker connection and store its token in the keychain, else a 0600 file; reports which. `--site` is required for jira; linear defaults to `https://api.linear.app` |
| `rota connect list` | connections with the store holding each secret (`keychain`, `file`, `none`) and whether `ROTA_<NAME>_TOKEN` overrides it; never the secret |
| `rota connect test <name>` | one authenticated read through the connection; exit 1 on an unknown name, no secret or a failed read; exit 5 when this build has no test read for the connection's kind yet |
| `rota connect remove <name>` | drop the connection and clear its secret from every store |
| `rota setup [--force] [--yes] [--set <key>=<value>]... [--save-global] \| --list` | `rota init` plus the main config choices, asked on a terminal; `--yes` takes the value read from the project (go.mod, CI files, the origin host, harnesses on PATH) where there is one, else the default; `--list` prints the questions with each suggestion and its evidence; on a terminal it ends by offering to save the answers (all on first use, else those that differ) as the global defaults, and `--save-global` does that without asking; refuses in your home directory like `rota init`, `--force` overrides; the first question is `round.role`: `support` (in a clone where main ran `rota round support enable`) asks only the machine-local questions, writes them to `.rota/config.local.json` and ends with the doctor's first failing check |
| `rota init check` | is `.rota/` initialized (exit 1 when not) |
| `rota init umbrella (--repos <csv> \| --all \| --list) [--force]` | register sub-repos and make this directory an umbrella, then finish like `rota init`; refuses in your home directory, `--force` overrides |

## Keeping this page current

The tables are generated from the usage lines in the
[verb contract](../contributing/contract/README.md) and the summaries from
`rota <group> <verb> --help --json`. When a verb changes, regenerate the row
rather than editing prose around it.
