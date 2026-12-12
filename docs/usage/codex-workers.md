# Codex workers

A [round](parallel-rounds.md) can run OpenAI's Codex CLI as a worker beside Claude Code. A Codex worker
is a visible session in a herdr tab, a herdr-core terminal or an Orca terminal, the same as a Claude one: it takes one issue, works in its own
worktree, and opens a PR. The orchestrator, the gate and the merge policy don't change.

To use the rota skills from inside Codex, see [using the skills in Codex](codex-skills.md).

## Start one

```sh
rota round assign 59 --kind codex --check-only    # readiness, and the model it would use
rota round assign 59 --kind codex
```

`--kind` is `claude` or `codex`. Without it, the issue's `harness:` label applies (file backend: a `Harness:` field); with neither, `rota round assign` puts the issue on the account with the most headroom across the harnesses `round.harnesses` lists (or every harness with a `round.accounts` entry), so a Codex account with room takes work without a flag or label. A Codex-only project sets `rota config set round.harnesses '["codex"]'` once; autopilot, `rota round architecture` and `rota round transfer` then start Codex workers too. `rota round status` shows each slot's kind and where it came from. To pick a model per issue, add a `model:<id>` label or pass `--model <id>`; see [assigning](parallel-rounds.md#assigning-an-issue).

A `best-of:2` issue gets one Claude and one Codex attempt when both `round.tiers.claude` and `round.tiers.codex` are set and neither `--kind` nor a `harness:` label pins a harness. See [best-of](parallel-rounds.md#best-of-two-workers-on-one-issue).

## Read the slot's status

While Codex shows `Waiting for background terminal` followed by elapsed time, `rota round status`
shows the slot as `working` and `rota round watch` keeps waiting. This also applies when the pane
truncates the interrupt hint. A `ROTA-BLOCKED` sentinel or an approval prompt still needs attention,
even when the terminal-wait text remains visible. If a wait lasts longer than expected, inspect
the slot's tab to see what the command is doing.

## What you need

- **herdr, herdr-core or Orca.** Codex workers run under `round.dispatch` set to `herdr` (or detected inside a
  herdr pane), `herdr-core` or `orca`. Under tmux, `rota round assign --kind codex` exits 5 with
  `codex workers need round.dispatch=herdr, herdr-core or orca`. Solo
  mode runs Claude subagents only.
- **A Codex CLI with rota's launch flags.** rota does not pin a Codex version. Before it marks anything,
  `assign` and `dispatch` check that `codex --help` lists every flag the launch line uses. A missing flag
  refuses with exit 4, `blockedBy: "codex flags"`, naming the flag. A `codex` that is not installed or will
  not run is exit 5. `--accept-codex-version` is deprecated: it warns and does nothing.
- **A Codex login.** See below.

## Codex home and login

Codex workers use your default Codex account, as Claude workers use your configured accounts (or the
default config dir when none are configured). Each slot's own worktree separates them, and several Codex
processes sharing one home is ordinary Codex use. rota sets no `CODEX_HOME`, so Codex reads `~/.codex`, or the
`$CODEX_HOME` you already export. Sessions and history land there like any other Codex session.

rota does not log in for you. Before it marks anything, `assign` runs `codex login status` against that home.
When it fails you get exit 5 and the plain command:

```sh
codex login
```

Log in once. Slots need no login of their own.

rota writes nothing to `config.toml` or `auth.json` in the Codex home. The two dialogs that would stall an
unattended pane are answered on the launch line instead: `-c 'projects={"<worktree>"={trust_level="trusted"}}'`
trusts the slot's worktree, and `-c check_for_update_on_startup=false` turns off the update check. Under herdr,
`assign` also checks herdr's Codex integration in that home and installs it when it is missing; that install is
herdr's own and happens once.

Each slot keeps a state directory at `<git-common-dir>/rota/codex/<slot>` holding its prompt key (see
below). Codex never reads it. It sits beside the round lease, not in the worktree, so `git status` stays clean. Per-slot homes that earlier versions created in the same place are left alone; rota just no
longer points Codex at them.

### Several Codex accounts

To spread Codex workers over more than one login, list named Codex homes as `round.accounts` entries
with `"kind": "codex"`:

```json
{ "round": { "accounts": [
  { "kind": "codex", "name": "personal", "dir": "/home/me/.codex-personal" },
  { "kind": "codex", "name": "team",     "dir": "/home/me/.codex-team" }
] } }
```

Paths are machine-specific, so put the array in the gitignored `.rota/config.local.json`. A slot keeps its
account while it stays configured; a new Codex slot takes the account holding the fewest other Codex slots
(ties go in config order). `rota round status` and `rota worker pool list` show it as `codexAccount`; `round status` also gives `account` and `accountKind`. The
pane gets that account's `CODEX_HOME`, and login is checked in each home you configured:

```sh
CODEX_HOME=/home/me/.codex-team codex login
```

Codex has no scheduling usage meter, so the pick balances slot counts.
[Current weekly capacity](#read-current-weekly-capacity) is available for reporting.
A per-slot home exists only if you configure it as an account.

## Model tiers

A tier (`light`, `standard`, `heavy`) says how heavy a model the worker starts with, and how it sizes its
own subagents. `rota round assign --tier heavy --tier-reason "..."` picks one; the default is `round.tier`.
Claude and Codex both ship a tier map:

| Key | Default |
|---|---|
| `round.tiers.codex.light` / `.standard` / `.heavy` | `gpt-6-luna` / `gpt-6.1-sol` / `gpt-6-astra` |

Override any tier and the others keep their defaults. Set all three to empty and the worker runs on
Codex's own default model, and the launch command drops `--model`; one empty tier beside a set one is refused. `rota round assign --kind codex --check-only` prints the model it would use.

The launch command is `round.commands.codex`. Its default is `codex --model {model}
--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust --no-daemon --no-alt-screen`.
The bypass flags are there because nobody answers prompts in a worker pane. Scope, not prompting,
bounds the worker. A custom command receives the tier's model only through a `{model}` placeholder.
It must keep `--dangerously-bypass-hook-trust`: without it Codex skips the prompt check below, so
dispatch refuses it (exit 5). See [round keys](configuration.md#round-keys).

## What a Codex worker accepts

A Codex worker only takes text that rota signed. Models differ on unsigned pane text: one Codex model answered `ROTA-BLOCKED` to an unsigned instruction, the default one followed it
([#3](https://github.com/l4ci/rota/issues/3)). So for Codex the check doesn't rely on the model:

- On each task dispatch rota writes a fresh key to `rota-prompt.key` (mode 0600) in the slot's state
  directory. Every brief and relay it sends to that slot ends with a `--- ROTA-SIG <hmac> ---` line, an
  HMAC-SHA256 of the text under that key. Whitespace is ignored, so a pane that rewraps lines still
  verifies.
- The launch line adds a Codex `UserPromptSubmit` hook (`-c hooks.UserPromptSubmit=...`) that runs
  `rota worker prompt-check`. A prompt with a valid signature goes through. Anything else is blocked
  before it reaches the model, and the pane shows the reason. If the check itself can't run, the prompt
  is blocked too.
- A maintainer's answer typed into the pane with the `m:` prefix still goes through, as for Claude workers
  ([maintainer answers](parallel-rounds.md#maintainer-answers-typed-into-a-pane)). Anyone who can type in
  the pane can use that prefix; it is the one unsigned path left.

The check guards against text typed into the pane, not against local processes. The key is not
secret from the worker or from other processes of the same user, so anything that can read the slot's
key file can sign. Codex's behaviour when the hook runs past its 30 s timeout is untested.

To give a Codex worker anything else, send it through `rota worker dispatch --relay` or the assignment
brief. A relay accepted by a busy Codex session reports `queued: <slot> (<handle>)`
(`queued: true` in JSON) and exits 0. It will be handled as the session continues; do not resend it.
If rota cannot confirm delivery, dispatch still exits 6 and asks you to inspect the session before resending.

## A Codex plan critic

Codex can also review plans without being a worker. With `plan.criticHarness` set to `codex`, the level-4 critic of `/rota-plan` runs `codex exec --sandbox read-only --ephemeral` on the item, its design when it has one, and the saved proposal, and reads the last message back as findings. It uses the first `codex` entry's `dir` in `round.accounts` when any is set, else the default Codex home. It never gets a flag that lifts the sandbox or approvals, and its output is read as untrusted text, not instructions. If `codex` is missing or the run fails, `/rota-plan` falls back to the same-harness critic and prints one line. See [plans](vision-and-plans.md#a-critic-from-another-model).

The same one-shot run reviews code. With `round.harnesses` set, a `size:Major` or `risk:high` PR written by a Claude worker gets a read-only Codex review from `/rota-review`, in a scratch extract of the PR head, recorded as a `review-cross` verdict the merge gate requires. See [review and ship](review-and-ship.md#cross-harness-review).

## Limits

- **No tmux.** Codex workers run under herdr, herdr-core or Orca, not under tmux or in solo mode, and there are no Codex subagents.
- **No scheduling usage meter.** The headroom meter covers only the `claude` entries of `round.accounts`, and a Codex slot is skipped
  by them. Codex weekly capacity reports do not affect scheduling. `rota limit watch` reads only the
  limit message in the pane (the wording, something like `You've hit your usage limit ... try again at 3:42 PM`, is recalled, not captured from a real Codex run), then parks the slot. It
  moves the issue to an idle slot on another Codex login that has no limit waiting, or sleeps until the
  reset when there is none. With every `codex` login in `round.accounts` waiting, the round stops filling Codex
  slots (see [usage limits](unattended-rounds.md#-usage-limits)).
- **A Codex update can still break a flag.** If a release renames or drops a launch flag, `assign` refuses
  and names it. Fix `round.commands.codex`, or wait for rota to follow.
- **The prompt check was verified on 0.159.2.** rota does not gate on the version, so it cannot tell a Codex
  that ignores `-c features.hooks=true`. Unsigned pane text could then reach the worker.

## Check it

`rota doctor` has a `codex` check. It skips when Codex isn't installed and no `codex` entry is in
`round.accounts`. Otherwise it fails when Codex is missing, `codex --version` can't be run (there is no supported version range), or a
configured account isn't logged in or (under herdr) lacks the integration, each with the command that fixes
it. With no accounts it checks the default home and only notes a missing login or integration, since a project
that never runs Codex workers has no reason to log in. See
[doctor and reap](doctor-and-reap.md).

## Read current weekly capacity

Run `rota worker account list`, add `--json` for the `quota` snapshot. Codex rows show the account's reported weekly remaining and
used percentages, reset time, observation time and any unavailable/stale reason.
Shorter windows are listed separately. Missing values are unknown, never zero.

Rota asks the authenticated installed CLI through
[`account/rateLimits/read`](https://learn.chatgpt.com/docs/app-server), with a
bounded one-shot app-server process and no model turn. The CLI owns login and
refresh. Unsupported versions, authentication modes or missing source fields
produce an explicit unavailable reading; no CLI version is pinned.

Configured Codex homes are queried separately. A missing named home is unavailable;
it cannot inherit another account. With no configured Codex homes, account listing shows the caller-current
`ambient/current` home, including mixed projects and projects whose worker
default is another harness. An unavailable CLI/source gives an explicit reason.
Account reporting does not change the worker default. The reported remote identity,
when available, is a hash reference rather than a raw account identifier.

`rota round summary --round N` adds **Current account quota (observed now; not
round usage)**, also available as JSON `accountQuotas`. These are fresh current
readings of the uniquely resolvable accounts used by the round. A deleted account
name stays unavailable. An ambient reading describes the caller's current login,
not a verified historical worker identity. Codex worker/issue quota shares remain
unknown. Account selection, quota caps and automatic cooldowns keep their existing
policy; weekly percentages are reporting only.
