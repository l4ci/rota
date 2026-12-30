# herdr worker dispatch

What herdr changes versus tmux, for `/rota-orchestrate` rounds. Each worker is its own harness session (Claude Code or Codex) in its own `git worktree`, as under tmux; the difference is where the session lives: a **herdr tab** in the orchestrator's own workspace instead of a tmux window. herdr recognises the agent in each tab and reports its state natively, which removes most of the guesswork tmux needs.

Everything about the *workers* rather than the *host* lives in [`worker-contract.md`](worker-contract.md) (standing contract and [provenance](worker-contract.md#provenance)) and [`tmux-dispatch.md`](tmux-dispatch.md): [polling](tmux-dispatch.md#polling), [escalating and relaying](tmux-dispatch.md#escalating-and-relaying), [the merge gate](tmux-dispatch.md#the-merge-gate), [permissions](tmux-dispatch.md#permissions) and [accounts](tmux-dispatch.md#accounts). This file does not repeat them; `/rota-orchestrate` cites all three directly.

Verbs: the same four (`rota worker pool`, `rota worker dispatch`, `rota worker poll`, `rota worker gate`) plus `rota worker session`. `rota` picks the host (herdr or tmux) from `round.dispatch` and the surrounding environment.

## Being inside herdr is a precondition

The orchestrator must run in a herdr-managed pane. herdr injects `HERDR_ENV=1` and `HERDR_WORKSPACE_ID` into every pane it manages, and worker tabs open in that workspace, next to the orchestrator, where a human already is.

```bash
rota worker session check     # exit 0 inside herdr, exit 1 outside
```

**Outside herdr there is no handoff.** Under tmux, `ensure` creates a session and moves the cycle into it. Under herdr it refuses with exit 4 and tells the user to start the harness from a herdr pane. Outside herdr there is no workspace to open an operator tab in, and driving a herdr server from outside a managed pane is what herdr's own guide forbids: commands then land wherever a human happens to have focus.

## Slots are tabs

| | tmux | herdr |
|---|---|---|
| Session per slot | window `<session>:<slot>` | tab in the current workspace, labelled `<slot>` |
| `slot.handle` | `rota:w1`, stable | tab id `w1:t7`, **new on every dispatch** |
| Agent name | n/a | `rota-<slot>-<tab id>` (e.g. `rota-w1-w1-t7`); `rota-<slot>-<hash>` when that is not a valid herdr name |
| Worktree | `.worktrees/wN` | same: adopted with `tab create --cwd` |
| Account | `CLAUDE_CONFIG_DIR=… claude` typed into the shell | `tab create --env CLAUDE_CONFIG_DIR=…` |

Slots keep rota-managed worktrees from `rota worker pool`. herdr's own `worktree create` is not used for slots (rounds provision with `--path .worktrees/<agent>`, the same root), so the pool, the gate and the account verbs work the same on both hosts.

`herdr tab list` and `agent list` show every workspace in one flat list, so another repo's round can show same-named tabs beside yours. rota resolves a slot by the tab id stored in `workers.json`, so there is no cross-talk; close only a tab whose id matches the registry.

Agent names are unique per herdr **server**, not per workspace, so a bare `w1` would collide with another repo's pool. Tab ids are never reused, which makes `rota-<slot>-<tab id>` unique. herdr 0.9.3 accepts only `[a-z][a-z0-9_-]{0,31}`, and workspace ids are mixed case (`w1W`), so when `rota-<slot>-<tab id>` is not a valid name rota uses `rota-<slot>-<hash>`: the slot lowercased (other characters become `-`, cut to 18) and the first 8 hex of the tab id's SHA-1. `herdr agent list` shows the name of each slot's agent.

## Dispatch

`rota worker dispatch <wN> --body-file <path> --task <id>`:

1. Closes the slot's previous tab (`/exit`, then `tab close`); a tab that also holds other panes, or only someone else's running program, stays open. A fresh session per task is still the only trustworthy reset.
2. `herdr tab create --workspace $HERDR_WORKSPACE_ID --cwd <worktree> --label <slot> --no-focus --env ROTA_SLOT=<slot> --env ROTA_PORT_BASE=<n> --env ROTA_PORT_BLOCK=<w> --env ROTA_DB_SUFFIX=_<slot> [--env …]` (`--env <KEY=VALUE>`, repeatable), reading `.result.tab.tab_id` and `.result.root_pane.pane_id`.
3. `herdr agent start <name> --kind claude --pane <pane> -- <worker args>`. A just-created tab's shell may not be ready, and `agent start` then answers `agent_pane_busy`: the verb retries about twice a second, within the boot timeout, in the same tab, and only then closes it and fails. herdr runs `claude` itself, so `round.commands.claude` must launch `claude`: leading `KEY=VALUE` assignments become `--env` on the tab and everything after the binary is passed through. A command that runs a wrapper instead fails with exit 5.
4. Startup dialogs. `agent start` returns `agent_not_ready` when the session opens on a dialog: the folder-trust prompt on a fresh worktree, or the Bypass Permissions warning on a config dir that has not accepted it. The two put their accepting option in different places, and a fixed `down enter` picks **No, exit** on the trust prompt. The verb reads the pane, finds the accepting option and the cursor, and sends the keys between them. An unrecognised dialog is refused (exit 5) rather than answered. At most three dialogs are answered (theme picker, trust, bypass), and a pane unchanged since the last answer is waited on, not answered again. Setting `skipDangerousModePermissionPrompt: true` per account still avoids the second dialog entirely.
5. `herdr agent prompt <name> <brief> --wait --until working --until blocked --timeout 60000`. This returns once the worker has **started**, not when it has finished. Plain `--wait` would hold until the whole task settled.
6. Records `handle`, `task` and `state: busy` in `.rota/workers.json`.

`--relay` skips steps 1 to 4 and prompts the running session. The worker asked the question, so the answer has to reach the session that asked it.

| Exit | Meaning |
|---|---|
| 0 | pickup confirmed (working or blocked observed) |
| 3 | pool, slot, worktree or body file missing, or `--relay` found no running session |
| 4 | the reset guard found the slot holding work, or `round.commands.claude` carries a resume flag |
| 5 | host failure, including outside herdr, a wrapper command and an unrecognised startup dialog; also `agent_blocked`: a dialog was already up, nothing was sent; also a human draft on the prompt line (dispatch waited about 4s, then refused, nothing was typed: resend once the draft is submitted or cleared) |
| 6 | `agent_prompt_stalled` or timeout: no activity after the prompt. Dispatch already pressed Enter up to 3 times if the brief was visible on the prompt line. A `--relay` resend then submits that pending text instead of typing it again (the slot is marked `unsent` in `workers.json`); a task dispatch starts a fresh session. Read the tab (`herdr agent read <name>`) before resending: a stall does not prove the text was lost (a busy Codex worker often holds the relay queued behind its current turn), and a duplicate brief costs a worker its context |

## Linked workspaces per slot

`round.herdrGroupSlots` (default `true`) makes dispatch open each slot as a workspace linked to the orchestrator's, so herdr groups the slots under their project (`is_linked_worktree: true`, shared `repo_key`). Set it `false` to keep each slot as a tab in the orchestrator's workspace. Design and checks: `.rota/spikes/herdr-worktree-grouping.md`.

`Spawn` with the key on:

1. `herdr worktree open --workspace $HERDR_WORKSPACE_ID --path <absolute slot path> --label <slot> --no-focus`. The path must be absolute (a relative one fails with `worktree_not_found`). `worktree open` has no `--env` and is idempotent (`already_open`).
2. `herdr tab create --workspace <opened id> --cwd <worktree> --label <slot> --no-focus --env …`, exactly as in the tab path, so `ROTA_SLOT`, `ROTA_PORT_*`, `ROTA_DB_SUFFIX` and the account env reach the pane.
3. `herdr tab close <root tab>`: the plain shell tab the open created. Skipped when the open reports `already_open`, since that tab is not rota's.
4. `herdr agent start` in the tab's pane, as before.

The handle is still the tab id (`w2N:t2`). Agent names, `agent get/read/prompt`, `pane report-metadata` and `pane list` address the server, not a workspace, so `round watch`, `round wait`, relays, `worker poll` and the doctor/reap `tab` check need no change.

**Closing the last tab closes the workspace** (AC-1, checked on herdr 0.9.5 with a throwaway repo): after the open's root tab is gone, `tab close` on the slot's only tab removes the linked workspace with it; it does not leave an empty one. So park and reclaim already clean up: `Kill` closes the tab, and the next task dispatch calls `worktree open` again, which makes a fresh workspace (new id, `already_open: false`). Dispatch records the opened workspace id on the slot (`workspaceId` in `.rota/workers.json`). After killing a slot's session, dispatch and reclaim close that recorded workspace by id (`workspace close <id>`, never `--group`) if it is left with no tab, then clear the field. A slot with no recorded id (a tab from the default path) closes nothing, and the orchestrator's own workspace is refused. A failed `tab create` or root-tab close closes the workspace this call opened, and a close that fails is reported on stderr with the workspace id.

**Layout switching keeps the grouping** (#918). `rota layout split` moves each slot's pane into the orchestrator's tab, and herdr closes a linked workspace with its last tab, so the slots leave their workspaces until `rota layout tabs`; `split` says so in one line and clears each `workspaceId` it closed. `rota layout tabs` puts each pane back: per slot, `herdr worktree open --workspace <primary> --path <absolute slot path> --label <slot> --no-focus` (reuses the workspace if it is still open), `herdr pane move <pane> --new-tab --workspace <opened id> --label <slot> --no-focus`, then `herdr tab close <root tab>` for the shell tab the open made (skipped on `already_open`), and `workspaceId` is recorded again. Without this, `pane move --new-tab` lands in the pane's current workspace, the orchestrator's. A dispatch that finds a recorded `workspaceId` herdr no longer knows closes nothing and says nothing. With the key `false`, layout behaves as before.

What stays in the orchestrator's workspace: the operator tab (`OpenTab`) and the `round` status token (`LabelWorkspace`). Slot workspaces carry neither; pane titles are set per pane and follow the slot.

Rules this adds:

- **Never `herdr workspace close --group`** on the orchestrator's workspace: it closes every slot workspace with it. Closing it without `--group` is refused (`workspace_group_close_required`) while slots are open.
- **Never `herdr worktree remove`**: it runs `git worktree remove`. rota owns worktree lifecycle through git.

## Polling

`rota worker poll` reads herdr's native agent state, then runs the tmux text classifier on the pane (mapping and registry writes: `docs/contributing/contract/workers.md` and `rounds.md`, A7 and C1/C2). Sentinels, `Retrying in` and `limited` outrank the native state. A worker whose `completion_seq` passed the `state_change_seq` dispatch recorded is read once, without the two-capture movement check (#511). What to do with `unknown` is in `rota-orchestrate/SKILL.md` section 4; it is never done. A host query that fails for any reason but herdr's `agent_not_found` (no server, a stale tab handle, an unreadable pane) reads `unverifiable` with the reason in its evidence, never `dead`: contact loss is not process death. A slot that newly turns `blocked` or `needs-permission` raises a herdr notification, once per transition. An `unknown` row carries a short `herdr agent explain` excerpt in its evidence. A notification herdr does not show (`rate_limited`, `no_foreground_client`, `busy`) is reported once on stderr, naming the slot and the reason: the alert never reached a human, so read the pane yourself.

## Worker contract additions

Append to the [standing contract](worker-contract.md#the-standing-contract) under herdr:

```
- You are in a herdr tab. Never `herdr agent rename` yourself, never close a
  tab you did not create, and never run `herdr server stop`: it takes down
  every sibling's session with yours.
```

## Rules herdr adds

- **`focused: true` is not a person typing.** herdr keeps it true on a selected idle tab, so do not hold a relay or re-dispatch for it. `rota worker dispatch` refuses a human draft on the prompt line (`ErrDraftOnPrompt`) and an open dialog (`ErrDialogOpen`) itself; read the pane (`herdr agent read`) only when it refuses.
- **Install the herdr Claude integration once per config dir** (`herdr integration`) when provisioning an account for herdr slots.
