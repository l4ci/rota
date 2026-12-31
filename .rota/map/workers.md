---
subsystem: workers
summary: worker slots, registry, gate/train/done verbs, agent harness adapters and quota reporters, subagent definitions, keepalive supervisor, usage limits
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose
Standing worker slots (registry, worktrees, accounts, dispatch, merge gate and train, done), the harness seam to Claude/Codex/OpenCode, generated subagent definitions, the keepalive supervisor of the orchestrator, and the usage-limit watcher.
Depends on: terminal-hosts (host, layout), round-orchestration (roundcfg, roundlease, ledger), hooks-guard (none: keepalive and `hook` share `keepstate` instead), gate-landing (gate, land, landfreeze, overlap), review-verdicts (verdict, proof, flakeledger, testledger), plus config, tracker, git, proc, rotatree/rotastate, fsio, jsonx, stamp, hostenv (foundations), skills, usagelimit. `harness` also imports tracker-issues (`connections`, `labels`) and backlog-items (`blockedby`).

## Entry points
- internal/cli/worker.go:69 — `workerCommands`: the `rota worker` verb tree (pool, adopt, dispatch, inbox, reply, send, poll, session, done, gate, train, account, ...)
- internal/worker/registry.go:26 — Registry: .rota/workers.json model; `LoadRegistry` :41, `LoadRegistryTolerant` :60, `SlotHolding` :606; `Slot.ProjectDir` (slot.go) is where a session and its commands run, `Worktree` is the git top
- internal/worker/done_after.go:16 — `doneAfter`: the one rule for "a `worker done` landed after a relay or delivery went out" (event seq when the marker has one, else a strictly later stamp)
- internal/worker/verifyplan.go:16 — `tierPlan`/`planTier` (:58): the one owner of which commands verify a landing (reduced list, freeze override, CI case, GATE-TIER note); the gate and the train both hand their classified tier here (#5150)
- internal/worker/train_verify.go:16 — `verifyRun`: the train's verify policy (verdict cache `cached` :62, `blame` :110, `forgive` :120, `bisect` :132; train_timeout.go: `slowTimeout` and `trainTierMedians` tell a slow-machine timeout from a regression), built in train.go (#3976)
- internal/harness/quota.go:15 — `QuotaReporter`: optional per-kind account-capacity facet, `LookupQuotaReporter` at :21; Claude reads the account's own credentials (claude_quota.go, claude_credentials.go `Credentials` :26), Codex through its CLI (codex_quota.go); the scheduling side is `worker.Quotas` in internal/worker/quota.go and `worker.QuotaMeter` in account_pool.go; `Quotas` lists accounts through `enumerateAccounts` (account_enumeration.go)
- internal/harness/harness.go:513 — `OrchestratorAccounts`: the Accounts capability of the default orchestrator harness, read by orchestrate, keepalive and `rota doctor` (#3978)
- internal/worker/listsection.go:9 — `ListSection[T]`: typed Read/Write/Update of one list section of the registry
- internal/worker/pool.go:66 — Env.PoolInit: create slot worktrees and register them
- internal/worker/train.go:86 — Env.Train: verify several PRs together, then land
- internal/worker/done.go:101 — Done: refuse without a test.fast (or targeted) proof row at HEAD
- internal/harness/harness.go:313 — HostTraits (what the round's host offers a harness); concern interfaces from :371 Launcher; :549 Orchestrator interface
- internal/worker/basecheck.go:271 — `Env.BaseCheck`: test.full on a pinned base (`VerifyBase` :240 for `rota round verify-base`; `checkDueBase` :388 runs it from gate and train after `test.baseEvery` small landings); a red run is diagnosed in basecheck_bisect.go
- internal/worker/question.go:37 — `TakeQuestion`: a worker's typed question is read from the registry once, apart from pane rows; it stands until answered or a pane proves a later turn
- internal/keepalive/keepalive.go:228 — Run: supervise the orchestrator child
- internal/limits/watcher.go:147 — New: watcher behind `rota limit watch` (reads the registry strictly: an unreadable one is empty for that pass and warned once; a resume prompt already typed is not typed again)

## Key files / dirs
- internal/worker/ — 107 non-test files (about 26000 lines): registry, pool, dispatch, account* (account_enumeration.go, account_pool.go), gate* (gate.go plus gate_run, gate_running, gate_verify, gate_merge, gate_freshness, gate_records, gate_resolve, gate_bookkeeping, gate_closing, gate_integration, gate_milestone, gate_reports, gate_stack, gate_subchecks), postgate.go (`Env.Landing`: adapts round execution to the `postgate` ports), train* (train.go, train_verify.go, verifyplan.go, narrow.go: per-runner retry of only the failing tests, `test.rerunTests.*`; train_cancel.go, train_classify.go, traincache.go, train_integration.go), done and done_after, freeze.go (`automaticFreezeTransition` is the one rule for lifting a freeze or override), ledger_waits.go (bounce, hold and landing facts for the ledger), scratch.go (which assignment owns a scratch dir), pane_hints.go (cheap negative filter before pane matching), wait and poll, review loop (reviewloop, reviewdepth, reviewinputs, review_result, crossreviewer), session, pane, isolate, land lock, verify tiers (verifytier.go: `foldEvidence`/`cleanFullRun` build the shared `landing.Evidence`; verifyplan.go), inbox, adopt, bestof, park, reset (`reset.go`: when a slot is re-pointed at a milestone branch, unmerged commits are filtered with `git cherry` against the slot's home base, so commits already on the project base do not count); the verdict-meaning table lives in `landing`
- internal/harness/ — adapters claude.go, codex.go, opencode.go (+ opencode_guard.js), promptsig.go (signed prompts), launch.go (shared launch-command and flag-refusal helpers for the adapters) and account_env.go (`accountEnv`, `PickHomeAccount`), readiness.go (a shared `herdrIntegration` probe for the Codex and OpenCode adapters), tiers.go, relay.go, panerules.go (`PaneRules`), author.go (`AuthorSources`), config.go (typed per-adapter `Config`), input_syntax.go (`InputSyntax`), session.go (`IsSessionProcess`: a worker session by command and executable identity, never open-file paths), quota.go (`QuotaReporter`)/claude_quota.go/claude_credentials.go/codex_quota.go, usage.go, login.go, roundread.go, startup_dialog.go, core_reporting.go and core_shell_environment.go (host-core launch/shell identity)
- internal/agents/ — renders .claude/agents/rota-<role>.md and .codex/agents/*.toml (`renderInstructions` agents.go:116; entry points `CompareWithPrompts` :243, `WriteWithPrompts` :274); CLI internal/cli/agents.go:15
- internal/keepalive/ — keepalive.go (supervisor), settings.go, usage.go; the state file, handoff stat and usage handoff marker it shares with the Stop hook live in `internal/keepstate`; CLI internal/cli/keepalive.go:36
- internal/keepstate/ — state.go (`StatePath`, `ReadState`, `WriteState` through `pidlive.Marker`; `State.OwnerPID`), records.go (handoff and usage records), hold.go (`SupervisedHold`: returns a parse error with supervised false; each caller names its policy); imports fsio, pidlive, rotastate, roundlease, stamp, so `hook` and `keepalive` read each other's state without a cycle
- internal/limits/ — limit parse, cooling, account pick, feed from pane output; `limits` list in workers.json; CLI internal/cli/limit.go:35
- internal/usagelimit/ — account.go (`SelectAccount`, `SameConfigDirIn`, `ExpandConfigDirIn`), windows.go (`DecodeWindows`: the session state `rateLimits` blob as `five_hour`/`seven_day` windows), pane.go (`LimitRegex`, `RulesFor`, `Detect`, `DetectPane`, `RelayMask`, `MayHaveRelay`): the pane-text rules for a usage window and the account choice over the meters; a leaf below both `worker` and `limits` (imports config, harness, pystr; used by round, orchestrate and doctor as well)
- internal/cli/hook_identity.go — `hookIdentify`: who a hook call belongs to (roundlease holder vs slot)

## Stack
Go; Claude Code, Codex and OpenCode CLIs behind the harness concern interfaces (harness.go:59 `Kinds()`, :35 `Default` = Claude); accounts via CLAUDE_CONFIG_DIR / CODEX_HOME / OPENCODE_CONFIG_DIR. Slot worktrees live under `rotatree.WorktreeRoot` (`.worktrees`).

## Conventions specific here
- Invariants: callers pick a harness adapter once and never branch on a kind string; agents never overwrites a same-named file lacking the generated header; registry files stay byte-identical to the old helper output; keepalive holds the round lease for its whole life and injects spawn/clock/signals; limits transitions are written under the registry lock.
- Harness reads host facts only through `harness.HostTraits`, never a host kind.
- Invariants: `trainRun` carries the invocation context (`t.ctx`): train git reads, ancestry checks, merges, planning, diagnosis and integration assembly run on it; recovery, scratch cleanup and a member landing already started keep explicit `context.WithoutCancel` shields (train.go, `Env.Train` :86). Footprints come from `git.DiffFiles` (`trainFootprints`) as in the gate.
- A slot's event and relay numbering reset together through `assignmentSessionKeys`; a relay takes its number with `nextRelaySeq` inside one registry update.
- Branch-keyed PR lookups (`poll.go`, `reviewinputs.go`, `gate_resolve.go`, `done.go`) go through `tracker.BranchPR(s)`, which ignores fork PRs; the gate adopts only same-repository PRs.
- Registry writers use .lock sidecars via `Update`/`UpdateChanged`; tolerant readers (LoadRegistryTolerant) for views; list sections go through `worker.ListSection`.
- Hosts and forge are reached through injected Deps; tests use fakes (internal/worker/testdata, internal/harness/testdata).

## Test commands
- go test ./internal/worker/... ./internal/harness/... ./internal/agents/... ./internal/keepalive/... ./internal/keepstate/... ./internal/limits/... ./internal/usagelimit/...
- go test ./internal/cli/ -run 'Worker|Keepalive|Limit|Agents'
- bash test/sections/ files 49_worker_dispatch.sh, 91_keepalive.sh, 92_limits.sh, 93_codex_workers.sh, 152_opencode_workers.sh, 111_worker_train.sh (smoke only at integration boundaries)

## Concerns
- The citable relay set for gate and done is built once, `citableRelays` (internal/worker/citable.go:23).
- internal/worker is the largest package (107 non-test files) and mixes registry, gate, train and review concerns; some comments (reset.go, slot.go) still refer to the old shell helpers.
- worker imports about 49 internal packages, including roundcfg, roundlease, ledger and landfreeze, so it sits above the round layer it is also used by.
- limits imports ledger, host and worker (and `usagelimit` for the shared rules): cross-subsystem coupling; keepalive no longer imports hook.
