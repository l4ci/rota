---
subsystem: round-orchestration
summary: orchestrator side of a parallel round: lease, drift report, assign, autopilot tick, watch, escalation, ledger, receipts, launcher
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose
Rebuilds a round's state from disk and the outside world, assigns issues to slots, runs the autopilot pass and its background landing, wakes the orchestrator on changes, asks the human questions, records events, and launches the orchestrator session.
Depends on: workers (worker, harness, limits), terminal-hosts (host, layout), hooks-guard (none; `hook` imports no round code, `roundhook` imports round-orchestration packages), plus tracker, config, rotastate/rotatree, fsio, jsonx, landing (roundtick also imports gate and postgate), landfreeze, verdict, knowledge, mapqa, milestone, bugreport, skills, escalation, overlap, backlog, marker, stamp, usagelimit.

## Entry points
- internal/cli/round.go:6 — `rota round` verb tree (verify-base, freeze, wait, watch, start, assign, tick, status, reconcile, wind-down, ...)
- internal/round/start.go:49 — Env.Start: take the lease, provision roster, list candidates
- internal/round/assign.go:341 — Env.Assign: readiness check and hand an item to a slot
- internal/round/round.go:520 — `Env.Status`: the full drift report over registry, worktrees, host, forge
- internal/round/winddown.go:104 — Env.WindDown: end the round, verify (reuses a clean recorded verification of the base through `worker.MatchVerifiedBase` (internal/worker/verifiedbase.go:105) unless `Reverify`), waits for a background landing first, report slot outcomes; with `BoardErr` set it refuses while a slot holds a claim
- internal/roundtick/tick.go:383 — Run: one tick (reconcile, merge behind gate, review, assign); `RunPass` at internal/roundtick/pass.go:34 loads state, builds the world, runs Run and saves (observe mode saves nothing); `StopVerifyFailed` at internal/roundtick/stop.go:18
- internal/roundwatch/roundwatch.go:209 — Run: background watcher behind `rota round watch`
- internal/roundtick/landing.go:272 — RunLanding: the owner process of a background landing (`rota __landing <id>`, internal/cli/round_landing.go)
- internal/escalation/escalation.go:200 — Send: question to the human on an issue/PR thread
- internal/orchestrate/orchestrate.go:96 — Env.Resolve: plan for the orchestrator launch (`rota orchestrate`)

