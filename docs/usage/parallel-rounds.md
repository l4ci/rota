# Parallel rounds

A round is one orchestrator session plus two to five workers. Each worker is a standing agent in
its own git worktree and terminal tab (herdr or tmux), or an in-harness subagent when there is no
terminal host ([solo mode](#solo-mode)). Each holds one backlog item at a time: a GitHub or GitLab issue, or a `.rota/BACKLOG.md` item on the file backend ([issue backend](issue-backend.md)). Workers implement,
verify and open a PR; they never merge. The orchestrator assigns issues, relays decisions, merges
PRs. The merge gate is the only full verification run.

The orchestrator runs the `rota-orchestrate` skill, which holds the judgment: which issues, how to
read a stuck worker, what to escalate, when to merge. The mechanics are `rota round` verbs, so a round
never polls inside the orchestrator's context. A worker reads
[`skills/references/worker-contract.md`](../../skills/references/worker-contract.md); `rota round assign` points it there.

Running a round on rota itself, with its gate and repo rules, is in
[contributing: rounds](../contributing/rounds.md).

## Round or `/rota-work`

| | [`/rota-work`](running-work.md) | A round |
|---|---|---|
| Sessions | one, with subagents it launches per task | an orchestrator plus standing workers |
| Isolation | a branch or one worktree per cycle | one worktree per worker, reused across issues |
| Unit of work | an item or a batch you pick | one issue at a time per worker |
| Who merges | the session, or a PR you open | the orchestrator, after its own gate |
| Runs unattended | until the context fills | for hours, across restarts ([unattended rounds](unattended-rounds.md)) |
| Setup | none | a host, optionally several accounts, `rota doctor` |

Use `/rota-work` for a handful of items you are watching. Use a round when you have a queue of
well-specified issues that don't touch the same files and you want them merged without you steering
each one. If you run several `/rota-work` sessions by hand today, see [parallel work](parallel-work.md);
a round is the same idea with the assignment, waiting and merging done by verbs.

## 🔧 Setup

1. **A host** for the workers' tabs: herdr (pinned to 0.9.x) or tmux. Leave
   `round.dispatch` at the default `rota init` writes (`subagent`) and `rota round start` detects the
   host from where it runs, falling back to [solo mode](#solo-mode). Set `herdr` or `tmux` only
   to force one.
2. **A backlog.** With `issues.source` set to `github` or `gitlab`, rounds take GitHub (`gh`) or GitLab (`glab`) issues, authenticated. On the file backend (the default) they take `.rota/BACKLOG.md` items and the orchestrator completes them at merge. Commit captured items on the base, or on the milestone branch for an item of an active milestone, before you assign them: a worker reads its item from its own branch, so `rota round candidates` lists one that is only in your working tree as not ready, `rota round assign` refuses it and the autopilot names it in `needsYou`. Either way, workers open a PR against the base and the merge gate merges through the forge, so a project with an `origin` remote needs `gh` or `glab` installed and logged in on the file backend too (`rota doctor` checks it). With `forge.provider: local` (or no `origin` remote under `auto`) there is no PR: workers merge directly (`rota ship strategy` answers `direct`) and the gate never looks for one. See [issue backend](issue-backend.md).
3. **Accounts, if you have more than one.** `round.accounts` maps slots to separate
   config homes (`kind: "claude"` entries set `CLAUDE_CONFIG_DIR`), so workers draw on different usage limits and `rota round assign` can avoid a
   cooling account. The entries are paths on your machine, so they go in `.rota/config.local.json`
   (per developer, gitignored, merged over `.rota/config.json`), not in the tracked file.
   `rota config set` writes the tracked file, so edit this one by hand:

   ```json
   {
     "round": {
       "accounts": [
         { "kind": "claude", "name": "a", "dir": "/path/to/claude-a" },
         { "kind": "claude", "name": "b", "dir": "/path/to/claude-b" }
       ]
     }
   }
   ```

   `rota worker account list` then shows each Claude account with its usage verdict, plus Codex current account quota reports for configured homes, or the caller-current ambient home when none are configured. Codex weekly capacity is display-only; it does not affect account selection. See [Codex weekly capacity](codex-workers.md#read-current-weekly-capacity).

   To keep a login for cross-harness review only, list it in `review.accounts` instead: it never takes a worker issue (see [review and ship](review-and-ship.md#cross-harness-review)). A `round.harnesses` list whose harnesses all have only review logins places no worker: `rota round assign` refuses and names `round.accounts`.

   Claude usage comes from the OAuth usage endpoint, read through the cache Claude Code's status line writes
   (`/tmp/claude/statusline-usage[-<8 hex of sha256(config dir)>].json`, shared with the herdr `limits` mod).
   Rota reuses a valid cache for 5 minutes. It ignores symlinks, files owned by another user and
   cache files larger than 1 MiB. If the caller cancels a quota check, the next scheduling pass can
   retry immediately. The cancelled check leaves the shared cache and retry delay unchanged.

   HTTP errors, transport failures and invalid, incomplete or oversized responses trigger a retry delay.
   Rota stores the server's `Retry-After` value in `<cache>.backoff`, or 300 seconds if none was supplied.
   It caps the wait at one hour when reading the file. No request goes out for that account until the wait ends. Rota also
   writes `<cache>.reason` (the mod ignores it) so a held backoff keeps saying what went wrong; a backoff
   rota did not write reads `backing off after a failed request (retry in Ns)`. The verdict says why a
   reading is missing: `rate limited (retry in Ns)`, `login expired` (401/403), `usage endpoint returned
   <code>` or `usage endpoint unreachable`. A utilization outside 0..100 reads as unknown, not headroom.
   `rota worker account list` marks the account `assign` would take (`<- assign picks this`,
   `"picked": true` in JSON): the one with the most headroom among accounts that are not cooling and have no
   login problem. An unreadable meter is picked only when no account has a readable one.

4. **Issues a worker can pick up.** A candidate needs acceptance criteria or a design or plan note,
   closed dependencies and no file overlap with work in flight (see [Picking issues](#picking-issues)).
5. **Subagent definitions.** `rota init` runs `rota agents write`, which writes
   `.claude/agents/rota-*.md` (and `.codex/agents/rota-*.toml` when Codex is configured): three roles,
   `explorer`, `implementer` and `reasoner`, each on a model tier. Workers hand reading to the
   explorer, code to the implementer and hard thinking to the reasoner by name. Change a role's tier
   or effort with the `roles.*` keys (see [roles keys](configuration.md#roles-keys-and-rota-agents-write)),
   then run `rota agents write` again. `rota agents write --check` writes nothing and exits 1 when a
   file is missing or stale.
6. **Preflight.** `rota doctor` checks all of the above and names the fix for each failure. See
   [doctor and reap](doctor-and-reap.md).

For a round that must survive the orchestrator's context filling or a usage limit, also install the
hooks and run the orchestrator under `rota keepalive run`:
[unattended rounds](unattended-rounds.md). For Codex workers: [Codex workers](codex-workers.md).

## 🚀 Launching a round

```sh
rota orchestrate
```

Bare `rota` does not launch anything: it exits 2 with `missing command`. Use `rota orchestrate` to start the session and `rota setup` in a directory without `.rota/`.

That runs `rota doctor`, stops if a check fails, then opens an orchestrator session that has already
started `/rota-orchestrate`. Nothing is typed into a pane. The session runs under
`rota keepalive run`, so it restarts from a handoff when its context fills.

With the `claude` harness it starts under the account in your `CLAUDE_CONFIG_DIR` if that is set.
Otherwise, if `round.accounts` is configured, it takes the account with the most headroom (the first
one when no meter is readable). `rota orchestrate --dry-run` names it.

Where it opens depends on where you ran it:

| You are | The orchestrator opens |
|---|---|
| In a Herdr App/Core project terminal | the existing terminal runs the orchestrator supervisor |
| In a legacy herdr pane | a new focused tab in that workspace |
| In tmux | a new window in that session |
| In neither, herdr installed | a herdr session `rota-<dir>` with the orchestrator in its first workspace (your terminal attaches to it) |
| In neither, only tmux installed | a tmux session `rota-<dir>` (your terminal becomes it) |
| In neither, no herdr or tmux | in this terminal; workers run as subagents ([solo mode](#solo-mode)) |

`round.dispatch: tmux` skips the herdr-session row and uses tmux. The herdr session is rota's own,
started with `herdr --session rota-<dir> server`; your default herdr session is never driven.
Under tmux and herdr, a spawn answers up to three startup dialogs (theme, trust, bypass). A tmux pane that stays stuck
reports the dialog by name instead of a generic boot timeout.
Tmux sessions and worker windows are addressed by exact name. A missing `w1` window
will not send input to, read from or close `w10`; the same rule applies to session names.
The agent comes from `orchestrator.harness` (`claude`, `codex`, `hermes` or `opencode`; see
[orchestrator harnesses](orchestrator-harnesses.md)). `rota orchestrate --dry-run`
shows what would start.

### Herdr App and Core

Open a project terminal in Herdr App, including a terminal on a connected machine.
Rota uses that terminal's `HC_TERMINAL_SOCKET` and `HC_TERMINAL_ID` to verify the
associated Core. It never starts another Core or a legacy Herdr server. In a
Mac-viewer/remote-Linux setup, install and configure Rota and Codex on the remote
machine; the Mac keeps its app preferences and connection settings.

With automatic host detection, Core markers take precedence over inherited legacy
Herdr/tmux markers. Missing or stale Core markers fail with recovery guidance.
An active round retains its recorded host; changing a setting does not migrate it.
`rota orchestrate` runs the existing keepalive supervisor in the visible project
terminal. An explicit conflicting launch host is refused.

Core workers currently support **Codex and Claude with native OSC 7501 status reporting**.
Rota probes the launch flags and account login, then requires the spawned process
to report readiness. If Codex's "Folder access" dialog appears first, accept the
default "Trust and continue" in the worker terminal, then retry the assign with
the same request id. Rota leaves that dialog untouched. It applies to the
repository root, once per project. Codex keeps the default account unless
configured otherwise. If the dialog remains open at the boot timeout, the error
names it and includes these recovery instructions.
Claude workers need Claude Code's folder trust once per slot worktree. The dialog
defaults to "No, exit", so pressing Enter straight away quits the worker. Select
"Yes, I trust this folder" with Down, then Enter, or run `hc keys <terminal> down`
then `hc keys <terminal> enter` from another terminal. Until then, assign fails
after the boot timeout with an error naming the dialog and the worker's real
terminal address in those commands. Accept it, then retry the assign with the
same request id. Claude Code reports its status to Core itself, and rota skips
the empty-composer check for it (a half-typed human draft is not guarded against;
Core's `blocked` status and rota's dialog check still refuse a send into a
permission prompt or question). OpenCode preflight refuses Core with guidance to
use Codex, Claude or an existing host. No template or legacy integration
installation is required.

Core launches preserve terminal identity inside Codex shell tools with per-run
native `shell_environment_policy.set` values. They read the actual terminal's
`HC_TERMINAL_ID`/`HC_TERMINAL_SOCKET` and fixed Rota slot, attempt, supervisor,
config/state and port-allocation fields when Codex starts. Workers receive their
own new terminal identity. Rota leaves account credentials, environment inheritance,
filters and sandbox/approval policy in place; it writes no Codex home config.
An explicit Codex include allowlist can still remove these values. If a shell
tool loses Core identity, allow the required exact keys in that policy:
`HC_TERMINAL_ID`, `HC_TERMINAL_SOCKET`, `ROTA_SLOT`, `ROTA_ATTEMPT`,
`ROTA_ROUND_HOLDER_PID`, `ROTA_CONFIG_DIR`, `ROTA_CORE_STATE_DIR`,
`ROTA_PORT_BASE`, `ROTA_PORT_BLOCK`, `ROTA_DB_SUFFIX`.
See [Codex shell environment policy](https://learn.chatgpt.com/docs/config-file/config-advanced#shell-environment-policy).
Sandbox initialization or approval errors remain Codex setup errors; Rota does
not automatically change that policy.

```sh
rota config set round.dispatch herdr-core
rota config set round.harnesses '["codex"]'
rota config set orchestrator.harness codex
rota doctor
rota orchestrate
```

Workers are independent Core terminals carrying the launching terminal's existing
app space, without its tab label. A herdr mobile terminal has no space: workers
started from it join the one space that the project's live app terminals share
(a terminal belongs to the project when its or its foreground program's working
directory is inside the project). With no such space, or several, the assign is
refused with exit 5; open an app terminal for the project. The app adopts them into separate persistent
tabs. They survive orchestrator replacement, viewer closure and connection loss.
Closing a worker's pane/tab explicitly ends its terminal. The app may enable Core
`keep`, which replaces a lost program with a shell; this is not agent recovery.
Rota invalidates readiness after program loss/replacement and requires intentional
recovery/reassignment. Keepalive remains responsible for orchestrator handoffs.
Legacy split/tab layout commands do not arrange Core panes. Core creation names
include the slot and a unique suffix for CLI lookup. App 0.1.12 may still show
numeric tab names even when Core reports a slot-specific live title. The observed
Mac Agents sidebar showed distinct native titles, including a `| w1` suffix;
some other views previously showed the shared space name. Titles may be truncated,
and Core creation names/reporting labels do not rename App tabs. Inspect terminal
content and Rota's reported address before closing a worker; a numeric tab name
alone does not identify its slot.
Double-click a tab and use App's normal rename command for a stable short slot
name; Core has no tab-rename API. Rota status and dispatch output include
the exact terminal address; no app configuration or document edits are needed.

Delivery reports distinguish submitted, queued and picked-up input. A successful
Core send alone proves submission. Exact message evidence is needed for queue or
pickup acknowledgment. A fresh echo of the sent relay's opening tag, including
its round and sequence, outside the active composer and queue preview confirms
pickup even for unsigned Claude relays absorbed into a running turn. An earlier
relay or a task brief's tag does not confirm pickup; a relay still visible in a
queue preview stays queued, including an earlier entry when several messages
share one footer. Claude's queue footer counts only beside the active composer;
agent output quoting its label does not establish a queue. The captured Claude
queue layouts have blank padding and an optional spinner above the composer
rule. A queue with tip or todo rows below the spinner has not been captured or
verified. Startup dialogs, missing status and human drafts refuse input; Rota
never answers an unknown dialog. It forces a send in one case only: Core reports
`blocked` and the visible screen shows nothing but a known one-time startup
notice above an empty prompt. A dialog that opens between that screen read and
the send would receive the text and Enter. Each accepted composer needs a
complete read-only styled paint: the guard checks continuation rows as well as
the prompt row, and literal prompt glyphs in drafts remain input. Composer
markers and empty-input placeholders come from the harness adapter selected by
Core's native app identity. Legacy captures infer the adapter from the
composer marker; a placeholder belonging to another harness remains draft
text. Unknown layouts refuse dispatch; clear the draft or resolve the
unsupported rendering before retrying. Retry the same message to reconcile its
saved signed payload. An uncertain send is retained as unknown and never
pasted again automatically. Dispatch reports `delivery: unknown` with exit 5
and a `herdr-core read <address>` command to inspect the original worker's
screen. Retrying the identical dispatch safely checks the saved receipt without
pasting another copy. If the maintainer confirms that nothing was typed, clear
that unknown delivery without sending input:

```bash
rota worker dispatch ben --confirm-not-submitted
```

Then retry the original dispatch or send the next relay. Confirmation keeps the
terminal and signing key and retracts the uncertain relay's provisional log entry,
so retrying it keeps its sequence. It refuses accepted or queued input, positive
pickup evidence and a replaced terminal. It also refuses when Core's turn has
advanced or a previously idle or done worker starts working, even when the
message echo has scrolled away. When native activity blocks confirmation,
inspect the worker's output and treat the message as delivered, or release and
reassign the slot. This refusal keeps the strict turn check even when the
worker was already working at the attempted send and has since finished that
task. A missing delivery receipt reports "no baseline recorded" and refuses
confirmation; the current terminal activity cannot replace that baseline.
The saved delivery records that confirmation was made by hand and when.
Use this flag alone, without a body file
or other dispatch flags. Definite Core rejections, including `invalid_params`,
report not submitted and allow a normal retry without confirmation.

A busy Claude worker can consume a relay during its current turn, and its echo
may leave the bounded capture before the next dispatch. Without reliable echo
or turn evidence, the saved delivery stays `submitted` and blocks the next relay.
`--confirm-not-submitted` refuses this state and names `--confirm-delivered`.
Inspect the original terminal screen and confirm that the worker acted on the
message, then acknowledge that delivery:

```bash
rota worker dispatch ben --confirm-delivered
```

This flag sends no input. It saves the original delivery identity and payload
with a timestamped manual confirmation audit, clears the pending delivery and
lets you send the next relay. The terminal, signing key, relay history and
sequence remain intact. It confirms pickup only; the worker's work stays pending.
Use the flag alone. It refuses unknown deliveries, unreadable screens and replaced
programs. A submitted delivery without evidence or this explicit confirmation
remains blocked; retrying the original message alone may still report `submitted`.

A fresh Core send that fails while checking the terminal, program, screen or
readiness also reports not submitted. A prior delivery receipt keeps its existing
delivery classification. Orca reports not submitted for oversize briefs, invalid
handles, missing saved branches, failed pre-send reads and input that is not ready.
Dispatch keeps these recovery details when it exits with code 6.
Failures after the native send begins keep their existing delivery classification.

The orchestrator does not run that itself. To keep a round moving while the
maintainer has not answered, give the issue to another slot:

```bash
rota round transfer <id> --to <free slot>
```

Transfer parks the stuck slot and leaves its unknown delivery in place, so that
slot stays blocked until the delivery is confirmed. The refusal message names both
paths.

These client receipts do not promise formal exactly-once delivery
against arbitrary concurrent human edits. Ownership records and delivery receipts
live under `$XDG_STATE_HOME/rota/herdr-core` (default
`~/.local/state/rota/herdr-core`); retain them through recovery so cleanup can
verify the original terminal incarnation and observed processes. Before closing a
worker terminal, cleanup also discovers descendants of retained live processes
whose start identities still match, even after the original root exits. It saves
that evidence before closing and refuses cleanup while an observed process
survives or descendant discovery is unreadable.
An uncertain worker creation retains a pending ownership handle in the pool.
Recovery must reconcile its original creation token before closing it; missing
or ambiguous evidence retains the slot and worktree rather than claiming cleanup.

Monitoring reconnects through a fresh authoritative Core snapshot. A raw Core turn
counter, startup/restored idle status, error or exit cannot finish an assignment.
Worker completion, issue acceptance, review and landing gates retain their usual
requirements. Wind-down targets only saved owned terminal identities and verifies
captured processes have exited; an unreachable Core or reused address cannot prove
cleanup. It leaves other terminals and the shared Core running.

The [App/Core validation record](../contributing/herdr-core-validation.md)
lists the tested builds, real round evidence and UI/test limitations.

On herdr, each worker's sidebar line reads `<slot> · <task> · <state>` (for example `ben · #494 · working`),
and your workspace carries a `round` token with the round number and slot counts. Both are display-only
labels under the source `rota`, updated when rota records a state change and cleared when a slot is parked
or reaped. If herdr rejects one, rota prints a single note and carries on. tmux shows no labels.

The orchestrator then does the steps below. To drive a round by hand instead:

```sh
rota doctor                                  # fix every fail it reports
rota round start --slots 2                   # take the lease, make two slots, list candidates
rota round assign 59 --settled-file notes.md    # first idle slot takes issue 59; repeat for a second issue
rota round wait                              # blocks until a worker is done, blocked or dead
rota worker gate ben --base main             # verify on the merged tree, merge on a pass
rota round wind-down                         # re-verify main, park the slots, release the lease
rota reap --apply                            # delete the merged branches and leftovers
```

`rota round wait` returns the slot that needs you. Repeat the round flow until no work is
left. After every `wait`, start any due reviewed landing in the background when the land lock is free,
then give each free slot its next issue before reviewing other PRs. Finish assignments the running
landing would refuse before starting it (see [Merge train](#merge-train)). A slot whose worker reported
done with a PR is free, and `assign` moves its PR to the round's review list. Replace `ben` with the
slot `wait` named, or gate a PR in review by number (`rota worker gate 61 --base main`). Preview `rota reap` without
`--apply` first.

## The round flow

| Step | Verb | What it does |
|---|---|---|
| Check | `rota doctor` | git, jq, host, tracker auth, accounts, herdr hooks, `rota` version, Codex; each failure carries its fix |
| Start | `rota round start` | takes the repo's orchestrator lease, provisions slots, lists ready candidates |
| Pick | `rota round candidates` | the open items that pass the criteria, dependency and overlap checks |
| Review | `rota round architecture` | after `round.architectureEvery` closed non-refactor items, or when a slot is idle and nothing is assignable (at least `round.architectureIdleMinItems` closed and `round.architectureIdleMinHours` since the last review; not in a slate round), mints one architecture-review item per area and assigns them to idle slots |
| Assign | `rota round assign <ID>` | claims the item, marks it in progress, cuts `<agent>/<issue>-<slug>`, starts the worker with a signed pointer brief |
| Wait | `rota round wait` | blocks until one slot needs the orchestrator, then returns it; never poll |
| Watch | `rota round watch` | the background form of `wait`: run it as a background command and it exits when a slot, PR or escalation changes, or at a heartbeat |
| Look | `rota round status`, `rota round reconcile` | the round's rows and drift; `reconcile --apply` repairs what is safe |
| Cost | `rota round summary` | per-issue, per-slot and per-account totals for a round, from the ledger and the gate audit log |
| Ask | `rota round escalate send`, `rota round escalate check` | puts a question to the maintainer on the issue or PR thread and reads the answer |
| Adopt | `rota worker adopt <branch\|worktree> --issue <N>` | registers work another tool started as a hostless slot, after the same overlap check as `assign`; see [adopting](#adopting-work-another-tool-started) |
| Merge | `rota worker gate <slot\|#PR> --base <branch>` | verifies on the merged tree, merges on a pass; a [merge approval](#merge-approval) policy can require a human first |
| View | `rota layout split`, `rota layout tabs` | folds the workers' herdr panes and the orchestrator into one `rota` tab, or back into tabs; see [layout](#layout) |
| Clean | `rota reap` | lists, then with `--apply` removes, what no live slot owns; never kills a running agent |
| End | `rota round wind-down` | re-verifies the base, parks every slot, releases the lease, then prints the round's summary |

Each verb's arguments, data and exit codes are in `docs/contributing/contract/`. Every verb
takes `--json` for a machine-readable envelope.

`rota worker gate`, `rota round watch` and the sharded `test/gate.sh` also report to the terminal
over OSC 7501 (the Program Status Protocol herdr, Ghostty and the Core app read): `working` while
they run, then `done` or `error` (a refused or failing gate is `error`; `test/gate.sh` adds
`progress` as its checks finish). The record goes to stderr, only when stdout and stderr are both
terminals and not under `--json`, so piped and JSON output are unchanged. Terminals that do not
know the sequence ignore it.

## Starting a round

`rota round start` takes the orchestrator lease, provisions the roster slots and lists the
candidates; it starts no agent.

```sh
rota round start --slots 3                    # default round.slots (3); scope from round.scope (default milestone)
rota round start --scope slate --items 12,13  # only these issues
rota round start --scope open                 # every open issue, as it becomes ready
rota round candidates                         # re-read the board with readiness checks
```

- **One orchestrator per repo.** A second `start` is refused (exit 4) and names the holder. A lease
  whose holder is gone is stale: `rota round reconcile` reports it and `rota round start` reclaims it.
  How the lease is stored and who counts as the holder: [lease internals](#internals).
- **Slots** are the first `--slots` names of `round.roster` (`rota init` seeds 8 random names
  for a new project; when the key is unset the fallback is `ben`, `dana`, `nia`, `kit`),
  each `.worktrees/<agent>` on `park/<agent>`. Slots are provisioned once and reused; a healthy
  existing slot is left alone. Running `start` again in the same round keeps its slot count unless
  you pass `--slots`. The worktrees live in the project root under `.worktrees/`, which
  `rota init` adds to `.gitignore`.
- **Scope** is which issues the round may take: `slate` (only `--items`), `milestone` (the open
  items of the active milestones), `next` (the same, then the next planned milestone whose
  dependencies shipped) or `open` (every open item nobody outside the round has claimed or labelled in progress; readiness and
  overlap decide the order, so a
  round takes newly ready issues without a restart). With no unfinished milestone, `milestone` and `next` offer every open item too. An empty list says why and which command to run. Assign refuses anything outside it. Running
  `start` again in the same round keeps the recorded scope and slate unless you pass `--scope`;
  `--scope slate --items …` replaces the slate. See [round keys](configuration.md#round-keys).
- **Base** is `git.baseBranch`, or the branch you pass with `--base`. Running `start` again in the same
  round keeps that branch, and wind-down verifies it. A slot on a milestone issue stays on its
  milestone branch.

### Picking issues

Candidates carry four checks, and a fifth when an item on the file backend fails it:

- `criteria`: acceptance criteria, or a design or plan note. Acceptance criteria in the `assign --settled-file` text count too.
- `template`: every feature, including Cosmetic, has Acceptance and Out of scope headings. Missing headings are named; an assign `--settled-file` brief can supply them. Fresh assignment enforces this check; resuming a slot's own issue or deliberately redoing an existing open PR does not enforce it again. Research and decision items are exempt. Bugs and tasks have no required template sections. This checks presence only, so an empty heading or "nothing noted" counts. Existing items need no migration: add the missing headings to the body or supply them in the brief. `rota item ready` reports the same required headings.
- `dependencies`: every `## Depends on` reference is closed. One that cannot be looked up fails the
  check, so fix the issue text.
- `overlap`: no shared file or glob with an in-flight slot (a directory-only clash, identical directories included, only warns), from a `## Files` section or the paths the issue
  text names plus the slot's real changes. A `## Touches` section (one bullet per symbol, endpoint,
  schema, migration or config key) adds a scope check: two issues naming the same entry (compared
  exactly, ignoring case and surrounding spaces) clash even in different files, and the overlap is
  listed with a `scopes` field. Without `## Touches` on either side, two issues with the same
  `Subsystem:` field clash on `subsystem:<name>`. By default a scope clash only warns and the item
  stays ready; `round.scopeOverlap: block` makes it fail like a shared file. `--accept-overlap` skips
  both. `assign` copies the issue's `## Touches` into the worker brief after `## Out of scope`.
  Entries that resemble brief sentinels are withheld, with a count and a notice to read the issue;
  they still participate in overlap checks.
- `on-base`: the base a worker's branch is cut from (or the milestone branch) lacks the item. Commit the
  `.rota/` backlog files on the branch the check names. `candidates` compares with the last
  fetched refs, so run `git fetch` first if the files landed on the remote. The autopilot fetches by itself.

Every candidate has one of four scope sources, shown as `scopeSource` in `rota round candidates --json`:

- `touches`: the issue has a `## Touches` section.
- `subsystem`: no `## Touches`, but a `Subsystem:` field, which gives the coarse scope `subsystem:<name>`.
- `inferred`: neither, but an explorer recorded entries with `rota round scope <ID> --body-file <path>` (at most ten bullets: symbols, endpoints, config keys, tests, then a last line `scoped.`; a reply ending `too-vague.` or `no-match.` is refused with exit 4). `/rota-orchestrate` dispatches one `light` explorer per `none` candidate and records the result before it assigns. The record is a comment of kind `scope` on the issue; a later `## Touches` or `Subsystem:` wins over it, and the declared section is never edited.
- `none`: nothing declared or recorded; only file paths are compared.

`candidates`, `assign`, `transfer` and `adopt` compare inferred entries like declared ones, but a clash that involves an inferred entry on either side only warns, even under `round.scopeOverlap: block`. The overlap detail says `inferred scopes`, and the JSON overlap carries `inferred: true`. A shared file path still blocks as before.

Committed renames contribute both the old and new paths, in local slot changes and queued
branch fallbacks as well as open PR file lists. A candidate naming the old path still clashes.
The slot's local changes include individual untracked files, even inside a new directory.
If a candidate names one of those files, the overlap check refuses it. Paths with spaces or
non-ASCII characters are matched by their actual names, including when filtering `round.sharedPaths`.

A staged rename that is not committed yet counts only its new path, so a candidate naming the
old path does not clash until the rename is committed.

The overlap check cannot see files an issue will create, paths nobody wrote down, two issues editing
the same function, generated files every issue touches (list those in `round.sharedPaths`),
or another machine's round. Read two issues' bodies before you run them side by side.

A directory in an issue's `## Pointers` (`src/app/ui/`) matches every file below it, so it overlaps almost any other issue. That clash only warns, never refuses, and so does an identical directory both issues list: assign proceeds unless an exact file or glob is shared. A refusal names only the exact clashing files. The overlap detail says `from directory src/app/ui/: warning only; name exact files in the pointers`, and the JSON overlap lists the directories under `dirs`. Name the files in the issue, or add a file every issue mentions in a footer to `round.sharedPaths`.

## Assigning an issue

`assign` applies the same holds as `candidates`, to the lead and every bundle member, and refuses
as `not ready`: the `needs-human` and `on-hold` labels (`candidates` leaves such issues out),
`needs-info`, and a deferred finding whose source PR is still open.

`--accept-needs-human` overrides `needs-human`, `needs-info` and the open source PR for that one call.
It leaves the labels as they are and does not release `on-hold`. To take a `needs-human` issue back
for good, use `rota round transfer <issue> --to <slot>`, which also removes the label.

```sh
rota round assign 59 --check-only             # readiness only; exit 1 when not ready
rota round assign 59 --agent ben --settled-file settled.md --siblings 58,60,62 \
  --decision-topics "Architecture,Rounds: Orchestration"
```

Without `--agent` the first idle roster slot takes it, else the first slot whose worker is done with
a PR (see [PRs in review](#prs-in-review)). Assign refuses (exit 4, `blockedBy`)
with `no round`, `out of scope`, `not ready`, `overlap`, `claimed`, `open PR`, `slot busy`,
`no free slot`, `brief missing`, `no tier map` (`round.tiers.<kind>` has no model for the tier),
`codex flags` (the Codex launch line uses a flag `codex --help` doesn't list), `harness label`,
`model label` (a bad `harness:` or `model:` label), `best-of label` or `best-of-slots` (see
[best-of](#best-of-two-workers-on-one-issue)), and marks nothing in those cases. When it goes through it
claims the item (`<agent>@<round>`), sets it in progress, cuts the slot's
branch `<agent>/<issue>-<slug>`, picks the account and dispatches a short signed brief: a
pointer to the standing contract (`round.brief`, else `skills/references/worker-contract.md`), the
issue to read and dispute, the item's `## Out of scope` section when it has one, the siblings and the settled answers from `--settled-file`.

The claim comment identifies the assignee. For a research task, `rota round accept` requires a finding posted since the current assignment began. A finding from a previous assignment does not count. If the tracker cannot identify claims, finish active research assignments before upgrading to 0.43.0. Without a record of when an assignment began, rota cannot verify the finding.

If a herdr or tmux dispatch reports that the brief was never submitted, retry
the dispatch. When the brief remains on the prompt, including a collapsed paste
chip, the retry presses Enter without pasting another copy. Herdr also requires
the agent to be idle before submitting the pending brief.

If tmux reports a missing socket while replacing a worker, rota refuses to start another
session. The refusal names `TMUX_TMPDIR` and includes the socket path tmux tried. Check that
the command uses the same `TMUX_TMPDIR` as the original server; a missing socket alone does
not prove the old session stopped. While monitoring a worker, socket connection failures
(including permission errors) likewise read as `unverifiable:pane-unreadable`. They do
not prove the worker exited.

`--settled-file <path|->` passes answers already settled by the maintainer verbatim under
“Settled answers” and preserves them when a slot is re-briefed.

If an issue lacks acceptance criteria, settle them and write each as a `- [ ]` line into a
file, then run `rota item section set <ID> --name Acceptance --body-file <file>` before assignment.
The writer numbers those lines as `AC-n` and warns when the section has none. The normal
brief quotes that issue section, and the reviewer uses the same criteria. Keep existing
criteria intact; use `--settled-file` for verbatim answers and ordering, overlap and decision
notes. Workers mark met criteria on the issue after PASS proof (see
[Merge approval](#merge-approval)).

`--decision-topics` takes comma-separated DECISIONS.md topics, using the same matching rules as
`rota decisions query`. The brief includes each matching active entry in full, including its
Forbids and Permits; retired and superseded entries are excluded. Unknown topics are a usage error.
Without this flag, the brief lists the available topics and asks the worker to query those its issue
touches before implementing. A missing or empty DECISIONS.md adds no text. The assignment stores this
context so re-briefing, resuming and transfer keep the same entries even if DECISIONS.md later changes.
Workers escalate a conflict between the issue and a binding decision before implementing.

Assignments and transfers reserve the slot under the same registry lock. If another assign,
transfer or autopilot tick has taken the slot since planning, the later caller exits 4 with
`blockedBy: "slot busy"` without changing the winner's binding, checkout or session.
An assignment releases its losing claim; a transfer leaves the sender's claim in place.
When queuing completed work first, both callers compare the slot's task and claim again
under the registry lock after parking. If either changed, queuing refuses as `slot busy`
without freeing the new owner or writing a stale queue record.
The autopilot skips that refusal and continues to the next candidate.

- **Milestone base.** An issue tagged to an active milestone is cut from `origin/milestone/<id>`
  and its PR targets that branch; see [milestone branches](vision-and-plans.md#milestone-branches).
- **Tier.** `--tier light|standard|heavy` picks the worker's model tier (default `round.tier`); a
  tier above the default needs `--tier-reason`. The tier and its model are recorded on the slot,
  shown by `rota round status`, and named in the brief with the tier table for the worker's own
  subagents. See [round keys](configuration.md#round-keys).
- **Profile.** `round.profile` fills the Claude tier models in one setting; `rota config show`
  reports the effective model of every tier and where it came from. An explicit
  `round.tiers.claude.<tier>` beats the profile for that tier; with no profile set, the default tiers
  apply. Codex and OpenCode tiers are never touched.

  | Profile | light | standard | heavy |
  | --- | --- | --- | --- |
  | `quality` | sonnet | opus | opus |
  | `balanced` | haiku | sonnet | opus |
  | `budget` | haiku | haiku | sonnet |
  | `inherit` | empty | empty | empty |

  `inherit` launches workers without `--model`, so they run on whatever model the session's provider
  picks (a non-Anthropic provider, say).
- **Kind.** `--kind codex` starts a Codex worker instead of a Claude one; see
  [Codex workers](codex-workers.md). An issue can ask for its own harness and model: label it
  `harness:claude` or `harness:codex`, and optionally `model:<id>` (file backend: end the bullet with
  `Harness: codex Model: <id>`). Harness: `--kind`, then the label, then the usage pick below; a slot resuming its own issue keeps its kind and account. `kindSource` in `round status` and `assign --check-only` names the winner. Model: `--model <id>`, then the label, then the tier map, else the harness default.
  An unknown `--kind` or malformed `--model` flag on `round assign` is a usage error (exit 2)
  before issue lookup, even offline, and leaves no pending receipt or retry guidance.
  An unknown harness label, two labels of one key, or a model label with anything beyond letters, digits and
  `. _ : / @ -` refuses with exit 4 (`blockedBy` `harness label` or `model label`). A model named by
  flag or label needs a `{model}` placeholder in the harness's command. `round candidates` and
  `round status` show the choice.
  **Balancing by usage.** Every `round.accounts` entry is in the worker pool, whatever its harness.
  List the harnesses a round may use in `round.harnesses` (`[claude, codex]`; it also breaks ties) and,
  for an issue with no `harness:` or `model:` label and no `--kind` or `--model`, `assign` and the tick
  pick the account with the most headroom across them and run that account's harness (`kindSource`
  `usage`). Headroom is 100 minus the highest used percent over every window the meter reports (Claude
  5h and 7d, Codex every window of its quota report), so the numbers compare across providers. An
  account whose reading is unavailable is unknown: it never beats a known one. A slot stays on the
  account it ran under last unless the best account is `round.accountRebalanceMargin` points (default
  20) ahead or its own account is cooling; `0` never moves it. Among accounts within the margin of the
  best, a fresh slot takes the one holding the fewest slots, then the `round.harnesses` order, so one
  tick does not send every slot to one account. `--kind` or a `harness:` label leaves that harness's
  accounts; `--model` or a `model:` label the harness whose `round.tiers` names the model. With no
  usable account `assign` is refused with `blockedBy: quota`, naming the restriction. For harnesses
  without a usage meter, an unexpired logged limit counts as cooling even when the quota read is
  unavailable. When every allowed account is cooling, `assign` and `round switch` without
  `--account` name the earliest reset, and the tick reports the round as capped. An account with
  a login problem still reports `no login` when it also has a logged limit. The output and
  `--json` `placement` name the account, its harness and headroom, and whether the slot kept or moved.
  A usage pick writes no label, so the next assign balances again. The change reaches the next
  dispatch only, never a running session. With `round.harnesses` unset and no `round.accounts`
  entries there is nothing to balance.
- **Overlap.** `--accept-overlap` skips the file-overlap check only. Say which PR merges first in
  the second worker's brief.
- **Open PR.** An issue an open PR already resolves (head branch `<agent>/<issue>-*`, `Closes #N`, or on
  Jira, Linear and It's a Plan the issue key anywhere in the head branch or title)
  is `not ready: waiting on open PR #M` in `round candidates`, and `assign` refuses it. `--accept-open-pr`
  assigns it again for a deliberate redo when the head belongs to the target agent. If the head
  is another agent's round branch, assign still refuses with `blockedBy: open PR`, naming the head
  and `rota round transfer <ID> --to <agent>` to pick it up; it creates no branch, claim or binding.
  PRs matched only by `Closes #N` or the issue key, with a head outside the round-branch naming scheme keep the
  existing redo behavior. An accepted redo binds the slot and waits for its worker's own done.
- **Orphaned PR.** A PR is left behind when its slot is reaped or its claim released, so no
  slot or queued record holds the issue. `rota round transfer <ID> --to <slot>` adopts it, and so
  does `rota round assign <ID> --agent <slot> --accept-open-pr`. The slot gets the PR, its branch
  and the issue's claim, the old claim is released and the bounce count stays. A claim held by a
  slot still in the round, or by the support machine, refuses. So do two such PRs for one issue
  and a PR that also covers another issue (a bundle).
- **Deferred follow-up.** A follow-up item filed by `rota verdict add --file-deferred` is
  `not ready: depends on PR #N` while its source PR is open. It turns ready when that PR merges
  or is closed without merging.
- **Batch.** `round.batch` N (default `0`, no limit) caps the items open at once: assigned or
  queued as a PR, and not yet merged, closed or handed to the human. At N, `assign` exits 4 with
  `blockedBy: batch` until one lands or parks; `--accept-batch` overrides it for one call. Use it to
  land a round in small batches below the slot count.
- **Failure.** A failure before dispatch undoes the claim and state; one at or after dispatch keeps
  them, and repeating the call resumes.
  On herdr, a failed agent start includes the last non-empty lines of the visible pane before
  closing the failed tab. If the shell reports the selected binary missing, the error names it
  and points to the pane's shell PATH; check that shell's default node or environment. An empty
  or unreadable pane leaves the original startup error intact.
- **Smoke section.** When the issue's text asks for a smoke section (it says "smoke section" or names
  `test/sections`) and the project has a `test/sections` directory, assign reserves the next free
  section number for that worker and names it in the brief ("Your smoke section ... is number N").
  Free means above every number on the base, on every open PR branch, on every in-flight slot
  branch and in every other reservation not yet pushed. Two workers in one round never pick the
  same number. A resumed assign keeps the slot's number.

## Waiting on workers

Pane reads include retained scrollback on tmux and herdr, so a DONE line can still be found after it leaves the visible screen. Core joins token continuations using its terminal width; its plain-text API cannot prove every soft wrap. Orca supplies only the screen. A missing sentinel on a limited capture remains unproven completion.

`rota round wait [<slot>...] [--timeout <s>]` blocks until a worker needs attention and prints
the slot and its state as JSON, so the orchestrator never polls in its own context. It
classifies with the same rules as `rota worker poll` (sentinels, `limited`, `dead`, then the
host's status). It records the slot it returns as `rota worker poll` would (its state, and the PR
from `ROTA-DONE`) and marks it seen: the next `wait` skips that slot until its state changes, so a
done slot whose PR you are holding does not come back on every call. A dispatch or relay re-arms it,
and a `ROTA-DONE` the worker printed before that relay no longer reads as done: only a new sentinel
or a `worker done` event after the relay does.
Poll and wait retain relay-echo observations from both captures, including an echo that
scrolls out while the worker replies. A fresh `ROTA-DONE` can finish a text-only relay
without a new commit. If the echo is already outside the first capture, they check a
larger retained-output window for the matching relay and its later completion. When the
host cannot supply that history, an unobserved relay stays pending until completion can
be established; the normal unseen-relay stall timeout still applies.
If a relay or session replaces a poll's capture before it is recorded, the poll returns
`busy` with `slot changed during poll; poll again`, without the older completion or PR
evidence. The next poll reads the current session.
`rota round status` keeps the native observation in `hostState` and adds `state: "done"`
for a driven slot whose accepted completion is still current (text mode appends
`state done`). A pending relay, replacement session or a host reporting new work keeps
the earlier completion from appearing. Status reads the recorded result without polling
or changing worker state (it notes only that a worker came to rest after a question); adopted slots keep their existing derived states unless a typed question is waiting.
With no slot named it watches every slot that has a session and whose recorded state is not `idle`, and returns new typed questions even without a session;
`rota worker dispatch` arms a slot.

Workers also report through verbs, not only through the pane. `rota worker done` and
`rota worker reply` record an event on the slot, and `rota worker send <slot> --blocked <question>`
(or `--question`) does the same for a question, so `round wait` returns it even when the pane
shows an old `ROTA-DONE` line. This also applies after a relay while the slot still records a
merged PR. Plain `round watch` and `round watch --autopilot` return each new question with
its slot and text on the next poll; a question sent between watches returns when the next
watch starts. New typed questions use the registry before pane checks, so the turn still
finishing the send command cannot erase them. They also return for adopted slots without
a pane and ahead of repeatedly reported dead slots. Autopilot keeps the question in its
result when the closing tick fails, stops or is interrupted. A question already returned by
`round wait` or a watch stays quiet until a new event arrives, including another event with the same text. Status shows the live
question as `state: "blocked"` and prints its text, alongside native host health.
Delivery does not answer the question. A relay that was sent, a newer worker event,
release or reassignment does, and in a solo round so does `rota round report` with any
state but `blocked`. A refused relay leaves it intact. An answer typed into the pane counts
once rota has seen the worker rest and then work again, or print a new sentinel; the turn
that sent the question never answers it. The question hides no other report from the pane:
a new `ROTA-DONE`, a usage limit, a permission prompt, a logged-out session or a refused
model still wakes the watch, once.
`rota round assign` and `transfer` give no new work to a slot whose question is unanswered.
A pending relay keeps the merged PR
from being treated as completed work to park. A relayed worker that rests without reporting
completion stays visible in status as awaiting a report. A DONE that answers the relay
returns with the reported PR even when the previous recorded PR has merged. A review
reply sent after the relay also remains a completion signal.
Watch, wait and poll text print the full question on one sanitized line. Status clips
long questions with `… (full text: --json)`; JSON keeps the original text. A standing question remains visible in status without a host snapshot,
and a merged recorded PR does not hide it from the prompt digest or Stop hook.
For a finished relay, run `rota worker done <slot>` (include your assigned `--attempt`
when present), then print `ROTA-DONE <slot> <pr-url>` last. `--question` and `--blocked`
mean that you are waiting for an answer. The send output repeats this guidance.
`rota worker send <slot> --heartbeat` refreshes the stall clock
during a long test run and changes nothing else. A slot whose host cannot be asked (herdr
unreachable, a stale tab handle after a layout split, a pane that fails to capture) reads
`unverifiable` with the reason, not `dead`: `wait` keeps waiting through it and returns it once
after `round.stallMinutes`, `rota reap` leaves it alone, and `round reclaim` refuses it without
`--force`. A host that answers "no agent in this tab" is still `dead`. A worker event (other than a
heartbeat) whose timestamp cannot be parsed marks a slot that is not busy, dead or limited as
`blocked`, with evidence that names the event and the error, instead of being ignored; the stall
clock keeps the poll time in that case.

- **herdr**: pinned to **0.9.x** (built against 0.9.3, socket protocol 22); another minor
  exits 5. One `events.subscribe` over `HERDR_SOCKET_PATH` carries a
  `pane.agent_status_changed` subscription per watched pane, so N slots cost one
  connection. A failed agent lookup or an unreadable pane ID refuses the watch
  with an error naming the target. Only `agent_not_found` skips a target's
  subscription; when all agents are absent, the watch needs no socket connection
  and remains cancellable.
- **tmux**: no event stream and no agent status, so the verb re-captures the panes every
  `--settle` seconds (default 5) inside its own process.
- **Timeout** interrupts the pause between captures, between polls or before another
  subscription attempt. The command exits 1 with `data.timedOut` set to `true`.
  `data.slots` contains the last complete poll. If the first poll was still running,
  the list is empty. For example, `rota round wait --timeout 1` can expire during
  the default five-second pause. The default `--timeout 0` waits indefinitely.
- **Long waits in Claude Code** hit the Bash tool's timeout; see [internals](#internals).

On tmux and classic herdr, `round wait` and `worker poll` can read up to four independent
panes at once. If several workers need attention, Rota checks them in slot order.
A faster terminal response gives a worker no priority.

When a returned slot is `done` with a PR and a candidate is ready, `round wait` and `round watch` add a
line with the candidate and its `rota round assign` command (`assignNudge` in JSON).
Start any due reviewed landing first, then assign while it runs; file-backend
assignments happen before the landing. The slot works while you review. When two or more reviewed PRs wait on one base they add a
`nudge train` line with the PR numbers and the `rota worker train` command (`trainNudge` in JSON). Under
`--base <branch>`, `round tick` and `round watch --autopilot` name that branch in the line, as their own
landings do. A PR
is left out when it has a recorded FAIL review or second-opinion verdict, when a review at its
current head has a blocking finding or failed item, when the gate sent it back at its current
head (a push clears that), or when it is already merged or closed. The tick and gate share this
rule: stale CONCERNS findings alone do not block, while a stale FAIL still does.
A stale cross-review FAIL is ignored only when the issue's `review:none` label
switches cross review off; a cross FAIL at the current head still blocks. The
autopilot assigns by itself, so a watch running with `--autopilot` skips the
assign line but still prints the train line.

For a small fix before landing, record the review with
`rota verdict add <branch> ... --verdict CONCERNS --hold`. This saves the verdict
and hold together. Send the fix with
`rota worker dispatch <slot> --relay --body-file <gap>` without a bounce; the
relay writes no bounce row. `round status` lists the held PR. The autopilot,
gate and train respect the hold, including a detached landing planned earlier.
A push alone keeps it; an independent review verdict at the new head ends it.
QA, look, behaviour and worker-authored verdicts leave it in place. The watch
reports the known hold as `review-held`. Release it sooner with
`rota verdict add <branch> --release-hold` (add `--repo <name>` for a sub-repo).
This also clears stored holds after the branch is deleted; status and
`verdict show` print the exact command. `ship merge` and `ship pr-merge` respect
the hold too; `ship pr` can still open the PR. CONCERNS without `--hold` lands
as before.


When the preview finds two of the waiting PRs conflicting, the nudge says so before any train starts:
one `nudge train-conflict` line per pair names the PRs and paths and suggests landing the first, then
merging the base into the other's branch or routing the conflict to its worker. The `train` line then
names the largest conflict-free set (the `worker train --plan` landable set) as its command and lists
the order-blocked PRs with what they conflict with; `trainNudge` in JSON carries `conflicts` and
`orderBlocked` rows, always present (`[]` when empty), keyed `pr` like `worker train --plan`. The preview needs the base checked out in the orchestrator's repo; without it the
nudge reads as before.

Set `round.trainMax` and `round.trainFillMinutes` to wait for a fuller train or an age deadline.
The tick and nudge wait until either threshold fires on one base. For example, `3` and `60` wait
for three reviewed PRs or sixty minutes since the oldest PR's latest current-head review. A lone
PR at the deadline gets a `worker gate` command. The nudge names the threshold in its text and
JSON `reason`, and its text reports the observed oldest wait. `round.trainMax` also caps the
train size: trimming keeps the oldest-ready members while preserving their relative order
for the existing merge-order selector. Without `round.trainFillMinutes`, a lone ready PR can
wait indefinitely. Set both keys for a deadline. Each key defaults to `0` (disabled); leaving
both unset keeps the behavior above.

While filling, the tick reports one non-actionable line per base, such as
`holding train for main: 2/4 ready, oldest waited 6m of 20m` (JSON `holding`).
Changed holding notices use a base/count/maximum key, including across watch restarts;
elapsed minutes alone produce no new notice. Current observed age remains visible in explicit
tick output (`fillStatus` in JSON), `round status` and watch heartbeat output. A holding notice
alone does not wake the armed watch; completed merges and new attention items still do. The
autopilot watch also ticks when the earliest `round.trainFillMinutes` hold ends, without waiting
for the heartbeat. When a PR
has no review at its current head, readiness uses that branch's resolved review depth. A docs-only
PR can therefore be ready at depth `none` even when the project default is `full`. A failed depth
read leaves it awaiting review. At depth `none`, readiness age uses the worker done time; a ready
record with no usable done time goes straight to the gate. Persisted gate holds keep failed heads out of
both tick and nudge readiness; PR state refusals still reach the gate for cleanup.

The autopilot checks the required review verdicts at a done PR's head before
gating it. Missing reviews, an incomplete probe or an unreadable PR head make it
report the problem and wait. A known PR identity or state verdict goes to the real
gate, which handles mismatches and already-merged PRs; it also checks reviews
before merging. A merge conflict, failed verification (including CI and
train checks), vacuous-test result or train interaction holds that head across watch
restarts, worker busy/done transitions, and moving the PR into the review queue;
a push with a new head permits another attempt. For an individual gate, the failure
belongs to the PR head it checked, even if a push arrived after planning or checking.
Older background records and failures before a checked head is available use the
planned head; records without a head keep their conservative hold.
An interaction holds every member it
names: a new head on one releases only that one (see [Merge train](#merge-train) for releasing the others). A train member skipped because
another member failed can still run on the next tick, and so can every member of a train whose red did not reproduce (`TRAIN-FAIL unreproduced`). Temporary refusals such as a busy gate,
forge trouble, train order, missing CI or a verification timeout retry on the
next tick without a push. Configuration, approval and assignment refusals
(`ci-config-changed`, `no-verify`, `stale-attempt`) also retry: those conditions
can change without changing the PR head. When one member's refusal of this kind
ends a train before anything landed (a recorded FAIL verdict, a partial outcome, an
order conflict), the autopilot reports that member and lands the others without it
in the same tick. A member built on the refused branch waits, because landing it
would land the refused commits. The first `gate-failed` report for a
held head and later reports all say to push a new head to retry.

`rota worker dispatch` and `--relay` check what is on the prompt line before they type. A typed human
draft is refused as a draft (exit 5, nothing sent). The autocompact settings picker is dismissed once
with Escape and the send is retried. Any other Claude Code dialog, or a picker that survives Escape, is
refused with exit 5 and `blockedBy: dialog`, and the message quotes the dialog's first line. This holds
on herdr and tmux.

`--request-id` receipts also cover `round return`, `round report`, `round tick` and `round escalate send`;
see the [verb reference](../reference/cli-helpers.md). Two calls with one id run the mutation once: the
second waits, then replays. Reuse an id for `round tick` and you get the first tick back, so use a fresh id
per tick.

## Staying reachable while you talk

`rota round wait` blocks the orchestrator's own session, so it cannot run while the orchestrator is
answering you. Run `rota round watch` as a background command instead: it exits with JSON when a
slot needs attention, a PR or an escalation changes, or after `--heartbeat` seconds (default 600) with
nothing to report, and the harness wakes the orchestrator when it exits. Keep exactly one running and
re-arm it after every wake; a second one is refused (exit 4). The registry is read every `--poll`
seconds and the forge every `--forge-poll`; `reason` in the result says which woke it.
A permission prompt the watch already returned does not wake the next watch again until the slot has been
seen working (you answered it) or a heartbeat exit passes, so a worker stuck on a prompt is returned once per heartbeat; `rota round wait` still returns it on every call.
The exit digest says the watch is exiting and must be re-armed; the prompt hook reports
whether a watch is currently armed.

If the ledger cannot be read, the watch warns and reports a released land lock as a plain
`gate/land` change. It omits gate verdict notes and the `gate cleared` assignment cue until
the ledger can be read again. A missing ledger still counts as empty, and damaged lines
are skipped silently.

With `rota hook install` the orchestrator is held to this. The Stop hook refuses to let a lease-holding
orchestrator go idle while workers are active and no watch is running, and the prompt hook adds a
one-line digest of the round to every message you send. It adds a reminder when no watch is armed
and a slot or escalation needs one. A solo round has no panes to watch: the Stop hook does not hold
it, and its digest appears only for a landing freeze or something waiting on you, without the reminder.

### Worker guard

`rota hook install` also adds a `PreToolUse` hook on `Bash|Edit|Write` (`rota hook guard`). Edit and Write recall [path-scoped knowledge and decisions](learning.md#recall-before-editing) in any session. For Bash it reads `ROTA_SLOT`,
which every worker tab has and the orchestrator and your own sessions do not, and does nothing without
it. For a worker it refuses (exit 2, one-line reason) the commands the worker contract forbids:

- `gh pr merge` and `glab mr merge` (or `accept`), and `gh api` or `glab api` with a write method
  (`-X PUT`, `--method`, or a `-f`/`-F`/`--form`/`--input` body) on a path ending in `/merge` or under `merge_trains/`. The same
  holds for `rota tracker call`, whose arguments are read as `gh` and `glab` arguments
- `gh api` writes to the repository `/merges` route or to a protected base under
  `/git/refs/heads/`, including a literal `ref=refs/heads/<base>` when creating a ref
  through `/git/refs`. GET and HEAD requests remain allowed
- a push to the base branch (`main`, `master`, or the project's configured base, which the hook
  resolves for the calling directory), plain or forced, including `HEAD:main` and
  `git push origin main`. A push with no refspec (`git push`, `git push origin`) is refused when the
  current branch or its upstream is a base branch, or when it carries `--git-dir`; `--all` and
  `--branches` are refused, `--tags` alone passes. A new branch that still
  tracks the base needs its name spelled out (`git push -u origin <branch>`). Such a push is also
  refused when the configured `remote.<name>.push` targets a base branch, deletes a ref or is a
  pattern, when the remote is in mirror mode, when `push.default` is `matching`, or when it runs under a `GIT_CONFIG*` variable or a
  `-c`/`--config-env` pair that can redirect it (`push.*`, `include.*`, `remote.<name>.push` or
  `.mirror`, `remote.pushDefault`, `branch.<name>.remote`, `.pushRemote` or `.merge`). Configured upstreams
  (`branch.<name>.merge`) are checked for `push.default=upstream`, `tracking`, `simple` or unset even
  when an absent or narrow fetch mapping prevents Git from reporting the upstream. When the base cannot be resolved, only `main` and `master` are
  guarded
- a force-push (`--force`, `-f`, `--force-with-lease`, `+ref`) to any branch but the worker's own,
  `git push --delete`, `:ref`, `--mirror` and `--prune`; pushing the current branch, with or without
  `--force-with-lease`, is fine. A forced push, a push of `HEAD`, a push with no refspec or a `git branch` rewrite in a
  directory the guard cannot resolve (`~`, `$VAR`, `cd -`, `popd`, or a hook payload with an empty
  working directory) is refused: use a literal path. A forced push, a push of `HEAD`
  and a `git branch` rewrite are refused too under `--git-dir`, `--work-tree`, `GIT_DIR` or
  `GIT_WORK_TREE`
- `git reset --hard` outside the slot's own worktree
- `git branch -D` and `-d -f`, and `git branch -f`, `--force`, `-m`, `-M`, `-C` or `-c -f` on a base branch or any
  branch but the worker's own (`git branch -f <own-branch> <sha>` is fine)
- `gh api graphql` (also `/graphql` or `https://api.github.com/graphql`) with a `mergePullRequest`, `enablePullRequestAutoMerge`, `enqueuePullRequest`, `mergeBranch` or `updateRef` mutation, and `glab api graphql` with `mergeRequestAccept`; other queries pass. The contents API route stays a known limit. A query the guard cannot read (`-f query=@file`, `--input`, or a value from a variable or substitution) is refused
- `git clean -f`
- `git add -A`, `--all` and `.`

It parses the command line, so `git -C <dir> push -f`, `/usr/bin/git`, `sudo`, `env`, `timeout`, `xargs`,
`bash -c '…'`, `$(…)` and `a && b` chains are all seen; text inside an argument or a commit message is not.
When the line mentions `git`, `gh`, `glab` or `tracker call` and the guard cannot parse it, or cannot read the branch or worktree
it needs, it refuses and asks for the plain command. The same holds for a shell that reads its script from
stdin (`bash <<<'…'`, `bash -`, `bash /dev/stdin`, `bash /dev/fd/3`, `source /dev/stdin`, a heredoc, `echo '…' | sh`; `sh -c` and `sh script.sh` are fine) and for a push
refspec that is not a literal (`git push origin $B`, a substitution, `~`, or a glob such as `refs/heads/*`). `busybox` and `toybox` are read as the applet they run (`busybox sh -c '…'` is a shell). It also follows a changed directory or git dir:
`env -C`, `sudo -D`, `pushd` (including `-n` and stack rotation) and `GIT_DIR=`. A `pushd` option it
does not model is refused. `@` counts as `HEAD` in push refspecs.

A program name built by an expansion (`$(echo git) push --force origin topic`, `x=git; $x push …`) is
refused when the remaining words would make a guarded git call, and they are also read as
`git push` arguments, since the expansion can hide the subcommand too
(`$(echo git push) --force origin topic`). Lines such as `$EDITOR notes.md` or
`$(which python3) -m pytest` pass; a few, such as `$EDITOR -d a.md b.md`, are refused
and need the plain command.
A git subcommand built by an expansion (`git $(echo push) --force origin topic`) is
refused when the remaining words would be guarded arguments to `push`, `reset`,
`branch`, `clean` or `add`. The refusal asks you to run the command plainly.
`xargs` can supply arguments the guard cannot read, from stdin or an argument file.
It refuses git calls with a missing, expanded or guarded subcommand, even when the
visible arguments alone are safe. Replacement text from `-I` also counts as hidden
input, even when it looks like a git option. For example,
`xargs -I - git - origin +topic:topic` is refused.
A program name built from hidden input or an expansion under `xargs` is
refused, as are xargs options the guard cannot read. Literal read-only calls such as
`xargs git status --short` and `xargs -I{} git diff -- {}` pass.
The same walk carries hidden words into `gh`, `glab` and `rota tracker call`.
An expanded word in a `tracker call` verb position, including an option with an
attached expanded value (`rota --repo="$R" tracker call …`), is refused.
A group or operation it cannot read (`gh pr "$ACT" 12`, `glab "$GROUP" merge`)
is refused, as is a missing operation supplied by a wrapper (`echo merge | xargs gh pr`).
API methods, write endpoints and query fields must be readable too. A REST read with
no body fields may use a variable in its single endpoint. A hidden word before a
later endpoint is refused because it may select the method. A hidden option value
(such as `-H "$H"` or `--jq "$Q"`) is also refused when the endpoint is hidden or
names a merge route. Literal non-merge reads still accept these values. Preview
flags (`-p` and `--preview`) consume their value. Supplying API arguments
through a wrapper is refused because those arguments can select a merge. Known read operations such as
`xargs gh pr view` pass when only their data arguments are hidden. An expanded program
name is also checked against literal forge merge operations (`$CLI pr merge 12`).
Joined directory options (`env -C/dir`, `sudo -D/dir`) are read too. When corrected
wrapper parsing would remove an old refusal, the guard keeps that refusal and its reason.

Count, delimiter and file values may be separate expanded words (`-P $(nproc)`),
and long options may use `--max-procs=$(nproc)`. Replacement strings must be literal.

Other ways to hide git arguments are refused the same way, each with a request for the
plain command:

- GNU `parallel` joins its command words, runs them through a shell and adds each input,
  so every call in its command takes hidden input, as under `xargs`. It also refuses an
  input that names git (`parallel ::: 'git push …'`), commands read from stdin, and
  options it cannot read, such as `--rpl`. `parallel git log -1 -- {} ::: a.go` passes.
  Replacement text that looks like a git option is hidden input too:
  `parallel -i- git - origin +topic:topic ::: push` is refused, as are the
  separate-word `-i -` and `--replace -` forms.
- `find -exec`, `-execdir`, `-ok` and `-okdir` put the found path where `{}` stands, so a
  command with `{}` takes hidden input. `-execdir` and `-okdir` run in a directory the
  guard does not know. `find . -name '*.go' -exec gofmt -l {} +` passes.
- A `sh -c` script that reads its positional parameters (`$@`, `$*`, `$0` to `$9`) is
  refused when the script or those parameters name git
  (`bash -c 'git "$@"' _ push --force origin topic`), or when the line names git and the
  parameters are hidden (built by an expansion, or supplied by a wrapper).
  `bash -c 'echo "$1"' _ x` passes.
- A git subcommand built by an expansion is refused when no word follows it or another
  word is also built by one (`git $(echo push --force origin topic)`). The words after it
  are also read as a git call of their own in an unknown directory, because the expansion
  can hold global options (`git $(echo -C /elsewhere) reset --hard`).
- In `git push`, an argument built by an expansion is refused
  (`git push $(echo --force) origin topic`): it could be any option.
- A `-c` or `--config-env` pair, or a `GIT_CONFIG_KEY_<n>` variable, that sets `alias.*` is
  refused, because an alias renames the subcommand (`git -c alias.p=push p --force …`). A
  config key the guard cannot read (`-c "$PAIR"`, `GIT_CONFIG_PARAMETERS`) or a config file
  it does not read (`-c include.path=…`, `GIT_CONFIG_GLOBAL=…`) is refused unless the
  subcommand is a git builtin, which no alias can replace.
- A config file the guard does not read (`-c include.path=…`, `-c includeIf.…`,
  `GIT_CONFIG`, `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_SYSTEM`, `HOME`, `XDG_CONFIG_HOME`, or such a key in
  `GIT_CONFIG_PARAMETERS`) can set `core.hooksPath` or remap a push. It is refused under
  `git push`, whatever its refspec, and under every other subcommand that runs hooks
  (`commit`, `merge`, `rebase`, …, or a non-builtin). Subcommands that run no hook, such
  as `git status`, stay allowed. `HOME` and `XDG_CONFIG_HOME` assignments count inline,
  through `env`, exported earlier on the command line, or set by an earlier assignment-only
  command such as `HOME=/x; git commit -m x`; they select Git's global config directories.
  They remain allowed for non-git commands such as `HOME=/x; go test ./...`.
  The guard does not read the file.
- Persistent `git config include.*` and `includeIf.*` writes are refused: the included
  file could disable worker hooks or redirect a later push. This includes global and local
  writes, `git config set` and removals, matching the `core.hooksPath` protection. Renaming
  another section into `include` or `includeIf.*` is refused too. Reads pass, as do ordinary
  config writes such as `git config user.name x`.
- Persistent alias writes (`git config alias.*` and `gh alias set`) are refused when
  the target is one the guard would refuse as a plain command (a `push`, `pr merge`,
  `add -A`, `clean -fd`, `branch -D`; read through the same walk, so leading options,
  `sh -c` and function bodies count), or the target is hidden (`"$X"`), `-` or missing.
  `gh alias set` reads `-s` (also in a cluster such as `-ss`), `--shell` and `--shell=VALUE` anywhere on the line, so
  `gh alias set land 'git push origin HEAD:main' --shell` is judged as a shell script.
  A `git config` write whose key is hidden (`git config "$K" push`, `xargs git config`,
  `find -exec git config {} push \;`) is refused; a lone hidden key is a read and
  passes. `gh alias import` is refused. Harmless aliases, reads and removals pass.

ANSI-C words (`$'...'`) without backslashes are read literally. Backslashes in these words are
not decoded: the guard refuses the line even without a literal program name, because the escapes
could hide one. This also applies when another parse error occurs before the escaped word;
the refusal reports the first unreadable construct and asks for the plain command. Locale-quoted
words (`$"..."`) use double-quote rules without the dollar, so `$"git"` reaches the git checks.

Install it in `project` or `user` scope (`rota hook install --scope project`): a worker's worktree does
not read the untracked `.claude/settings.local.json`. `install` warns when the guard sits only there, and
`rota doctor` fails its `guard-hook` check.

It does not keep a list of wrapper programs. For a program it does not know (`flock`, `watch`, `su -c`,
`chroot`, `script -c`, `python -c '…os.system("git …")'`), a later `git`, `gh`, `glab` or `rota tracker call` counts
as a command and an argument with spaces that mentions one of them is parsed as a script. Programs that only print or search their
arguments (`echo`, `printf`, `grep`, `cat`, …) are skipped, except `rg --pre <cmd>`, which runs `<cmd>` and is
checked like a wrapper. The bare `rota` command (not `./rota`) reads its words before a `--` as data, so a
proof row or note that mentions `git push origin main` is fine. The exceptions are the two flags whose value
rota runs as shell, `worker done --proof` and `statusline dump --then`, and everything after a `--`, which
runs another program: those are checked as commands. For other programs, text is still refused when it sits
in an argument with spaces, mentions one of these and reads as a refused command: pass long text through a
file or rephrase it.
`eval "$(…)"` and `bash -c "$(…)"` build their script at
run time, so they are refused when the line mentions `git`, `gh`, `glab` or `tracker call`. Only the `eval` or
`-c` script word counts: `cd "$(…)" && bash -c "go test ./..."` is fine, and the other substitutions are
checked as commands.

Limits: this is a guardrail against a mistaken agent, not a security boundary. It does not expand variables: a
plain variable as the script word (`x="git push -f origin main"; bash -c "$x"` or `eval "$x"`) is not judged, on
purpose, because the guard cannot see the value and refusing every lone variable on a git line would block
ordinary `bash -c "$cmd"` use. Only a command substitution in the script word is refused.
An expansion that holds the program or the subcommand together with its first arguments
passes when the visible words after it look like an ordinary line: `$(echo git push origin) --force topic`
reads like `$X -f bar`, and `git $(echo push --force origin topic) --short` like
`git $(echo status) --short`. Aliases already in the repo or user config are not read;
the persistent-alias rule checks writes visible on the command line. It reads command lines, not
programs: a script file that calls git, a program that builds the command from pieces
(`python -c 'os.system("g"+"it push origin main")'`), or a binary that shells out is not seen.

Every worker worktree also has a git pre-push hook, for Claude, Codex and OpenCode alike.
It receives the actual refs and object IDs from git, refuses updates to base branches, and
allows a non-fast-forward update or deletion only on the slot's registered branch. Normal
pushes to the worker's branch pass. Assignment, transfer and worktree rebuilding retain this
hook through a worktree-local `core.hooksPath` and `extensions.worktreeConfig`; main and other
worktrees keep their own hooks. The project's existing pre-push hook runs afterward with the
same arguments and input, including hooks managed through a project `core.hooksPath`. Other
project hooks run at their original path too, including standard hooks added after slot creation.
Worktrees made by an older rota get this when the worker hook is installed again (see the
commands below).
If the hook's saved `pool-root` file is missing, rota checks the worker registry in the main
checkout (the parent of the git common dir). A worktree not registered there, such as one
created with plain `git worktree add`, passes without rota checks if its private `rota-hooks`
directory is absent and `core.hooksPath` does not point there. Either sign of an installed
worker hook keeps the push refused, even when the pool registry lives elsewhere.
A registered slot or an
unreadable fallback registry stops the push with exit 4. Unreadable `pool-root` files and
files that contain a relative path also stop the push with exit 4.
The refusal names the metadata file and the reinstall commands.
From the pool checkout, the orchestrator can rerun `rota round start` for round slots,
or `rota worker pool init --slots <n> --base <branch>` with the existing settings for
numbered slots, to reinstall the worker hook.
Existing standalone worker clones also keep their own hook configuration; a plain
subdirectory inside another checkout is refused. The text guard stays as an early refusal and rejects
`git push --no-verify` and changes to `core.hooksPath` without adding new shell parsing rules.

The pre-push hook is the push stop for every harness, including pushes made by scripts or
binaries. It does not cover forge API writes or `gh pr merge`; those keep the text guard's
forge merge rule. Codex and OpenCode have no text command guard, so those operations remain
outside their local guardrail. Hooks can be bypassed by deliberately changing configuration
or using `--no-verify`; forge branch protection supplies the credential boundary. Projects
with a shared `core.worktree` or `core.bare=true` must move those settings to the main
worktree config before rota can enable worktree-local hooks.

## Layout

On herdr, `round assign` opens each worker as a tab. That suits a phone or a narrow window; on a wide
screen you want the orchestrator and the workers side by side. `rota layout` switches between the two
without touching what runs in the panes:

```
rota layout split     # the desktop view: workers join the orchestrator's tab
rota layout tabs      # the mobile view (the default): one tab per worker
rota layout           # which one each project is in: split, tabs or mixed
```

The report treats an unreadable or corrupt worker registry as empty and continues with the other
projects. `split` and `tabs` refuse that registry before moving its panes.

The choice is remembered for the round: after `rota layout split`, every worker `round assign`,
`round transfer` or a re-dispatch spawns joins the grid instead of getting a tab, until
`rota layout tabs`. A new round starts in tabs again. A reclaimed worker's pane closes with its
session, and the next spawn re-lays the grid.

In the split view the tab is called `rota` and the orchestrator's pane `orchestrator`. The left
column takes 40% of the width: the orchestrator, under the pane that launched the round when rota
knows it (a clean CLI, a quarter of the column's height). Workers fill the other 60%, in columns two
panes high in slot order (`rota round status` order), column by column, all the same width. An odd
count leaves the last column as one tall pane.

```
n=3 (run from the CLI pane C)      n=4, CLI pane unknown
+-----+---+---+                    +-----+---+---+
|  C  | 1 |   |                    |     | 1 | 3 |
+-----+---+ 3 |                    |  O  +---+---+
|  O  | 2 |   |                    |     | 2 | 4 |
+-----+---+---+                    +-----+---+---+
```

`rota orchestrate` run from a plain herdr pane remembers that pane as the CLI, so a later
`rota layout split` from any pane, the orchestrator's included, puts it on top of the left column and
the split lives in its tab. Running `rota layout split` from a plain pane of the project records that
pane instead. With no pane known the orchestrator keeps the left column to itself. `rota layout tabs` puts the orchestrator
and the workers back in tabs of their own and leaves the CLI pane where it is.

The verb only moves panes: no process restarts, nothing is typed into a pane, and focus stays where
it was, so it is safe in the middle of a round.

- **All projects by default.** It arranges every rota project that has an orchestrator open in the herdr
  you run it from. `--project <dir>` narrows it to one.
- **Run `split` again to fold in a new worker.** A worker assigned later opens as a tab. `split` on a
  grid that is already right does nothing; otherwise it rebuilds the grid with the new worker in it.
- **`tabs` puts workers back** in slot order, each tab labelled with the slot name, after the
  orchestrator's tab.
- **Only rota's panes move.** A shell you opened in the orchestrator's tab stays where it is and is
  named in a warning. Parked and dead slots are skipped.
- **herdr only.** Rounds on herdr-core, Orca, tmux or solo are skipped with
  `host is <kind>: layout needs herdr`. These rounds do not query herdr panes.

A worker's recorded tab id is the tab it started in, and after a move that tab may be gone. `rota round
reconcile` and `rota round status` still find the live agent: they match it by its
herdr agent name (stable across moves), then the recorded tab, then its worktree, so a moved worker is not reported as a
`dead-tab`. The worker verbs address it by agent name. `round reconcile` reports a `tab-moved` finding naming the
recorded tab and the tab the pane is in now; `--apply` renames the agent and records the new handle: the pane
(`w2E:p57`) when its tab holds other panes, the tab when the pane is alone in it. `worker dispatch` prints the
handle it delivered to. Ending a worker recorded by pane closes only that pane, never the shared tab. Ending a
worker that sits in the split view stops its agent but leaves its pane open as a shell.

## Autopilot

Runs only under `autonomy.level: auto`; under `off` or `roundtrip` both verbs exit 4 (`round tick --observe`, below, is the read-only exception). With it on, `rota round watch --autopilot` (or one pass of
`rota round tick`) does the mechanical steps of a round, so you spend judgment on what is left:

1. repair the safe drift (`reconcile --apply`);
2. gate and merge every finished PR, as one `worker train` when several wait, at most
   `round.autopilotCap` (default 3) per tick, and only under `ship.mergeApproval: none`.
   When train fill thresholds are enabled, wait for their count or age rule first.
   When the tick cannot read the review policy, the train fill settings, the bounce store
   or a PR's bounce count, it holds the PR and warns; it never guesses a default;
3. start the [follow-ups](#follow-ups) a person asked for, before any backlog work and within
   the same `round.autopilotCap`;
4. run the architecture-review trigger (`rota round architecture`): when the
   threshold is reached, or a slot is idle with nothing assignable, mint the review items
   (`round.architectureEvery` 0 never mints), one audit line per mint;
5. assign the first ready candidate of the round's scope to each idle slot, at most
   `round.autopilotCap`, at the default tier and never with `--accept-overlap` (with
   `round.autoBundle` on, strictly related small issues go to one slot as a bundle, see
   [Bundles](#bundles-one-worker-several-small-issues)). A done slot whose PR this tick lands gets
   its next issue first (assign-ahead), before the gate starts, and the PR then lands from the
   review list. Merge and assign-ahead check the same PR-head holds and train readiness.
   If the PR head cannot be read, the slot keeps its current issue and the tick reports
   the read failure in `needsYou`; it tries again on the next tick.
   When assign-ahead is refused because of the item (not ready, claimed, an unknown model or harness
   label, a `best-of:2` issue without two free slots), it offers the next ready item to the same slot.
   A refusal about the slot, its account or the batch is not retried.
   A refused assign leaves the slot a plain merge target; a PR the queue does not
   hold after the assign is dropped from the tick and shows in `needsYou` as kind `assign-ahead`. Review items
   minted in the same tick go first, and count against the same cap. While every account is cooling
   down from a usage limit, steps 3 to 5 are skipped and the tick says why (`capped`). Likewise
   at `round.batch` open items: the tick assigns nothing and says `batch-full`; gating and merging
   go on, and the next tick assigns once an item has landed.

The watch lands in a separate process, so a landing does not hold up its reports. If a worker
reports done, blocks or waits for review while a gate or train runs, the watch returns with that
item and the landing goes on. Re-arm the watch as usual: it picks up the running landing, starts
no second one, and reports the outcome once, also when the landing ended while no watch was armed.
Until the landing ends, ticks report and, under `round.reviewLoop` `auto`, still relay review
input to the workers. Repairs, assigns and further merges wait for it, and the tick after it does
them. `rota round status` names a landing that runs or has not been reported yet.

A landing process that dies without a result shows up in `needsYou` as `landing-lost`. Its PR may
already be merged; the next tick checks. The item names the log, which stays until you delete it.
A slot that has taken another PR since the landing was planned is held, not landed. An interrupt
(SIGINT or SIGTERM) to the watch also stops the landing. A wind-down waits for the running gate or
train before it verifies the base and parks slots, and nothing starts after it. `rota round tick`
by hand still lands in the foreground.

If a manual gate or train is running or waiting for the land lock, the tick
defers its merges until that work finishes. It reports `deferred`, keeps the
train nudge visible when reviewed PRs wait, and retries on the next tick.
This is a wait, so it creates no gate failure, bounce or hold.

To see what a pass would do before you turn it on, run `rota round tick --observe`. It works
under any `autonomy.level`, needs the round lease like a real tick, and changes nothing: no
dispatch, claim, relay, gate, merge, mint, audit line or saved autopilot state. It lists each
proposed repair, review relay, landing and assignment with the checks a real tick still runs,
marks a proposal conditional when an earlier proposal or an `unknown` entry comes before it, and
lists what it could not check as `unknown`. A finished PR whose review verdicts are missing is held
in `needsYou` as `awaiting-review`, as a real tick holds it; the preview reads local verdicts and the
remote refs as last fetched, so a verdict that exists only as a PR report shows as missing. It is a preview, not an approval: a real tick re-reads state and runs
every gate.

It never answers a worker, approves a permission, picks a higher tier, reclaims a slot or merges
without a passing gate. A blocked, limited or dead slot, a failed gate, drift it will not repair and
any merge a policy sends to a person come back in `needsYou`. The watch wakes you only for an item you
have not seen, support news, an escalation that was answered or timed out, at the heartbeat, or when the autopilot stops (a wind-down or a lost lease). A gate that
failed for a reason a person must clear is held, not re-run on every tick. Every action is one line in
`.rota/gate-audit.jsonl` with `"gate": "autopilot"`.

If a tick fails after doing work, `round tick` returns its partial report alongside the error,
in text and JSON. `round watch --autopilot` includes that report alongside `tick failed: <error>`,
so completed merges and new attention items remain visible even if a later tracker read fails.

While an autopilot watch is armed, a hand-started `rota worker gate` or `rota worker train` exits 4
(`blockedBy: autopilot-armed`), because the tick trains reviewed PRs itself. Pass `--ignore-autopilot`
to override. The watch exits when `round.roster` changes, so a new roster takes effect on the next arm.

A `branch-no-pr` finding appears only after a slot is done or idle with commits and no PR.
The watch reports it once per slot state or held-issue change, and again if it disappears and returns.
Repeated heartbeats omit it from text and JSON; `round status` and `round reconcile` still list it.

The scope you chose at `round start` bounds what it assigns; start a `slate` round to keep it to
issues you picked.

## PRs in review

A worker that opened its PR is finished with its slot. When `assign` (or `transfer --to`) needs a
slot and one holds a PR whose worker reported `done` (or went idle) with a clean worktree, it pushes
the branch, parks the slot and keeps the PR on the round's review list (`prs` in `.rota/workers.json`).
The issue keeps its claim and in-progress label: it is still taken, just not by a slot. A slot
whose worker is busy, blocked or has uncommitted files is never taken.

- **See it**: `rota round status` lists each PR in review (`review` in JSON).
- **Merge it**: `rota worker gate <PR number> --base <branch>` (or `'#<N>'`, `'!<N>'` or the full PR URL; `12/foo`, `12?x` and a scheme-less URL are refused, see [PR references](../reference/cli-helpers.md#pr-references)). A pass drops it from the list, and so does
  a gate that left the PR merged with a red verify of the landed tree (`merged-remotely` included). A merged PR never stays under `review`.
  If the fetch after a forge merge fails, the gate tries it three times, then reports `merged-remotely` (exit 1) instead of `check-broke`. The merge still gets one ledger entry and the usual item bookkeeping.
  `rota worker gate <slot>` on a slot whose PR moved to review is refused with the PR to gate, so a
  habitual slot gate never merges the slot's next branch.
- **Send a relay about it**: `rota worker dispatch <slot> --relay --pr <N> --body-file <brief>`
  sends into the named slot's running session and logs the relay on PR N's review record.
  Use this when the slot has already taken another issue. The PR must be open and on the
  round's review list, or be the PR the slot itself holds (the relay is then logged on the slot); otherwise dispatch refuses before sending or logging anything.
  Without `--pr`, a brief that names one queued PR of the slot is logged on that PR, and
  one that names several is refused. Name it as `#N`, `PR N` or a URL on GitHub, and as
  `!N`, `MR N`, `PR N` or a URL on GitLab, where `#N` is an issue. Otherwise the relay
  belongs to the slot's current issue, or its newest queued PR when the slot is parked.
- **Bounce it**: `rota round transfer <issue> --to <free slot> --settled-file <gap>` checks the
  branch out in that slot, moves the PR back onto it and dispatches the follow-up. The review loop
  still counts PR comments that arrived after the PR went to review as new, so one you put in the file
  comes back once after the worker's done. Use
  `--kind <harness>` and `--model <id>` to override the receiver's harness and model.
  Transfer uses the same precedence and launch checks as `round assign`: flags override
  issue labels, which otherwise apply to the target slot. These flags require a slot target;
  using either with `--to human` is a usage error (exit 2).
  A malformed `--model` or unknown `--kind` is also exit 2, with the same flag
  message as assign, before transfer reads the lease, registry or issue tracker.
  Count it first with
  `rota round bounce <issue> --head <sha>`: it exits 4 once the item is at `round.maxBounces`, and
  `rota round status` shows each slot's count. At the cap, never bounce it again: audit the issue's acceptance criteria first (is each one
  checkable as written, with one reading; three lines per criterion at most). If any is not, hand the
  issue to the human with the audit as the note
  (`rota round transfer <issue> --to human --cap-reason ambiguous-criteria --note-file <audit>`). Only when
  every criterion passes does it go to a stronger worker
  (`rota round transfer <issue> --to <slot> --tier heavy --tier-reason <why> --cap-reason tier`).
  `rota round summary` counts the two `--cap-reason` values. Re-review the fix with `/rota-review --since <sha of the last review>`.
  A reviewer's comments on the PR take the same path without you retyping them: see [Review loop](#review-loop).
- A PR in review still counts as in flight: its issue is not a candidate, and its changes take part
  in the overlap check.

## Review loop

A worker that printed `ROTA-DONE` keeps its PR open for review. When a reviewer comments on it (you, a `/rota-review` FAIL verdict recorded for its branch, or a CI bot), the comments go back to the worker instead of waiting for you to retype them. rota watches each `done` slot's PR for new comments, reviews and inline diff comments, ignoring approvals and the worker's own replies. A FAIL verdict recorded only at a head the PR has since moved past is ignored too.

- `round.reviewLoop: manual` (the default): `rota round watch` wakes you with a `review/<slot>` change, once per batch and also for comments that arrived while no watch ran, and `rota round tick` lists a `review` item. You run `rota round review-relay <slot>`.
- `round.reviewLoop: auto`: `round watch` and `round tick` run it themselves, and a tick lists it as `did review-relay`.

Known PR heads count once until the count resets, including a return to an earlier head. Short and full SHAs match case-insensitively when the short form has at least 7 characters. This rule applies with or without `round.support`; a bounce with no known head always counts. The cap is checked before deduplication.

`review-relay` counts one bounce on the item (the same counter as `round bounce`), sends the comments to the worker as a signed `REVIEW` relay and marks the slot `busy`. The worker checks each comment against the code, fixes what holds, pushes, answers on the PR with `rota worker reply`, and prints `ROTA-DONE` again. At `round.freshAt` (default 2) the relay is a transfer instead: the branch moves to a free slot at the same tier with a brief of the findings still open in the last review and the review link, and the waiting comments go to its inbox, so the second attempt does not inherit a context that already holds the wrong model. With no free slot it relays in place and says so. At `round.maxBounces` nothing is relayed: the slot stays `done`, rota escalates once on the PR, and under `auto` the tick does not merge it. Hand the item to a stronger worker or to the human, as in [Bounce it](#prs-in-review). The merge stays yours: the loop never gates or merges. Under `manual` the tick only lists the review item and merges as before; under `auto` it skips the merge for a slot it relayed or could not relay. The same text is written to the slot's durable inbox first: the pane copy can cross a worker's `ROTA-DONE`, so `rota worker inbox <slot>` shows the worker what it missed and `rota worker done` refuses while that mail is unread or its request remains pending.

### Reading and resolving inbox requests

New REVIEW and BASE mail is actionable. Reading it, or acknowledging it with
`rota worker inbox <slot> --ack --upto <seq>`, leaves its request pending. The
worker must resolve each request before reporting done:

```sh
rota worker inbox nia
rota worker inbox nia --handled 3 --reason "Fixed the reported cases and posted proof on the PR"
rota worker inbox nia --returned 4 --reason "This request belongs to another issue"
```

`--handled` records the completed work; `--returned` hands the request back for
orchestrator routing. Both require a reason. Returning a request grants no
permission to expand the assignment. Informational mail and records written by
older rota versions retain the acknowledgement-only path.

An interrupted worker sees pending requests again even if it already acknowledged
them. When an assignment ends, unresolved actionable requests are returned with
their original task and attempt. The next assignment does not inherit those
obligations. The orchestrator reads `rota worker inbox <slot> --all` to see returned
requests and their reasons, then explicitly routes any follow-up through the
normal assignment or relay flow. The same history includes handled requests.

## Follow-ups

A PR in review has no slot. When a person then asks for more work on it, that request should not
wait behind fresh backlog work. rota reads each queued PR for review input newer than what its worker
already saw. The PR becomes a follow-up when that input includes at least one comment or review by a
person: a login with write access that is not a bot (`<name>[bot]`, GitLab's `project_<n>_bot`
users). rota's own marked comments (main's `review-bounce` of a support PR included, since rota
posts it under the maintainer's login), approvals, review verdicts and input from bots or from users
without write access never make a follow-up. Once a person has asked, the bot and stranger comments
and a `review-bounce` go to the worker in the same inbox mail. Telling a person from a stranger needs the
forge's write-access lookup, which rota has for GitHub only: on GitLab no PR becomes a follow-up.

Under `round.reviewLoop: auto` a queued PR that fails the gate (`stale`, `provenance-fail`, `verify-failed` or `vacuous-tests`) also restarts as a follow-up on a free slot, with the verdict in its brief. The autopilot starts a follow-up before it assigns any backlog item:
`round transfer` moves the issue to an idle round slot with the review input in its inbox, and counts
a bounce. Everything a transfer checks still applies: the claim, overlap, the harness and account
checks, `round.maxBounces` and, later, the merge gate. Under `manual` the tick only lists it, and
`round transfer` by hand takes a free round slot: only the `auto` tick uses reserve slots.

`round.followupReserve: N` (default 0) keeps the N roster names after the round's slots for
follow-ups. `round start` provisions them; `round assign` and the tick never put backlog work there.
When every round slot is busy, a follow-up takes a free reserve slot: an idle one, or one whose
follow-up is done (its PR goes back to review). A slot that `round transfer` would refuse, for
example one with uncommitted changes, is passed over. A reserve slot that holds work drains like any slot
past `round.slots`, so restarting the watch or the round loses nothing. `round status` shows a busy
reserve slot as `draining` and an idle one as a plain idle row.

Under `auto` the tick does not merge a PR while a follow-up waits on it or while its review input
cannot be read, just as it does not merge a `done` slot with review input it could not relay. Under `manual` the PR still merges.

A follow-up that cannot start stays pending and the tick lists it as a `followup` item with the
reason: no idle slot and no reserve, the reserve busy, a roster too short for the reserve, accounts
cooling down, `round.reviewLoop: manual`, the bounce cap, or the transfer's refusal.

## Asking the maintainer

A worker or the orchestrator that needs a human decision does not guess. `rota round escalate send`
posts the question on the issue or PR thread and raises a host notification; `rota round escalate check`
reads the answers back.

Run `rota round status --needs-you` for a list of what waits on the maintainer:
open escalations, needs-human parks, merge approvals, stale-claim reclaim approvals
and unfiled bugreports. Raw worker questions and bounce-cap audits belong to the
orchestrator; they reach this list only after an escalation or handoff to the human. Each row shows the item, question, compact age (`4m`, `2h`) and a one-word default reply. Use
`--json` for the same list as `needsYou`. Explicit Spec waiver requests are
escalations; an ordinary failing review remains work for the worker. An unknown
age means the source has no recorded timestamp. The command never answers an item.

Status and the watch's forge pass refresh a local count for the prompt. A prompt
might say `3 wait on you, as of 4m ago`; it never calls the tracker to refresh that
count. Missing snapshots and snapshots older than the watch heartbeat (ten minutes
by default) are omitted. Run status again to pick up label-only changes immediately.

When several decisions wait, type `/rota-answer`. The orchestrator then asks them one by one (the
`AskUserQuestion` picker in Claude Code; one message with an `A)` to `E)` list elsewhere, `A)` the
recommendation, the last entry "Write your own answer"), records each answer as a `decision` comment
and applies it before the next question. Otherwise rounds never use a blocking picker, and the
orchestrator never starts `/rota-answer` itself.

```sh
rota round escalate send 59 --slot ben --title "Keep the old flag?" --body-file question.md \
  --options "keep it" --options "drop it" --recommend 2 --cost-if-wrong "one more breaking release"
rota round escalate check
```

Every escalation is decision ready: at least two `--options` and a `--recommend` (the option's number),
or `send` exits 4 and posts nothing. The comment lists the options, marks the recommended one and
states its cost if wrong. A reply of `ok`, `yes` or an option number resolves to that option in
`escalate check`; anything longer is read as prose.

Delivery is recorded separately from the answer status. A new send first saves its complete request
as `ready`, then records `unknown` immediately before creating the tracker comment. A successful
create is saved as `delivered`; `check`, `status` and `reconcile` expose the delivery state,
attempts, last error and next retry time in additive JSON and text output. Existing answer statuses
and counters keep their meaning. A visible `Delivery reference: rota-escalation/<32 lowercase hex characters>` line in the
comment lets recovery find a create whose response or local save was lost, including on trackers
that strip hidden markers. Repeating the same request resumes its saved delivery; identical
undelivered input can also resume. A different request against an open question remains refused.

If a merge approval fails before creating its comment, repeat the merge command with `--escalate`
when its retry is due. This resumes the saved `ready` approval and preserves its original question
and delivery reference. `check` and `watch` can inspect it but never create the comment.

An `unknown` create is never posted again automatically: `check` and `watch` only look for its
reference and adopt it if found. Transient delivery and lookup failures are retried only when due,
starting at five seconds and doubling to a five-minute cap; calls before the saved due time make no
retry request. If an unknown comment never becomes visible, it remains unresolved and inspectable:
absence cannot prove the tracker did not accept it. After delivery, the host notification is best
effort; a crash before its sent marker is saved can cause a duplicate notification, but never a
duplicate escalation comment.

An escalation has a deadline when you pass `--timeout <s>`; past it the entry counts as timed out.
A slot waiting on an open escalation is never reported `stalled`. Under solo mode the comment is the
only channel, because there is no host to notify.

## Merge approval

After a worker opens its PR (pushed, worktree clean) it runs `rota worker done <slot>` as its last action. When `test.fast` is set, the verb
refuses (exit 4) unless the slot's item has a PASS proof row for it at the branch's current HEAD,
recorded with `rota proof record <ID> -- rota test run fast`. A later commit makes the row stale, so
the worker records again. With `test.fast` unset it warns and skips that check. The worker brief then tells the worker to run `rota test run full` and have it green first, and `rota round start` warns once that the proof rows will be missing (reviewers treat that as minor at most). On success the slot is
marked `done`.

If a recorded PR has already merged or closed, `worker done` accepts a missing or
stale remote branch ref after confirming that state with the forge. It warns that
the push check was skipped; the worktree must still be clean and the other checks
still apply. Open PRs and unavailable forge reads keep the push requirement.

For a split issue, the worker can finish its next slice on another
`<agent>/<issue>-<slug>` branch after the recorded PR has merged. If that branch
has an open PR in the same repository, `worker done` checks its pushed HEAD,
proof and acceptance marks, then records the new branch and PR on the slot.
`round status` shows that binding. A different agent or issue, or a branch
without an open PR, is refused with both branch names in the message.
Rebinding also refuses when the recorded PR closed without merging or the forge
cannot confirm the required PR states.

Before recording done, the verb also warns for each missing `## Approvals`,
`## Rulings` or `## Assumptions` heading in the slot branch's open PR. If the slot
has no PR URL recorded yet, done looks up the open PR by branch. Add the missing
sections before review; `None` or empty content is allowed. These warnings do not
block done. With no open PR or an unavailable forge, this check is skipped.
Done warns about missing Approvals even when no relay is logged; the gate permits
that omission when there are no relays.

On the issue backend, before reporting done, workers mark each verified `AC-n` on the lead and every open
bundle member with `rota plan pass <ID> AC-n --proof '<sha>:<check>'` (use an issue key
such as `'#2150'`). The sha and check must name a recorded PASS row from
`rota proof show <ID>`. When the check itself contains quotes, put the whole value in double
quotes instead. Proof rows alone do not mark acceptance. A plain done or
`--outcome done` refuses (exit 4) while explicit criteria on tracker items the PR closes are unmet, listing them and
their marking commands. Changed criterion text or withdrawn proof makes a mark unmet
again. When PR closing information cannot be read (for example, with a local origin),
done checks all held tracker items; it does not require a reachable forge.
Items without explicit `AC-n` ids keep their existing behavior.

For an unmet criterion, leave it unmarked and report `--outcome partial --summary-file <f>`
(or `failed` when nothing can be delivered). The file has three lines: what changed,
what was found, and each unmet id with its reason. These outcomes preserve the merge
gate's hold until the orchestrator handles the gap, unless every criterion ends up met (by proof or a maintainer decision comment, `rota plan pass <ID> AC-n --decision <comment>`): then the gate lifts a `partial` itself and audits it. A `partial` may also report a failed pre-flight on the third line; it needs no PASS `test.fast` row. Non-closing `Refs` slices and file-mode
items keep their existing done flow. An intentional close with gaps uses
`rota item complete <ID> --commit <sha> --unmet-reason <text>` to record the unmet criteria
and reason. The merger handles this; a worker never closes an issue to bypass the refusal.
The gate skips acceptance once that issue is explicitly closed.

To run separate plan tasks of a `partial-slice` issue in parallel, split a task into
its own issue before assigning it:

```bash
rota plan split 2325 --task T5
rota round assign <child-id> --agent dana
```

The child carries the task instructions and the acceptance criteria named by its
`Serves:` line, and links back to the parent. The parent records the child under
`Split tasks` and replaces that task's plan instructions with a delegation notice.
The child inherits the parent's issue type. Set its size and risk labels explicitly.
Another slot can keep working on the parent; each issue still has its own claim.
If that worker has already read the original plan, relay the delegation before
assigning the child.
A plain rerun also adopts an open child whose `Split source` matches the parent and
task, including after a failed plan write. Use `--child <ID>` to select a child
explicitly when more than one matches. Plan-note locks coordinate checkouts on one machine;
coordinate splits across machines through the issue thread.
After the child merges, have an author with write access record a decision comment
on the parent referencing that merge, then mark the served criterion with
`rota plan pass <parent> AC-n --decision <parent-decision-comment-id>`; the child's
proof does not mark the parent automatically.

`rota worker gate <slot> --base <branch>` is the one merge path in a round. It checks the branch is
fresh, the PR is the worker's, provenance holds and the PR body closes the slot's issue
(`Closes #N`, unless the issue is labelled `partial-slice`), then builds a scratch
merge of the PR into the base (a worktree under `$TMPDIR`), runs `test.full` there, then `test.e2e`
when set, and merges on a pass. After a PR lands (by `gate` or `train`) the output adds one advisory
`HARVEST` line when a landed issue carries `learning` comments no `harvested` mark names yet. It
names the issues and a read command for each (`rota item comment list <id> --kind learning`); fold them in at
[`/rota-learn`](learning.md#rota-learn). It never changes the verdict or the exit code.

Interrupting the gate during local verification exits 130 without a `GATE-FAIL` verdict
or a hint to send the slot back. Re-run the gate to finish verification.

A verification command that exits successfully still passes when a background child keeps its
output pipes open. Rota drains output for up to five seconds after the command exits, then returns
the captured output and the command's exit code. Background children are killed on cancellation;
normal completion does not kill them.

A worker's PR body carries four sections besides the closing keyword: `## Approvals` (the channel of each
decision it acted on), `## Rulings` (its own calls, each with a cost if wrong), `## Assumptions` (each
question the issue left open that it answered from the code, `None` if there were none) and the
`Door:` line. The gate checks approval provenance and requires the Assumptions and Rulings
headings. It names every missing heading in one refusal and remedy. It checks their presence
only: `None` and empty sections pass. The orchestrator reads
the content before review.

Done and the gate match these headings without regard to case, indentation,
trailing whitespace or extra whitespace after `##`. For example,
`  ##  Assumptions` is accepted. The Approvals section still ends at the next
unindented `##` followed by whitespace or the end of the line.

The gate refuses before it merges anything (exit 4, nothing lands) in these cases:

- **A recorded FAIL verdict** on the slot's branch (`blockedBy: verdict`, verdict `verdict-blocked`). A newer
  PASS of the same kind clears it. A review record at the current head with a blocking finding
  refuses the same way, even when its verdict is CONCERNS; a newer record at a new head clears it.
- **A missing `## Assumptions` or `## Rulings` heading** (`blockedBy: assumptions-missing` or
  `blockedBy: rulings-missing`). Add the heading to the PR body and retry.
- **No `Closes #N`** in the PR body, or on Jira, Linear and It's a Plan no issue key in the branch or PR title (`blockedBy: closes`), unless the issue is labelled `partial-slice`.
- **An unpicked best-of attempt** (`blockedBy: best-of-unpicked`).
- **A missing review verdict.** The depth `ship.review` resolves for the branch (diff size, the issue's labels) decides what must be on record: `full` both the Spec and Standards verdicts, `light` the Spec verdict (the Standards verdict when the slot has no issue), `none` nothing (`blockedBy: review-missing`). Run `/rota-review`, which records them.
- **Nothing to verify with.** When `test.full` and `test.e2e` are both empty and `test.fullWhere` is
  `local`, the gate would merge a tree no command checked, so it stops (`blockedBy: no-verify`). Set
  one with `rota config set test.full '["<command>"]'`, or pass `--no-verify` to merge unverified on purpose.
  The train takes the same flag.

A train excludes PRs missing these headings or a required review verdict at their current head
before building or verifying its merge. Each exclusion prints a `TRAIN-SKIP` note, including
when every member is excluded. The JSON `culprits` list names its target, PR and `blockedBy` reason (`assumptions-missing`, `rulings-missing` or
`review-missing`). The remaining PRs train normally. If every PR is excluded, the train exits 4
with the first exclusion's reason, names every excluded PR, and verifies and lands nothing.
Other member-check and verification failures keep their existing stop behavior. An explicit
`--order` retains the order of the remaining PRs.

A local gate verifies before it merges. For a PR it first asks the forge whether the PR merges
cleanly; a conflict the forge reports (git can miss one, for example after a file move) is
`merge-failed` at once, before the slow verify. If the forge is still computing or the question fails,
the gate carries on. If the scratch verify fails (`verify-failed`), nothing landed and the PR stays open: send the slot back to fix it, then
gate again. If the base moved while the scratch tree verified, the verdict is `base-moved` and nothing
landed; gate again. After the merge lands, the gate compares the landed tree with the verified one. When
they match, that is the pass. When the base moved between the last check and the merge, the gate prints
`VERIFY-AGAIN` and runs the checks once more on the landed base; a red result there is `verify-failed`
with `data.changed` true, and you fix forward with a new PR. The merged PR's item is booked as landed. With `test.fullWhere` set to `ci`, CI
checks the merge result first and nothing lands when it fails.

After landing, the gate's pass text, JSON `sha` and posted report identify the PR's
landed commit, even if another push has advanced the base. When the forge provides
no merge commit for a fast-forward or rebase merge, the verified PR head is used.
Each landed train member's report identifies its own landed commit. A failed
post-landing verification names the local `HEAD` it checked, which can include
later pushes to the base.

For local verification, the gate and train retry a configured command once when its output
identifies assertion failures. Recognised runners: `go test` (`--- FAIL: <test>` followed by a final `FAIL` summary),
Playwright's list reporter (numbered `N) <title>` failures plus an `N failed` line), Vitest (` FAIL  <file> > <name>` plus a
`Tests  N failed` line) and `node --test` (TAP `not ok N - <name>` or spec `✖ <name>`, plus a `fail N` count).
A command wrapped in `rota test lock --` is classified like the bare command.
The retry runs sequentially in the same directory at the same clean tree. A pass stays green and
adds `FLAKY <command>` with failing test names and rerun wall time to the result's notes and structured `data.flaky` entries; it costs no bounce. A second failure stays red. A train run again after a `FLAKY` pass, on the same base and heads, reuses that green result instead of verifying again. A failed flake-ledger write leaves the verification verdict unchanged. Gates and trains report a `WARNING` note before or after landing; freeze recovery prints the warning on stderr and still clears the freeze when verification is green.
Build, setup, panic, infrastructure (connection refused, `ECONNREFUSED`, a Playwright `Test timeout of`, a bundler build error), timeout, signal and unknown failures are not retried.
The known-red exclusion ledger keeps its existing behavior and is checked before retrying.

Each recovery appends the command, failing test names, tree, PR references, round, timestamp
and both runs' output and exit status to the gitignored `.rota/flakes.jsonl` in the gate
checkout. `rota test flakes` ranks commands and test names by repeat count. `rota round summary`
and the wind-down summary report the round's recorded recoveries as `metrics.flakes`.
A missing or unreadable ledger makes that metric unavailable, rather than claiming zero flakes.
CI verification, `rota test run` and `## Try it` steps do not retry. Wrapper output that does
not identify assertion failures also stays red; this repo's `test/gate.sh` needs the separate
adapter tracked in #2196 before it can use sequential retries.

### Test maintenance

Each local gate and train run also writes a `verification` row to the round ledger: the tier, its
wall time and each configured command's wall time and exit code. Cached and CI answers write none,
so older rounds and CI-verified merges have no timing, and the audit says so rather than reporting
zero.

`rota test-audit` turns those rows, `.rota/flakes.jsonl` and `.rota/gate-audit.jsonl` into a report,
then adds what the repo shows: runs per Playwright project and spec from `playwright test --list`
(each config, with the repo's own installed runner; nothing is downloaded), test files per source
module, helpers declared in more than one test file, `package.json` test scripts that no `test.fast`,
`test.full` or `test.e2e` command references, and README counts that disagree with `--list`. It runs
no suite and changes no test. A report with no missing evidence records an audit checkpoint.
Its approval count includes only human approvals; autopilot actions and gate outcome rows are excluded.

A ledger line whose `detail` is present but is not a JSON object makes the ledger evidence
unavailable, including when `detail` is `null`. A missing `detail` is allowed; a verification
event without measurements is reported as a malformed event.

Two opt-in thresholds (0, the default, disables each) make `/rota-work` and `/rota-orchestrate`
suggest a maintenance round in their reconcile step: `test.audit.maxFullGateSeconds` (the latest
measured `test.full` after the last audit is slower) and `test.audit.prsBetweenAudits` (that many
merged PRs since it). `rota test-audit --check` reads only the records and the checkpoint. `rota round start` runs that check and reports it (`data.testAudit`, plus a `test-audit` text line when due); the autopilot tick raises it once per round as a `needs-you` item and does nothing else with it. Every item a
maintenance round creates carries two rules in its Out of scope: no assertion is dropped without a note
in the PR body, and stored refs and the pixel tolerance stay untouched.

After `test.full` and `test.e2e` pass, the gate runs the `## Try it` steps of the slot's issue on the merged tree, in order, stopping at the first failure. A step fails on a non-zero exit or a missing `expect:` substring (`verify-failed`, nothing lands). The steps run only when the issue's author and last editor have write access on the forge (a file issue source runs unchecked); otherwise the gate notes `BEHAVIOUR-SKIP` and continues. The transcript goes to `.rota/qa-runs/behaviour/` and a `behaviour` verdict is recorded. `--check-only` and `--no-verify` skip the run.

If the registry cannot be read while building a step's environment, a `BEHAVIOUR-ENV`
warning names the error. Steps continue without the slot's port and database variables.

Headings inside backtick or tilde code fences are literal examples: they do not select or end item
sections, satisfy template headings, or direct section updates. Within an actual `## Try it`
section, fenced commands and `expect:` lines are examples too and do not run. The parser keeps
the original issue line numbers for actual steps. Longer fences need a closing fence of at least
the same length and marker; an unclosed fence makes the remaining lines literal. A backtick
fence's info string cannot contain a backtick; such a line leaves the following headings and
criteria visible. Tilde fences allow backticks in their info strings. Section reads still return
the raw contents, including fenced examples.

A branch that is only behind the base is merged as is when the merge is clean, even when both sides
changed a file: the `STALE-MERGE` note names the shared files (`round.sharedPaths` aside) and the gate
verifies the merged tree. Only a conflict sends it back as `stale`. A `stale` or `provenance-fail` refusal is not a bounce: it is
counted nowhere and never parks the item, because the worker repairs it (merge the base, fix the PR body). Review bounces
still count per item (`round bounce` and the review relay only); at `round.maxBounces` (default 3) `round bounce` refuses (exit 4) and the review relay escalates on the PR. Nothing parks the item. A pass resets the count, and `0` turns the cap off.

### CI and `GITHUB_TOKEN`

Pushes and comments made with the workflow `GITHUB_TOKEN` do not trigger other workflows. If a CI check
should run on a commit rota pushes, or on a PR rota opens, push and open it with a personal access token or
a GitHub App token instead.

### Merge train

When reviewed PRs are due and the land lock is free, pull main and start the
landing in the background before reconciling, reading status or filling free
slots. Assign ready candidates while it runs. Do needed transfers, file-backend
assignments and gated-slot resumes that move no PR to the review list before
starting: the running landing still refuses them. An empty or unreadable lock
holder also refuses assignments; retry refused operations after the verdict.

Train nudges name the landing first, then `assign while it runs` (JSON
`trainNudge[].assignWhileRunning`). File backends retain `assign first` and
`trainNudge[].assignFirst`. Both verbs give the same advice on stderr and in
JSON `warnings` at startup, naming the slot and assignment command. The warning
is advisory; `--no-assign-check` skips the lookup for scripted runs. Previews
(`gate --check-only` and `train --plan`) skip it.

With two or more reviewed PRs waiting on one base, `rota worker train <slot|PR>... --base <branch>` is the
default way to land them; a single `gate` is for exactly one waiting PR. The train gates them together and
pays for the verify once instead of once per PR. A gate or train takes about 10 minutes (median; `rota test-audit` shows current timings): start it
as a background command, review the next PRs meanwhile, and read the verdict when it
exits. `round assign` refuses (`gate-running`, naming the PR the gate holds the lock for) only a slot whose branch or PR the gate or train holds; other slots stay assignable, because the gate verifies in its own scratch tree. Without `--agent` it skips a gated slot when another free slot exists. A done slot whose PR the gate holds can still take its next issue with `--agent`: the PR moves to the review list first, and the train lands each member by its verified PR and head. A lock that names no slot or PR, and every assign on the file backend, still refuses all slots. `round transfer` refuses while any gate or train runs. `round watch` returns when the lock clears, so retry a refused verb then. The autopilot tick reports `deferred` instead of erroring. Don't start a second gate or train beside it, and don't write tracked `.rota/` files on the base
checkout until it exits; the checkout guard fails the gate on a changed tracked file. It checks each member the way `gate --check-only` does,
merges them onto the base in a scratch worktree in the order it picks, runs `test.full` on that
tree, then `test.e2e` when set (the most expensive tier runs once per train, not once per PR), and on a pass lands every member through the gate in order. If the base or a member's head moved
while it verified, nothing lands (`base-moved`); the same verdict stops the train mid-way if the base changes between landings. Members must be all PRs or all slots without one.

PRs the forge already reports as merged into the requested base are reported as
`ALREADY-MERGED` and skipped, even if their head branches were deleted. The train
continues with open PRs; if every target is already merged, it succeeds without
verification or another merge. A conflicting open PR still gets a hint naming
its owning slot, or its branch when no slot owns it.

After the tree verifies and before anything lands, the train also runs each member's `## Try it` steps in the scratch tree, member by member in merge order. A member whose steps fail is the `culprit`. `--no-verify` does not skip this.

The train orders the members to cut conflicts: PRs that share no path with another candidate go first (lowest PR number first), then the PRs that share paths, smallest diff first. It prints one line per PR with the reason (`no shared paths`, or `shares 2 paths with #12, #15`) before it pushes anything. `--order 12,15,9` replaces that order and must name every PR exactly once. If a shared-path member conflicts with the ones before it, the train names the pair, exits 4 with `blockedBy: order` and pushes nothing; a conflict under `--order` is `merge-failed`. It never rebases a PR for you.

Gates and trains on one repository queue on a single lock (`<git-common-dir>/rota/land.lock`), held from the scratch worktree through landing. A second gate or train waits instead of running beside the first, so neither sees the other's scratch worktree and neither lands inside the other's verify-to-land window. `--check-only` takes no lock.

`rota worker gate <PR number> --base <branch>` and `rota worker train <PR>... --base <branch>` (a PR is a number, `#N`, `!N` or a URL: [PR references](../reference/cli-helpers.md#pr-references)) also accept PRs that no slot or review record owns (an orchestrator fix-forward PR, a PR after wind-down), reading their branches from the forge. They run the same freshness, provenance, approval, verify and land steps. The closes check takes the issue from the branch name and skips a branch that names none.

With `test.fullWhere` set to `ci` the train pushes its merged tree as `rota/ci/train` and waits for CI instead of running `test.full` here (`test.e2e` still runs here, after CI is green); bisect pushes each prefix the same way, one CI run per step. `test.ciChecks` names the checks that must pass and must not be empty. If a listed check never appears or CI does not finish in time the verdict is `ci-not-run` or `verify-timeout`, and nothing lands; a member that changes the CI definition stops it as `ci-config-changed`. See [running the full tier on CI](configuration.md#running-the-full-tier-on-ci).

Before retrying or bisecting a red tier, the train checks for a slow run whose failures are all explicit test timeouts. If its measured duration is **more than three times** the median of prior successful local verification runs for the same tier and ordered command list, it stops with `TRAIN-FAIL transient`. Nothing lands, no member is blamed, and the autopilot retries every member on its next tick. The message names the tier that ran (such as `test.small`), the duration and the median. This is an unattributed failure: machine contention is possible, but a timeout regression is still possible too. Retry when the machine settles.

The timeout check recognises Vitest and Playwright failure details with matching failure counts (adjacent Vitest headings may share one timeout detail), and Go package timeout panics when every failed package timed out and no assertion failure is reported. Missing history, missing measurements, CI runs, unknown output and mixed timeout/assertion failures keep the usual diagnosis. The baseline comes from the verification rows in the local `.rota/ledger.jsonl`; failed runs do not enter the median, and this train's run cannot set its own baseline. A transient failure never becomes a cached pass. This check also applies with `--on-fail stop`.

A missing ledger remains empty history. A ledger I/O error stops the train with
`check-broke` before verification or attribution; fix the read error and retry.

Other red trains, from either tier, bisect (up to ceil(log2 n) extra verifies, on the assumption that the base is green; a red base is reported as such): the train verifies growing prefixes of the order and names the first member whose merge
breaks the tree. Before it blames that member, the train reruns only the failing tests on the base plus that member alone, so a red ends in one of three classes:

- **Culprit**: the member is red alone. The verdict is `verify-failed` and the member is named `culprit`. Send it back to its worker.
- **Interaction**: the member is green alone, but red together with an earlier member (the train reruns the pairs in order and names the first red one), or only with all the members before it. The verdict is `interaction`, the message starts `TRAIN-INTERACTION` and names the members, and no member is the culprit: no PR notice goes out and no bounce is counted. Hold those members and fix the interaction on one of them, then train again. The autopilot holds each at its head and lists it as `train-interaction` in `needsYou` (`fix on one of: a, c; bounce neither`). A new head on the member you fix releases only that member; the others stay held at their unchanged heads. Once the fix lands, release each of them by merging the base into its branch (a new head), or land it by hand with `rota worker gate` or `rota worker train`, which do not read the autopilot's holds. When the interaction names every member up to the red one, train them two at a time to find the pair.
- **Flake**: a command whose failing tests pass on the one sequential retry inside the run never reaches the bisect. It is recorded as `FLAKY` (see below) and blames nobody. A red that survives that retry but passes on the member alone, on every pair and on a rerun of the red prefix is a flake too: the message starts `TRAIN-FAIL unreproduced`, `FLAKY` notes name the failing tests, and no member is the culprit, sent a PR notice or blamed in the train cache. Train again. The autopilot holds no member: it skips them all, reports none in `needsYou`, and the next tick trains them again.

The reruns select the failing tests through `test.vacuousCommand` (`{packages}`, `{tests}`) when the output names them, and otherwise rerun the failed command; their time counts as diagnosis. A member that does not merge on the base alone, and a train verified on CI (`test.fullWhere: ci`), keep the old culprit naming, with a `TRAIN-UNCLASSIFIED` note.

With `test.rerunCheck` set, a red check runs alone: the key holds a one-check command and `{check}` is an id the gate log reported. The log contract: `FAIL <check> (exit N)` per red check, `RETRIED-CHECK <check>` under it when the gate already re-ran that check alone and it stayed red, and one `FAILED-CHECK <id>` per piece the command can run. `test/gate.sh` prints them (a smoke section path is the id, from the runner's `smoke: failed section:` line), and rota's own value is `SECTION_LIST={check} bash test/gate.sh`. A failure that names Go tests narrows through `test.vacuousCommand` as before, only when no other failed check is left unselected, and any such swap counts as narrowing: its pass needs a green full re-run before FLAKY, with the key set or not. It reaches three places:

- **The re-run** runs only those checks, and is skipped when a failed check was already retried red (`RERUN-SKIPPED` note): that check is still red, so the train is no flake whatever the rest does. A narrowed run that passes is no flake until one full re-run of the failed commands is green too; red there is an interaction or ordering bug and goes on to the bisect.
- **The bisect** runs only the failing checks at each prefix. After it names the culprit, one full run of the members that would land checks them. If that run is red, the bisect starts over on the full tier with the new failure as its subject, so the second failure is attributed to its member and the first failure stays as `Original` evidence.
- **Only the key narrows ids and bisect steps.** With it unset, retried logs change nothing and only the Go `-run` swap remains, confirmed by a full re-run. With it set, a Go `-run` swap requires the only unselected red check to match `test.goCheck` (default `gotest`); set that name to match your gate's Go check. A log with no id and no named Go test, or a CI train, keeps the full re-run and the full prefixes.

Nothing lands unless you pass `--land-green`, which lands the members before the culprit (or before the member the bisect stopped on, for an interaction), and only a
prefix whose own verify ran green: a prefix that went red only during diagnosis never lands.
When the failure already names the test, `--on-fail stop` skips the bisect: the train ends after the
red run with its evidence, names no culprit and lands nothing, so `--land-green` has no effect with
it. A member that conflicts with the base plus the ones before it is `merge-failed` with that member named.
One merge approval covers the whole train. Bounces are not counted.

To find the members that can go together before a train refuses, run `rota worker train <members> --base <branch> --plan`. It runs no tests and pushes nothing. It lists the member pairs that conflict, names the largest conflict-free subset in merge order, lists the rest as order-blocked with the member each conflicts with, and prints the `rota worker train ... --order ...` line that lands that subset. It exits 0 with or without conflicts.

The preview asks Git about every pair, including members whose changed paths do not match exactly: adding a file `a` conflicts with adding `a/b`. A reported conflict can therefore have no shared paths. The preview checks pairs only; it does not detect interactions that require three or more members together.

To stop a train that is running or still queued, run `rota worker train cancel --request-id <id>`.
The id is the `requestId` the train printed (pass your own with `--request-id` to know it up front),
and `rota round status` lists each running train with it. Ctrl-C or SIGTERM on the train does the
same. The train stops its test commands and anything they started, removes its scratch tree, frees
the land lock and answers with verdict `cancelled`: the members that landed before the cancel (none
if it was still verifying), and the path of the verify log, which it keeps. A cancel that arrives
while the last member lands stops nothing, and the train ends as a normal pass. A cancel blames no
member and counts no bounce; `rota receipt show <id>` reports it as `cancelled`. There is no resume:
run the train again.

The train remembers what it has verified. Each passing `test.full` or `test.e2e` run is recorded in
`.rota/train-cache.json` (per developer, gitignored) under the tier, the base commit and the ordered
member heads. A re-run of the same train, or a bisect step that repeats a combination, reuses the pass
instead of paying for it again. A moved base or a pushed head misses the cache. Only passes are
cached: a red can come from the machine (a killed compiler, a load flake), so a failure always
re-verifies. The same file notes a member named as culprit at its current head, so a later train that
passes with that head clears the blame.

Whether a human also has to say yes is `ship.mergeApproval`:

| Value | Behavior |
|---|---|
| `none` (default) | The gate merges once its own checks pass. |
| `all` | Every merge needs a human. |
| `paths` | Only a merge that changes a file matching `ship.mergeApprovalPaths` does. |

```sh
rota config set ship.mergeApproval paths
rota config set ship.mergeApprovalPaths '["migrations", "*.lock"]'
```

When the policy covers a merge and no approval is on record, the gate exits 4 and merges nothing
(`verdict: approval-required`, with the matching files for `paths`). There are two ways to clear it:

- **Ask on the thread.** Add `--escalate`: the gate posts the request on the PR (or on the slot's
  issue when it has no PR) and exits 4 with the escalation id in `data`. Keep working other slots. Run
  `rota round escalate check`; once the reply is in, re-run the gate with `--approval <id>`. A reply
  approves when its first word is `approve`, `approved`, `yes` or `lgtm`, or its first two are `ship it`.
  Anything else holds the merge (`approval declined`) and the slot waits for you. Only the answer to
  the approval request counts. While another question is pending on the thread, the gate posts no
  request and warns you: answer that question first, then re-run with `--escalate`.
- **Answer at the keyboard.** Re-run with `--confirm --confirm-note "<the answer, quoted>"`.

`--approval`, `--escalate` and `--confirm` are mutually exclusive. An approval belongs to the thread,
not to a commit: pushes after the answer are covered, though freshness and provenance are re-checked
every time. Each approval is appended to `.rota/gate-audit.jsonl`. This policy holds at every
`autonomy.level`; see [manual gates](../../skills/references/manual-gates.md) and
[configuration](configuration.md#shipmergeapproval-and-shipmergeapprovalpaths).

`rota worker gate <slot> --check-only` judges freshness, PR identity and provenance and merges nothing.

#### Integration branch

`rota worker train <PR>... --base <branch> --integration <name>` lands nothing on the base. It merges each reviewed member `--no-ff` into `integration/r<round>-<name>`, at the head its review was checked at, merges the base in after them, pushes that branch and records it under `integrations` in `workers.json`. The branch is pushed before the verify, so a red tip still leaves a branch to fix on. Members must be PRs, the round must be started, and the flag cannot go with `--plan` or `--land-green`. `--on-fail stop` works: a red verify prints the failed tests and ends, with no re-run, diagnose or bisect. Without it, a red verify prints `verify failed: <tests>` as soon as it is red, before the re-run and the diagnose estimate (`diagnose estimate: up to N run(s)`), so the orchestrator can cancel instead of waiting. `round.batch` keeps its meaning (the in-flight item cap). An integration train takes its own lock, not the land lock, so a long verify does not hold up other landings.

A rerun starts from the pushed tip. Members already in it are skipped (`INTEGRATED`), a member whose head moved merges again (its new head needs its own review first, as for any train member), and the base merges in again when it moved. The push is a plain fast-forward: a branch that moved since the run started is refused (`base-moved`), never overwritten.

A member that conflicts, or a red test that passes on each member alone, is an interaction, not a culprit: the verdict is `interaction`, nothing is bounced and nothing lands. For a conflict, the members before it are pushed and the member is recorded as pending with the paths. The train files one interaction item (`INTERACTION-ITEM`), linked to the member issues and recorded on the branch, and a rerun with the same interaction reuses it. Assign it like any issue: its slot is cut from the integration branch and its PR targets that branch. The gate refuses that PR on any other base, and it gets no review of its own (`REVIEW-DEFERRED`). It is reviewed with the branch's other fix commits.

Review covers only the fix commits, the first-parent commits on the branch that rota did not merge itself. A tip with none needs no review. Otherwise the gate wants the verdicts its review depth asks for, recorded at a commit after which only rota's merges follow. `rota review package integration/r<round>-<name>` defaults `--since` to just before the first fix. Review depth, scope, brief, scaffolding and change classification use the same fix range.

A green train opens one PR from the branch to the base, with `## Assumptions`, `## Rulings` and a `Closes #N` line per member issue, every issue a bundled member PR closes included (on Jira, Linear and It's a Plan the bare key), and prints it; a rerun rewrites that body, so a member it added is closed too. A train run with `--no-verify` builds and pushes the branch and skips the verify even when `test.full` is set (note `NO-VERIFY`); like one with an empty `test.full`, it records no verified tip (`INTEGRATION-UNVERIFIED`). The gate then verifies the final tip itself and refuses a red one, so an unverified tip never lands. That gives the order build, look, refs, verify: `train --no-verify`, the look verdict, `rota worker refs`, then the gate, with no manual `train cancel`. Land it with `rota worker gate <PR> --base <branch>`, not the merge button. When the head is the tip the train verified and the base has not moved since, the gate lands without a second verify (`INTEGRATION-VERIFIED`). Otherwise it merges the base and verifies again (`INTEGRATION-REVERIFY`). A pending member, or one whose branch moved or is gone since its merge, refuses the landing (`stale`) until a rerun of the train. A plain train refuses the integration PR as a member: only the gate lands it. On landing the member PRs leave the review queue, their issues close (through the `Closes` lines, or on Jira, Linear and It's a Plan by the gate itself, for each member whose merged head the landed PR holds), the slots that held them are parked, and the record is marked landed, so `rota round reconcile` has nothing to repair.

In practice:

1. Train the reviewed PRs into the branch: `rota worker train 41 42 43 --base main --integration ui`. It pushes `integration/r<round>-ui`.
2. If it answers `interaction`, assign the item it filed (`INTERACTION-ITEM <id>`): `rota round assign <id>`. The slot's branch is cut from the integration branch and its PR targets it.
3. Land that fix PR into the branch with `rota worker gate <slot> --base integration/r<round>-ui`. It needs no review of its own (`REVIEW-DEFERRED`).
4. Run the same train command again. It skips the members already merged, merges the base again, verifies the tip, and opens the one PR to `main` (or updates its body).
5. Review the fix commits: `rota review package integration/r<round>-ui` starts at the first fix, then run /rota-review on it.
6. Land everything with `rota worker gate <PR> --base main`. On a pass the member issues end and their slots park.

#### Stack an integration branch

While the maintainer reviews one integration branch, the next batch can be verified on top of it: `rota worker train 51 52 --base main --integration b --onto a` builds `integration/r<round>-b` on the tip of the open `integration/r<round>-a`, and its PR targets that branch instead of `main`. `--base` stays the base `a` integrates into. The members keep their PRs on `main`.

The stacked branch cannot land while `a` is open: `rota worker gate` refuses it (`stale`) and names `a`. It refuses the same way when `a` was closed without landing. When `a` lands, rota retargets the stacked PR to `main`, merges `main` into the stacked branch and pushes it (`STACK-RETARGET`). If that merge left the tree as the train verified it, the verify stands and the landing skips a second one. If it changed the tree, the gate verifies again (`INTEGRATION-REVERIFY`). When a step fails, the landing of `a` still stands and says `pending`; gating the stacked PR repeats the move. This includes a failed PR body update: rota reports the error and keeps the stack record until the body names the new base, so the next gate retries it.

#### Renew reference files

A project that keeps reference images (screenshots, snapshots) often wants their renewal in its own commit, after the maintainer approved how the batch looks. Set `test.refs` (the commands that rewrite the files) and `test.refsPattern` (a regular expression matching the reference paths), record the approval, then run the verb:

1. Record the approval at the branch's tip: `rota verdict add integration/r<round>-ui --kind look --verdict PASS --sha <tip>`. An integration branch lives on `origin` only; `verdict add` resolves a branch with no local copy through `origin/<branch>`, and `rota verdict show` lists the `look`. It is a sha-bound verdict, so a push after it voids it.
2. `rota worker refs integration/r<round>-ui` (or just `ui`) runs `test.refs` in a scratch tree at the pushed tip. It commits the files that changed, which all match `test.refsPattern`, as one commit and pushes it to the branch.

It refuses, exit 4 and nothing committed, when there is no `look` PASS at the tip (`refs-no-look`, naming the missing approval), when a command changed a file outside the pattern (`refs-outside`, naming it) or when a command failed (`refs-failed`). A run that changes nothing reports `refs-clean`. A mistake in the setup also refuses with a next step: `test.refs` or `test.refsPattern` unset or a bad pattern exits 4, an unknown or deleted branch exits 3, an unreachable remote exits 5. The renewal commit is rota's own, like its merges: `rota worker gate` does not count it as a fix commit, so the `look` recorded before it stays the approval and no review is asked for it. A fix pushed after it is a fix commit and needs the reviews the depth asks for; the refusal names each missing verdict kind. At review depth `none` a fix needs no verdict.

## Best-of: two workers on one issue

For a hard issue where you want two independent attempts, label it `best-of:2`. It costs twice
the tokens, so use it only when choosing between attempts is worth that. `rota round assign <ID>`
then binds two free slots in one call, each with its own claim, branch and smoke section number.
With fewer than two free slots it refuses (`blockedBy: best-of-slots`) and changes nothing. When
`round.tiers` configures both `claude` and `codex`, and neither `--kind` nor a `harness:` label
pins one, the attempts get one of each. Each brief names the other slot and tells the worker not
to read its branch. Only `best-of:2` is supported; any other `best-of:` label is refused.

`rota round status` shows each attempt with its sibling (`404 (best-of: ben)`). Both PRs say
`Closes #<ID>` (or name the issue key), and `rota worker gate` refuses either one (`blockedBy: best-of-unpicked`) until
you pick:

```sh
rota round pick 404 --pr 512 --reason-file why.md
```

`pick` closes the other PR with a comment naming the winner and your reason, drops it from the
review list, releases its claim and frees its slot. Its branch stays until `rota reap`. Then gate
the winner as usual. If one attempt was returned, reclaimed or died without a PR, `pick` takes
the remaining PR alone; while the other worker is still building, it refuses. The autopilot
assigns best-of issues but never picks: the pick is yours.

An architecture-review item ends with its review result and no PR. When its worker prints
`ROTA-DONE <slot> issues:#a,#b`, read the issues and run `rota round accept <ID>`. It closes the
item with a note listing them, releases its claim and frees the slot, so no `reclaim` is needed.
On a hosted round, accept polls a slot whose saved state would block acceptance, so a fresh
completion line needs no manual `worker poll`. Hosted review workers report completion by
printing that line; `rota round report` is solo-only. If the worker filed issues but the slot
did not record them, pass `--issues #a,#b`.
A completed review with no findings prints `ROTA-DONE <slot> issues:none` instead. Accept it
with `rota round accept <ID>`: it closes with `Review done: no findings.` and frees the slot,
without a fabricated finding issue. An omitted list or bare `issues:` is missing evidence
and remains refused, even with a `--gist`. Running accept again on a closed item changes nothing.

A `decision:research` item (see decision milestones in `/rota-vision`) ends with a finding comment,
also with no PR. `round assign` starts it on the `light` tier (`--tier` overrides) and its worker
prints `ROTA-DONE <slot> finding:<comment-id>`. Read the finding, then run
`rota round accept <ID> --gist "<one line>"`: it closes the item and the gist lands in the
milestone's `## Decisions` list. A `decision:grilling` item is never assigned: `round assign` and
`round transfer` refuse it (`blockedBy: human decision`), `round candidates` lists it as not ready,
and the human resolves it with `/rota-brainstorm <ID>`.

For a no-PR item with unmarked AC ids, the filed issue list or accepted finding supplies a
recorded completion reason. The close comment lists those criteria and the reason. A read
or parse failure during acceptance preflight leaves the slot, feedback comments and
research decision log unchanged.

## Bundles: one worker, several small issues

Small related issues (a few follow-ups in the same two files) each cost a worker boot, a PR,
a review and a gate run when assigned one by one. Bundle them instead:

```sh
rota round assign 1559 --bundle 1563,1564   # lead 1559, members 1563 and 1564, one slot
```

The slot works on `<agent>/<lead>-<slug>`. Every member is checked for readiness like the lead,
and the overlap check runs against other slots for the whole bundle, so other slots see it as
one unit. Each member is claimed and marked in progress for the slot, and the brief quotes every
issue's Acceptance, Out of scope and Touches. `round.bundleMax` caps the members (default 3, `0`
means no limit). A `best-of:2` issue cannot be bundled, and a member another slot holds is refused.
rota does not judge whether the issues are related: that is your call.

`rota round candidates` helps you look: ready, non-Major candidates that share a `## Touches`
entry, a subsystem or an inferred scope carry `bundleWith` in `--json` and a `bundle? with ...`
note in the text output. It is a hint, and the orchestrator skill proposes each group with its
lead and member order.

Under `autonomy.level: auto` the autopilot tick bundles on its own, but only on strict signals
and behind `round.autoBundle` (unset, it is on under `auto` and off otherwise; an explicit value
wins, and `rota config show round.autoBundle` names where the effective value came from). The
items must declare overlapping `## Touches` (inferred scope never counts), all be size:Minor or
size:Cosmetic, depend on none of the others, carry no `decision:*` or `needs-human` label, and
number at most `round.bundleMax` including the lead. The lowest issue number leads, and the tick
output names the bundle and the shared paths. Size:Major items are never auto-bundled.

The worker opens one PR with a `Closes #N` line for every issue (on Jira, Linear and It's a Plan, every
key in the PR title) and records proof per issue;
`rota worker done` refuses while any issue lacks its PASS row. `rota review depth` lists the
bundle and resolves to the highest depth any of its issues needs, so review each issue's
acceptance. The gate refuses (`blockedBy: closes`) a PR that does not close every one. A bundle
lands or bounces as a unit: `rota round bounce` counts it on the lead and refuses a member.

To drop one member, `rota round transfer <member> --to human`. Closing a member drops it too: `rota worker done` no longer wants its proof row, the gate no longer wants its `Closes` line, and the next `round assign` of the lead removes it from the slot's bundle.
To move the whole bundle to another slot, `rota round transfer <lead> --to <slot>`: the lead and every member change hands in one call and keep the branch and PR. If the receiver is busy, the refusal names the members and two routes that keep the bundle whole: the same transfer to a free slot, or `rota round return <slot> --reason <text>` then `rota round assign <lead> --bundle <members>`. Transferring members out and assigning them again does not work: they return as separate branches.
To drop the lead, `rota round transfer <lead> --to human`: the first member becomes the lead,
and the other members stay in order. The branch and PR stay in place, and an active worker
keeps its session. The dropped issue loses its claim and in-progress state and gets `needs-human`; the
gate requires closing references only for the issues still held. `round status` shows the new
lead. When only one issue remains, transferring it to the human frees the slot as usual.
Transferring a lead with members to another slot is still refused: transfer the members to
the human first, or return or reclaim the slot. `round return`, `round reclaim` and
`round wind-down` release the lead and its members together. `rota round status` shows the slot
as `1559 (+#1563, +#1564)`.

## Moving an issue that is assigned

```sh
rota round return ben --reason "wrong premise" --note-file next.md   # the worker's own verb
rota round transfer 59 --to dana --note-file next.md                 # orchestrator: to a slot
rota round transfer 59 --to dana --kind codex --model gpt-6.1-sol    # orchestrator: override harness and model
rota round transfer 59 --to human                                    # orchestrator: to the human
rota round transfer 59 --to human --cap-reason ambiguous-criteria --note-file audit.md  # at the bounce cap, after the criteria audit
rota round transfer 59 --to kit --tier heavy --tier-reason "bounced 3x"  # orchestrator: to a stronger worker
rota round reclaim ben                                               # orchestrator: dead or stalled slot
```

All three free the slot the same way: dirty paths are committed by name as
`wip: parked from <slot> (rota round <verb>)`, the work branch is pushed to `origin` (no force)
and only then is the worktree switched to `park/<agent>`. A failed push or a rejected commit
leaves the slot as found (exit 5), so the branch is never the only copy of the work. Each
posts a handoff comment on the issue (branch, head, state, reason, your `--note-file`) ending
in `<!-- rota:handoff <slot>@<round> -->`. Rota takes the branch only from handoffs written by its own
account or by someone with write access.

- **return** releases the claim and the in-progress label, so `candidates` lists the issue
  again; the branch stays and an open PR stays open. Run it inside the slot's worktree, or as
  the lease holder. An `assign` after a return starts fresh; `transfer` is the verb that
  continues a pushed branch.
- **transfer to a slot** checks the pushed branch out in the receiver's worktree and
  dispatches it with a brief that names the handoff; the in-progress label stays on. **To
  `human`** labels the issue `needs-human` (`issues.labels.needsHuman`), claims nothing and
  dispatches nothing; `candidates` skips it and `assign` refuses it until the human clears the label.
  `transfer <issue> --to <slot>` takes it back and removes the label.
  If a queued PR transfer fails after checking out the branch but before binding the
  receiver, rerun it to the same slot. A clean checkout of the queued branch resumes;
  unrelated unmerged commits or uncommitted changes still refuse.
- **reclaim** works on a slot that is `dead` or `stalled` (no commit, edit or state change for
  `round.stallMinutes`, default 30, `0` is off). A healthy slot needs `--force`; a live pane is
  killed first, and with no host to ask it is refused as `live agent`. It does not reassign.
  A slot waiting on review is healthy: a current done report or a finished host
  state keeps it out of the stall verdict, so reclaiming it requires `--force`.
  `rota reap` reclaims `dead` slots only, never `stalled` ones: a worker in a long test run makes no
  commits and looks stalled, and an unattended `reap --apply` would kill it.

`rota round status` lists the round's slots with host, PR and drift. `rota round reconcile` reports
drift between the registry, the host, git and the forge, including `stalled` (never repaired),
`lease-stale`, `claim-mismatch`, `claim-label-drift` and `unregistered-branch`.
When a slot records a closed, unmerged PR and an open PR heads the same branch,
`pr-superseded` names both PRs. `reconcile --apply` records the open PR's URL;
the next reconcile reports no drift for that record. A merged PR record is kept.
Each won round claim has a visible `claimed:<agent>@<machine>` label: `claimed:ben@main` on main,
or `claimed:ben@mac` for support slot `mac-ben` when `round.support` is `mac`. Comment claims
decide ownership; labels follow them. `--apply` repairs missing or stale claim labels without
editing the comment claims. Release removes that claim's label; completion and the merge gate
remove all claim labels and the configured in-progress, needs-review, changes-requested, blocked
and needs-human labels from closed issues. Reconcile and claim-label drift use the same cleanup rule. Open issues keep their workflow labels; cleanup
leaves unrelated labels and claim history intact.

After upgrading, run `rota round reconcile --apply` once to backfill the visible labels for
in-flight comment claims. It also repairs stray claim labels on open issues with no remaining
claim. Only `round reconcile` sweeps closed issues for claim labels; status, watch and the
autopilot tick all stay on filtered closed-issue reads. Reverting the change leaves `claimed:*` labels already written to
the tracker; remove those labels by hand.

A repair whose evidence could not be read this run (the host for a `dead-tab`, the
forge for a PR, merge or label finding) is skipped with a warning and stays in `drift`; run it again once
the host or forge answers. A slot whose PR has merged is parked, even one already marked `dead` because its
tab is gone; a slot whose worktree has uncommitted changes is left alone.

If `.rota/workers.json` exists but does not parse, every verb that writes it refuses (`fix or remove it,
rota will not overwrite it`) instead of starting from an empty pool. A verb that records a round event
(`round assign`, `round transfer`, `round report`) exits non-zero when its `.rota/ledger.jsonl` row cannot
be written, and the message says the assign, transfer or report itself did happen. Repeating a
`round assign` that failed this way, or at the dispatch, writes the missing row.

## Adopting work another tool started

A branch or worktree made by another tool (Codex's managed worktrees, a Claude Code agent team, a
cloud session) can join the round without rota driving the agent:

```sh
rota worker adopt codex/612-thing --issue 612
rota worker adopt ../thing-wt --issue 612 --name ext-1 --pr https://github.com/org/repo/pull/9
```

The argument is a local branch or a worktree of this repo. Adopt runs the overlap check `round assign`
runs. It exits 4 with `blockedBy` `overlap` (`--accept-overlap` skips only that), `registered` (a slot
holds the branch) or `held` (a slot holds the issue). The new slot is `ext-<n>` unless you pass
`--name`. Without `--pr`, adopt records the open PR the branch heads, so the gate and the train read it at
once; if the forge fails or no PR is open yet, the slot starts with none and `round reconcile --apply`
records it later. It is `external`: no session handle, so `worker dispatch` refuses it (`blockedBy: host`),
`round wait` and `worker poll` never read a pane, and `reconcile` reports no dead tab or stall for it.

`round status` shows it as `external/<state>`, worked out from the forge and git: `done` with an open
PR, `busy` when the branch is ahead of the base with no PR, `idle` otherwise, `unknown` when the forge
is down. The gate and the train treat its PR as usual and expect no relays. When the PR merges the slot
is released and its worktree and branch stay, since rota did not make them; `rota reap` lists the
merged branch. `worker gate --prune` or `round wind-down --prune` deletes both (a dirty worktree is
left). `wind-down` parks no adopted slot: it reports it `released` or `open`.

Set `round.adoptPattern` to a glob over branch names (`codex/*`; `*` stops at `/`, `codex/` or `codex/**` takes every level below; empty is off) and
`rota round reconcile` lists each matching branch that no slot holds and that is not merged as
`unregistered-branch`. `--apply`, and so the autopilot's first step, adopts those whose name yields an
issue number (`<agent>/<issue>-<slug>`, `issue-N` or `#N`). A blocking overlap becomes a warning and
the branch stays listed; a name with no number is listed as `needs --issue`. See
[orchestrator harnesses](orchestrator-harnesses.md#adopting-work-another-tool-started).

## What a round cost

Every round event is appended to `.rota/ledger.jsonl`: an assign, a worker's done or blocked
report, a bounce, a transfer, a best-of pick, a park, each gate verdict and merge, and a usage
limit hit (a reroute is the transfer it makes). `rota round summary` folds the file, with `.rota/gate-audit.jsonl`, into one
row per issue (slot, harness, account, assigned and done times, wall time, bounces, gate outcome,
merged), then totals per slot and per account, then an idle table (each stretch a slot sat `done` before
its next assign, with the median; `idle` in JSON), then the round's gate audit lines. A re-done after a
bounce is not counted as idle time.

The summary also prints round metrics, with a counting rule on each line:

- **Lead time assign→merged and done→merged:** each distinct merged PR's winning
  assignment, using its first assign, latest done report and first merge observation.
  Text prints durations; JSON gives whole seconds. Open PRs are excluded.
  The median averages the middle pair for an even sample; p90 uses nearest rank
  (`ceil(0.9 × samples)`). Missing or invalid timestamps make that metric unavailable.
- **Red-train rate:** non-pass train outcomes divided by recorded train outcomes. One
  outcome is recorded per completed train invocation, including refusals; plans and
  usage errors without a verdict are excluded. Member gate rows are not trains. Older
  rounds without train outcomes show unavailable.
- **Bounces per merged PR:** all bounce events in the round divided by its distinct
  merged PRs, including bounces on work that did not land.
- **Full verifications:** the round's `test.full` verification rows: run count, total
  wall time, red runs, and red runs that passed later with no assign, done, bounce or
  transfer for the issue between (a red that passed without rework). Cached and CI
  runs write no rows. A round with none shows unavailable.
- **Gate refusals:** gate verdicts other than `pass`, counted per verdict from the
  ledger's gate rows (train members excluded).

Missing or unreadable sources print `unavailable (<reason>)`, never a measured zero.
JSON puts these under `metrics`: `assignToMerged`, `doneToMerged`, `redTrainRate`,
`bouncesPerMergedPR`, `verifications`, `gateRefusals`. Each carries `rule` and `unavailable` (null when
available); lead times carry `samples`, `medianSeconds` and `p90Seconds`, while ratios
carry `numerator`, `denominator` and `value`. Unavailable numeric values, including
`samples` counts, are null.

Unreadable ledger lines are skipped and counted in `skippedLedgerLines` (across the
file). If a damaged event has a readable round number, only that round's metrics
become unavailable. A torn line whose round cannot be identified does not invalidate
other readable events. Once the ledger loads, an explicitly requested round with
no identifiable events exits 3. Missing or wholly unreadable ledgers return
unavailable metrics at exit 0, even with an explicit `--round`. Existing issue-row `mergedAt` and fallback `wallSeconds` retain the
last merge observation; only the new lead-time metrics use the first.

```sh
rota round summary              # the current round: live lease, else registry, else highest in the ledger
rota round summary --round 3
rota round summary --json
```

The quota share column is how many points of headroom the account lost between assign and done,
read from the account meter. No host reports tokens, so this is a share of the account's window,
not a token count, and it includes whatever other slots on the same account did in that time.
Codex slots, accounts with no meter reading and slots that `rota round switch` moved in between
show `n/a`: unknown is never printed as 0. A switched slot's row names the new account.
On a herdr or tmux round the done reading is taken when the pane reports done (`rota worker done`,
`worker poll` or `round wait`); under solo it is taken by `rota round report`.

## Two machines: main and support

Run `rota update` on either machine to check the installed version against the latest release and see the update command. The check writes nothing.

With `round.support` set, main labels issues for the support machine (`rota round support offer`)
and the two orchestrators talk through the issue thread. The support machine hands back an issue
it cannot work with `rota round support return <ID> --reason-file <f>`. Both `round watch` runs
wake on the other machine's PR changes and comments (the support machine's also on main's comments on the issue of a PR parked for review, and on a PR of its own that turns conflicting with its base), and main's merge gate accepts a support PR's
approvals from relays the support orchestrator posted as issue comments. Setup, pinning, claim
labels and hand-back are on [Support machine](support-machine.md).

## Winding down

```sh
rota round wind-down                # verify the base, park every slot, release the lease
rota round wind-down --reverify      # force a fresh test.full run
rota round wind-down --no-verify
```

A clean local full-tier gate or train records the landed base tree and the hash of
its `test.full` commands. Wind-down reuses that pass when both still match exactly:
`VERIFY-REUSED` names the record, `--json` adds `verifyReused`, and `verified` still
lists the passed commands. Any tree change, even docs or `.rota/` only, or a changed
command list forces verification. Missing or corrupt records also run it. Cheaper-tier,
skipped, CI-only, flaky-recovery and exclusion passes never create reusable evidence.
Use `--reverify` to force a fresh run. The read-only `rota worker verified --json`
checks the same evidence before a release (exit 0 with the record, 3 with `reason`).
It requires the selected base checked out clean of tracked changes in the project
root; `--base` overrides `git.baseBranch`. It works on support machines and reads
no live forge state.

The autopilot refuses to tick when `round-autopilot.json` cannot be read or parsed.
Wind-down also refuses before verifying or parking slots if it cannot read that stop
state. Repair the file before retrying; a missing file or one from another round
starts with empty state.

After the slot outcomes, wind-down prints the same table as `rota round summary` for the round it
closed (and `--json` adds it as `summary`). With no ledger it prints nothing extra.

Run it from the orchestrator that holds the lease, with the base checked out and clean in
the project root. For a round started with `--base <branch>` that is the given branch. It verifies the base (`test.full`) or reuses the matching pass, then parks every
roster slot on `park/<agent>` and releases the claims, then releases the lease. A red base
(`verify-failed`, exit 1) keeps the lease and leaves the autopilot stopped, so it cannot assign or merge onto a red base: fix the base, then run wind-down again (a green verify ends the round once no slot retains work). A slot with uncommitted changes or commits not on
the base is reported as `retained` and left alone (`holds-work`, exit 4) and the lease is kept; the other slots are
parked anyway, so fix the slot and run it again. If the tracker cannot be opened while a slot
records a claim, wind-down parks nothing, keeps the lease and the claim ids and exits 5: fix the
tracker config and run it again. Each parked slot gives back its lead and bundle members:
claims are released, workflow state labels are cleared and item clocks stop. A best-of sibling
that still holds a claim keeps the shared issue's state. A tracker write failure keeps the lease
and restores recorded claims and in-progress state for a retry. Branches stay; the `drift` count says
what `rota round reconcile` and `rota reap` still have to do. A failed status read
before or after parking produces a warning. If the final read fails, drift is
unknown (`null` in JSON), and the warning says so. After a round, run
`rota reap` ([doctor and reap](doctor-and-reap.md)).

The orchestrator then runs `/rota-pause` to record the next slate, open maintainer questions and anything not merged, and the maintainer continues in a fresh session, which reads the note through `rota round start --consume-handoff`.

## Solo mode

`rota round start` resolves the round's host once and records it in `.rota/workers.json`. With
`round.dispatch` at `subagent` (the default) or unset it is herdr inside a herdr pane (`HERDR_ENV=1`), tmux
inside tmux (`TMUX` set), and otherwise **solo**. An explicit `herdr`, `tmux` or `orca` is used as
set and fails when unavailable; solo is never a fallback from it.

Under solo, each worker is a Claude `Agent` subagent the orchestrator launches in the slot's
`.worktrees/<agent>` checkout. `rota round assign` returns the brief and the worktree instead
of starting a pane, `rota round report <slot> --state ...` records what the subagent said (`--issues "#a,#b"` in place of `--pr` for an architecture-review item, or `--issues none` for a completed review with no findings),
and `rota round wait` reads the registry without blocking. The pane verbs (`rota worker
dispatch`, `rota worker poll`, `rota worker session`) refuse. The registry holds what tab mode writes (minus the
pane fields), so `rota round reconcile`, the gate and the merge policy work unchanged.

**Every solo worker shares the orchestrator's session limit.** The subagents run on the
orchestrator's own account, rate window and context, so one usage limit stops every
worker and the orchestrator together, and every result lands in the orchestrator's
context. Keep solo rounds small (two or three slots) and the results short. Solo runs
Claude workers only: a Codex subagent cannot be given a working directory.

## Maintainer answers typed into a pane

A worker's question reaches you on the thread or in its pane. Prefix a direct answer with `m:` to make
it citable without a confirmation round-trip. The prefix is imitable, so a prefixed line that
contradicts the last signed orchestrator message still gets one confirmation.

## Internals

**The lease.** It is `<git-common-dir>/rota/round-lease.json`, so every worktree of the repo shares it.
The holder is the nearest non-shell ancestor of `rota` (in Claude Code, the `claude` process) plus its
start time. Pass `--holder-pid` where that cannot be read. A lease whose holder is gone is stale.

**Long waits in Claude Code.** The Bash tool kills a command at its `timeout`, which defaults to 2
minutes (`BASH_DEFAULT_TIMEOUT_MS`) and is capped at 10 minutes (`BASH_MAX_TIMEOUT_MS`). Either:

- raise the cap in `settings.json` under `env` (for example `"BASH_MAX_TIMEOUT_MS": "3600000"`) and
  pass a matching `timeout` on the Bash call; or
- loop on a finite `rota round wait --timeout` shorter than the cap.

## See also

- [A round cycle](../walkthroughs/round-cycle.md): shaping the slate, running a round, winding down and releasing, in order.
- [Unattended rounds](unattended-rounds.md): hooks, keepalive, usage limits and account switching.
- [Doctor and reap](doctor-and-reap.md): the preflight checks and what cleanup removes.
- [Codex workers](codex-workers.md): `--kind codex`.
- [Parallel work](parallel-work.md): several `/rota-work` sessions without an orchestrator.
- [Autonomy levels](autonomy.md): how far a run goes before it stops, solo or in a round; `auto` turns on the autopilot.
- [Contributing: rounds](../contributing/rounds.md): this repo's gate, repo rules and roster.

## Stale claims on another machine

`rota round status` reports a `stale-claim` finding when a remote holder has no recent
claim, PR update or origin branch activity. `rota round candidates` keeps that item
visible with `blockedBy: stale-claim`, `staleHolder` and `lastActivity`; `rota doctor`
adds a warning with the same holder and time. Local held items use the existing stalled
and claim-mismatch checks instead.

Claim times come from the tracker's server timestamps, for both marker comments
and plain claims on Jira, Linear and Itsaplan. Releasing a plain claim retains its
original time and comment identity in the release record before deleting the claim
comment, so adopt can still recognize a later takeover. Older releases without that
history cannot prove a takeover.

The default threshold is four hours for bugs, tasks and Minor/Cosmetic features, eight
hours for Major features. Configure `round.claimStaleMinutes` and
`round.claimStaleMinutesMajor`; `0` disables the corresponding class. PR comments and
reviews count through the forge's PR update time. Branch committer dates are clamped to
now. Claims without a known server timestamp are never stale. Automatic stale scans only read details
for items carrying `claimed:*` or the in-progress label. Explicit reclaim checks also
read unlabelled comment claims directly. Open-scope candidates still treat an open
comment claim as taken when its label is missing. Activity follows any resolving
PR and branch, including a transfer's original branch and a bundle lead's PR. Status,
candidates and doctor may fetch origin tips into local git objects and fetch metadata (including `FETCH_HEAD` and applicable remote-tracking refs);
they do not change project files or claims. An incomplete doctor scan keeps confirmed
findings and adds a warning with the reason.

Ask the maintainer before reclaiming: name the holder, last activity, and that the old
claim marker and claim label will be released and replaced. Record the yes as the
maintainer's own answer, then run:

```bash
rota round assign 7 --agent dana --reclaim-stale mac-ben@3
```

Assign rechecks activity before releasing anything. Recent activity, a different holder,
a disabled threshold or an unavailable activity read returns `blockedBy: not-stale`.
Existing readiness checks still apply; an open PR also needs an explicit
`--accept-open-pr` decision. Plain assign, the autopilot tick and `reconcile --apply`
never reclaim stale claims. The gate refuses an old holder's recorded `claimId` with
`claim-lost` while another claim holds the issue. PRs with no recorded claim are exempt.
Adopt refuses `claimed` only if the current holder is stale or authoritative claim history
shows that the branch's former claim was released and replaced. Fresh different holders
without that evidence do not prevent adoption; unreadable history is warned and skipped.

## Periodic checks after small landings

Set `test.baseEvery` to check the base after a batch of small-tier landings:

```bash
rota config set test.baseEvery 5
rota round verify-base
```

With `5`, five small-tier PRs may land before the next small landing checks
`test.full` on the base. A train checks first when its small members would take
the count past five. Docs-tier landings do not count. The default, `0`, disables
automatic checks; `rota round verify-base` remains available on demand.

The check runs on the resolved base tip in a scratch worktree under the landing
lock. Automatic checks apply only to the project base. A green check moves its
anchor; the count comes from the project ledger, without a stored counter. An
explicit check on another base cannot change the project base’s anchor. Missing
or unusable anchor evidence makes the count conservative and does not prevent a
fresh check. An on-demand check runs no test commands when the tree
and full command list already match a clean verification record. Projects using
`test.fullWhere ci`, or without `test.full`, skip this local check with a note.

A red check reruns the failed tests at the tip. If they pass, rota records a flake
and allows the landing. Otherwise it bisects first-parent commits since the last
anchor, names the culprit PR (or the commit when its subject names no PR), and
freezes further landings. The waiting gate or train reports `base-due`; it does
not blame the waiting worker. `rota round summary` counts these findings as
`Escapes`, counting each culprit once per round. Cancellation records no culprit or new anchor. If a red rerun has
no commits after the verified anchor, diagnosis stops with a “culprit
undetermined” error and records no escape.

Use a designated repair, a clean green `rota round verify-base`, or the explicit
freeze-clear override to recover; see [Recover a frozen base](#recover-a-frozen-base).
A manual clear remains effective across subsequent landings, even when the local
base checkout lags the remote. A successful base check or a full verified repair
ends the override; an on-demand red check does not revoke it. A fresh failure
after a landing can still freeze the queue. Runs accepted through known
test-ledger exclusions move the cadence anchor without creating clean verification
evidence or clearing an active freeze.

## Recover a frozen base

A failed verification after a landing, or a reproduced red periodic base check,
freezes the landing queue. `rota round status`
and the prompt digest show the frozen base, SHA and failed checks. Gate, train,
assign and transfers to workers refuse unrelated work until recovery. This
includes continuing queued PRs after review or a failed gate, and retrying an
unfinished transfer. Transfers to the human remain available. Adopting existing
external work remains available too: adoption registers it without launching a
worker, and its landing still goes through the freeze check. Name the repair with
`rota round freeze --repair-issue 123` (or `--repair-issue PROJ-123` for Jira/Linear,
`--repair-issue B07` on the file backend, or `--repair-pr 456` for an existing PR),
then assign and gate it normally. Tracker keys match regardless of letter case.
A transfer admits the designated issue or its recorded repair PR; every bundle
member must qualify. Assign and transfer judge the repair designation before
resolving the work's base; the landing check also requires the frozen base.
A verified repair landing clears the freeze. The
repair runs `test.full` and `test.e2e` even when its change tier would pick
`test.docs` or `test.small`.
After repairing outside the round, update your base checkout and run
`rota round freeze --verify`. Verification requires a clean checkout of the frozen
base at its current origin SHA and configured `test.full` commands or CI checks;
otherwise it refuses with exit 4. CI checks that time out or never run stop the
train without creating a freeze. To override the freeze deliberately, use
`rota round freeze --clear --reason 'why verification can be bypassed'`;
the reason is recorded in the gate audit. This also recovers an unreadable freeze
record or a freeze whose base was deleted. A manual clear records the frozen base
SHA when it resolves, otherwise the operator's current HEAD; replacing an unreadable
record is noted in the audit. Plain `round freeze`, repair designation and verification
refuse an unreadable record with exit 4 and the clear command. Status and the prompt
digest warn about unreadable records and show the recovery command.
