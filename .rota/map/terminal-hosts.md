---
subsystem: terminal-hosts
summary: terminal host abstraction (herdr, herdr-core, tmux, Orca) that runs worker sessions, and the herdr pane layout (split/tabs)
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose
Drives the terminal host that runs worker sessions (tmux windows, herdr tabs, herdr-core terminals, Orca terminals) behind one Host interface, and rearranges a round's herdr panes between one grid and one tab per worker.
Depends on: cfgdir, fsio, git, harness, pidlive, proc, shlex, strutil (host); repos (layout). Used by workers and round-orchestration.

## Entry points
- internal/host/host.go:424 — Host interface; :470 New(kind, Deps) builds the backend
- internal/host/host.go:320 — Capabilities (what a backend can do); `CapabilitiesForKind` :381
- internal/host/policy.go:262 — `kindPolicy`: per-kind overlay of Capabilities fields (InSessionRule, LaunchKindBound, Harness, Server, Attach, Diagnose, ...) from the `kindSpecs` table (:70, built in `init` :75); `PaneKinds` at :73 lists the pane kinds in resolution order
- internal/host/resolve.go:30 — Resolve: pick the host kind; :79 ResolveLaunch
- internal/host/herdr.go:31 — herdr backend; tmux.go:29 `tmux`; orca.go:19 `orca`; core.go:24 herdr-core (`coreHost`)
- internal/host/layout.go:26 — Layouter interface (pane moves)
- internal/host/events.go:31 — Watcher interface (output events)
- internal/layout/layout.go:459 — Arrange; :225 ToSplit and :344 ToTabs
- internal/cli/layout.go:25 — `rota layout [split|tabs]` (bare `rota layout` reads the registry tolerantly via `LoadRegistryTolerant`; a mode loads it strictly)

## Key files / dirs
- internal/host/ — 41 non-test files: host.go (interface, Kind, Deps, Capabilities), policy.go, resolve.go (Resolve, Solo), herdr.go + herdr_kill/send/status.go (kill leaves a tab open when it is shared or runs a foreign program), tmux.go (a handle is the window, but reads and sends target the agent's pane (`agentPane`, window option `@rota_pane`), not the active one; `SubmitPending` and `submitTyped` share one pickup-confirming submit for a fresh paste and a pending resend; `ReadPane` uses `capture-pane -pJ`, with `-S -` scrollback when lines > 0; boot wait answers startup dialogs with `DialogKeys`, up to `maxBootDialogs`; a stuck pane returns a `*DialogError`; sessions and windows are targeted by exact name; kill refusals name TMUX_TMPDIR and a missing socket), orca.go + orca_handle/kill/send.go (its `readPane` trims through the shared `paneTail`), core.go + core_*.go (herdr-core transport: input, observe, pending, pids, spawn, watch; `spawnSpace` in core_spawn.go picks the herdr space for a Core caller that has none), bootready.go, panelist.go, tabs.go, panes.go, pane_read.go (`PaneRead`: `ReadPane` result with row count, wrap guarantee and history support; `paneTail`, `paneRead`, `coreUnwrap`), snapshot.go, open.go, label.go, draft.go (dialog/draft; draft.go:296 applies `isStartupNotice`), events.go, stream.go, layout.go, address.go, match.go (`MatchAgent`, `AgentRecognizer`), status.go (`AgentStatus`), filesystem.go (`FileSystem.Glob(dir, pattern)` over `fsio.GlobDir`), pickup.go, sendclass.go (pre-input Orca/Core failures classed as not submitted; post-close query failures as unverified), process_evidence.go (process identity: PID plus start time, fail-closed while alive) and process_evidence_store.go (`evidenceStore`: the one locked, enveloped on-disk store the herdr-core `core_pids.go` and Orca `orca_kill.go` backends share), delivery_evidence.go (`relayDeliveryEvidence`: relay-echo matching), dialog.go (`DialogKeys`: startup-dialog grammar; `isStartupNotice` :260: a known one-time banner with an empty prompt is not a dialog; the Core send path reaches it through draft.go)
- internal/layout/ — grid for a wide terminal: left column 40% for the orchestrator (see package comment); state via layout.State

## Stack
Go; shells out to herdr, tmux, Orca binaries only through Deps.Run (`Deps.Run` at host.go:91, default `proc.Run`); herdr-core is a separate socket transport (dials the inherited endpoint, never starts a server). Kinds (host.go:39): herdr, herdr-core, tmux, orca; `Solo` (host.go:31) is a round-level value with no pane and no Host.

## Conventions specific here
- Invariants: SAFETY: closing a herdr tab, tmux window or Orca terminal kills live agents; nothing execs a binary directly, every command goes through Deps.Run, which tests replace with a fake; layout only moves panes (no restarts, nothing typed).
- Callers read `Capabilities` (host.go:320; `CapabilitiesOf` at :397) and never compare a Kind; a new host edits policy.go and its adapter only.
- A herdr-core context (HC_TERMINAL_ID/HC_TERMINAL_SOCKET) wins in Resolve/ResolveLaunch; an explicit conflicting round.dispatch is refused.
- Orca is opt-in; it opens terminals only at a worktree top (`SpawnOpts.Worktree`) and runs the launch in `Cwd`.
- `Capabilities.ParallelPoll` (tmux, herdr, default runner only; `TestParallelPoll`) allows concurrent reads of distinct handles.
- Agent matching is host-owned: `Capabilities.MatchAgent` (match.go:19) finds a slot's agent by the host's own recognition (`AgentRecognizer`; only herdr has it: its agent name derives from slot and handle and survives a pane move) and else by tab; callers such as `round.matchAgent` fall back to the worktree only after it. A moved pane is reported as `movedTo`.
- `AgentStatus` (status.go) is the typed native agent state with separate failure evidence (`StatusGone`, `StatusUnverifiable` plus a `Reason`); its zero value means no native status.
- Startup-dialog answering is one policy in dialog.go (`maxBootDialogs` = 3, a new dialog past it is exhausted), shared by herdr and tmux; a known startup notice (`isStartupNotice`) is not a dialog, so dispatch tolerates it only with an empty prompt line.
- Which env vars mark a host session is `hostenv` (foundations); `host` does not read them itself.
- Fixtures live in internal/host/testdata (captured pane text per Claude Code version).

## Test commands
- go test ./internal/host/... ./internal/layout/...
- go test ./internal/cli/ -run 'Layout|HostResolve'
- bash test/sections/51_herdr_dispatch.sh, 113_tmux_boot_detect.sh, 93_codex_workers.sh, 100_continuous_round.sh touch hosts (smoke only at integration boundaries)

## Concerns
- host is about 8360 non-test lines (tmux.go 521); core.go (1083) is the biggest backend, herdr.go (380, plus herdr_kill/send/status.go) and orca.go (414, plus orca_*.go) are split by concern; hand-parsed dialog keys (`DialogKeys`, dialog.go:148, `DialogError` :294) depend on harness prompt text.
- host imports harness, and harness reads host facts through HostTraits: the seam is a copy of facts, not a shared type.