## Key files / dirs
- internal/round/ — about 60: reconcile, readiness.go (`AssessScoped` is the one readiness check: acceptance from the settled brief, footprint and declared-scope overlap; an item that cannot be read fails it instead of being assessed from empty text), scope.go (`ItemScopeSource`: `## Touches`, else Subsystem, else inferred scope comment), gate_standing.go (`StandingOf`: a slot's last gate verdict against its PR head), giveback (release a slot and return its claim; `endHold` is the one way a slot's or queued PR's hold ends, internal/round/giveback.go:17/:96/:367), assign (assign_phases.go: `planAssign`'s phases, each making its own refusals on plain inputs; `startPoint`, `absentRefusal` for items the worker's base lacks; `clearNeedsHumanStep` takes the needs-human label under `--accept-needs-human`; `openPRClaims` returns the open PR a redo takes over),  holds and openpr (label and deferred-PR holds, read by candidates and assign; an unreadable item body is held, not treated as free of the hold), start, winddown, lease mark_merged_done, pick/bestof, slots, needs_you, queue, support (`round support offer --withdraw` releases the support claim), saga, quota, accept/adopt, claims, orphan (`assignOrphan`: an open round PR whose slot or claim is gone is adopted, its leftover claims released), retarget, switch (`rota round switch`: checkpoint a slot and move it to another account or harness), assign_phases, status_findings, warm (`warmComments` only fills the read cache; pass just items the verb goes on to read), receiver (`Env.Receives`/`receiverCheck`: why `Transfer` would refuse a slot as receiver; callers picking a receiver try the next slot on an error)
- internal/roundcfg/ — round.* config keys (roundcfg.go:61 Settings, :203 FromConfig; name and roster checks go through `config.CheckName` and `config.ParseRoundRoster`), support_fence.go (FenceClass, MayRun, SupportMachine), train.go (merge-train ordering; `TrainFill.Decide` is the one due-and-trim answer for tick, nudge and status, with `HoldEnds`)
- internal/roundlease/ — per-repo orchestrator lease keyed on the git common dir (lease.go `Env.Acquire` :207, `Env.Read` :162, `Env.ClearStale` :258; marker.go `Armed` :38, the `round watch` marker file)
- internal/roundtick/ — autopilot pass; state.go persists per-round tick state incl. Stopped/StoppedReason (`SetStop` :112: one setter for stop and resume, reason empty on resume); pass.go (`Pass`, `RunPass`), holds.go, refusal.go (`refusalScope`: what an assign refusal means for the rest of the tick), landing.go (background landing: the tick stores the plan in round-landing.json, the owner runs it, a later tick reports it once; while it runs, ticks only report and relay), review.go (a failed facts read or mint is reported, a PR whose readiness inputs cannot be read is held as review-unconfirmed rather than awaiting-review), followup.go (`startFollowUp`: cap, receiver, proposal and transfer rules shared by follow-up kinds), targets.go (`LandingBase` and `BaseMoved`, shared with the train nudge), stop.go (`StopVerifyFailed`), observe.go, world_observe.go (read-only world for observation), readiness.go, adapt.go, wire.go, ahead.go (`assignAhead`: hands a done slot's next ready candidate to it before the merge lands its PR, and swaps the slot target for the queued PR ref)
- internal/roundwatch/ — watcher, autopilot.go, maintainer snapshot, seen.go; the watch marker and `Armed` now live in `internal/roundlease/marker.go` (so hooks read them without importing the watcher), and the Stop/prompt-hook digest that reads it is `internal/roundhook`; a landing outlives a returning watch, only interrupt or stop ends both; support, review and worker questions compare with what an earlier watch returned, not the first poll
- internal/roundhook/ — `roundhook.go`: the orchestrator-facing one-line digest, exit digest and Stop block (`Prompt`, `ExitDigest`, `StopBlock`; one watch rule, `watchWanted`) that `rota hook` prints; reads the registry and `roundlease.Armed` only (also listed in hooks-guard); a slot with a standing question counts as blocked even with a merged PR
- internal/orchestrate/ — orchestrator launcher; does not run round start or doctor
- internal/escalation/ — escalate send|check, answer parsing, options, delivery; record in workers.json `escalations`
- internal/ledger/ — append-only .rota/ledger.jsonl (ledger.go:108 Append, :121 Load, :222 Trim, :164 LoadForSummary), recorder.go (Recorder: Note/AppendErr, failure-tolerant appends), summary fold (summary.go:210 Fold), summary_waits.go (done-to-merged split, bounces by cause), summary_flakes.go, summary_metrics.go, summary_verify.go, verification.go (`VerificationSuite` rows), detail.go, assign.go, session.go
- internal/receipt/ — per-verb request-id receipts so a retry replays (receipt.go:129 Store.Do); cli wrapper internal/cli/receipt.go:49 `receipted`
- CLI glue: internal/cli/round_*.go (tick at round_tick.go:86 `runAutopilotTick`; round_verify_base.go runs the base check of workers' basecheck), orchestrate.go, receipt_show.go; each verb's support-fence class is its `Command.Fence` where it is registered (internal/cli/round.go and siblings)
- skills/rota-orchestrate/ — orchestrator skill and its detail files; skills/references/ is symlinked in

## Stack
Go, stdlib only; forge calls through internal/tracker; state in .rota/workers.json and the git common dir.

## Conventions specific here
- Invariants: one orchestrator per repo (lease on the common dir, not per worktree); round owns no state file (roundtick owns tick state and the landing record); roundtick never decides anything a person would notice (it returns NeedsYou); a failed ledger append never fails the verb (ledger.Recorder); receipt file is gitignored runtime state, pruned at wind-down; forge calls in escalation go only through internal/tracker.
- A support machine (roundcfg.SupportMachine) may run only verbs whose fence class permits it; every verb declares its class on `Command.Fence` (an unclassified verb is refused).
- Everything outside memory (clock, env, runner, forge) is injected via Env structs; tests use fakes.
- The landing record never permits a merge: the land lock keeps two landings apart (internal/roundtick/landing.go).
- Ledger, receipts, flakes etc. are per-developer gitignored files.
- Round rows match to host agents through `Capabilities.MatchAgent` (round.go `matchAgent` adds the worktree fallback); branch-to-PR lookups (adopt, pick, readiness, queue) go through `tracker.BranchPR(s)`, which ignores fork PRs.
- Slot lookup by issue goes through `worker.Registry.SlotHolding` (registry.go:606).

## Test commands
- go test ./internal/round/... ./internal/roundcfg/... ./internal/roundlease/... ./internal/roundtick/... ./internal/roundwatch/... ./internal/roundhook/... ./internal/orchestrate/... ./internal/escalation/... ./internal/ledger/... ./internal/receipt/...
- go test ./internal/cli/ -run 'Round|Receipt|Orchestrate'
- bash test/sections/ files 81_round_wait.sh, 82_round_status.sh, 85_round_start.sh, 103_orchestrate.sh, 108_round_watch.sh, 114_round_autopilot.sh (via test/smoke.sh only at integration boundaries)

## Concerns
- Refactor pressure is counted by one rule: `RefactorPressure` and `RestartRefactorPressure` (internal/round/architecture.go:292, :305).
- internal/round is large (about 16160 non-test lines, 61 files) and imports worker, harness, host, limits, tracker, landfreeze, overlap.
- roundtick reads what a verdict means (hold, hold at head, route to a worker) from `landing.ClassifyVerdict`, not a table of its own.
- roundtick and cli/round_tick.go both hold autopilot glue (`runTick` at cli/round_tick.go:92, which calls `roundtick.RunPass`; cli/round_landing.go wires the landing process).
- ledger imports gate, flakeledger, harness and tracker; round_* CLI files number 33, so the verb layer is as wide as the domain package.
