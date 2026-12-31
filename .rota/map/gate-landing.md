---
subsystem: gate-landing
summary: manual-gate registry, landing adapters and freeze, post-gate bookkeeping, footprint overlap, ship and release domain logic
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose
Everything between "verified commit" and "on base": the manual gates no autonomy level passes alone, the two ways a commit lands (local git, forge), the repo-wide landing freeze, the bounce/park bookkeeping and landed cleanup after a gate or train, footprint matching, the ship rules (strategy, PR body, merge, undo) and the release verbs' logic. The CLI owns flags, envelopes and exit codes; these packages decide.
Depends on: review-verdicts (proof, flakeledger, testledger via landing), tracker-issues (tracker, marker, bugreport via gatereport and landing), backlog-items (backlog, status, blockedby), plus config, fsio, git, jsonx, pathglob, semver, stamp, rotatree, rotastate, worker (ship only), land (ship), repos, exitcode, exitmap, pystr, strutil. ship also imports proof, shlex and debugsession; postgate, gatereport and landing do not import worker; worker imports postgate and landing (the round layer sits above this subsystem).

## Entry points
- internal/gate/gate.go:46 — `Registry`, every manual gate (tag-push, release-publish, merge-approval, ...)
- internal/gate/gate.go:110 — `Clear`, checks `--confirm`/`--confirm-note` and writes the audit line
- internal/gate/gate.go:238 — `NewMergePolicy` (`ship.mergeApproval` none/all/paths)
- internal/land/land.go:79 — `MergeLocal`, local merge with one abort attempt on failure
- internal/land/land.go:161 — `MergeForge`, forge merge pinned to the verified head
- internal/landfreeze/freeze.go:24 — freeze `Record`; `Decide` at :161; `NormIssue` is the one spelling a repair issue is stored and compared by (the one admission rule)
- internal/postgate/postgate.go:55 — `Gate` (per-item bounce accounting); `Train` at :86; `Book` port at :17
- internal/landing/verdict.go:87 — `ClassifyVerdict`, the single verdict-to-meaning table
- internal/landing/evidence.go:9 — `Evidence` (what a verify proved); `ClearsFreeze` :26, `EndsManualOverride` :31, `Records` :35
- internal/ship/merge.go:45 — `MergeBranch`; `MergePR` at :150; undo: `PlanUndo` internal/ship/undo.go:70, `ApplyUndo` :324
- internal/release/flow.go:138 — `PlanPush`, `PlanPublish` :218; `Detect` internal/release/version.go:230, `Bump` :308

## Key files / dirs
- internal/gate/ — gate.go: registry, Confirm, Refused, audit log (`.rota/gate-audit.jsonl`, ReadAudit/ReadAuditStrict), MergePolicy (`Record.IsApproval`: autopilot and outcome rows are not approvals)
- internal/land/ — land.go: local and forge landing adapters, ConflictError/MergeError/CleanupError; local.go, classify.go (`Kind`: what a `MergeLocal` error means to a caller), forgeconfirm/ (`Await`: bounded wait for an accepted forge merge; used by tracker adapters and worker); local.go also holds `PostMergeError`; subject.go (merge/train/sync subjects, IsCycleMerge)
- internal/landfreeze/ — freeze.go: freeze record shared by all worktrees, repair issue/PR clearance (item-ID checks through `itemid`)
- internal/landing/ — shared gate/train result vocabulary: types.go (gate, train and integration types; `Bundle` carries the other issues a PR closes; `Landed()` is true for any failure after the merge), verdict.go (`ClassifyVerdict`, `VerdictMeaning`, `Refused`), approval.go (`ApprovalThread`, `AsksForMerge`: only such an escalation is a merge approval), round.go (`RoundMemo`), evidence.go (`Evidence`: tier, CI, clean, full/e2e passed; read by the freeze clear, manual override expiry and verified-base record); imported by postgate, gatereport, worker, round, roundtick and cli; imports only blockedby, exitcode, flakeledger, testledger and tracker
- internal/postgate/ — postgate.go (`Book` port, `Gate`, `Train`, landed/bounce/park/notify), run.go (`Env`, `GateRun`, `TrainRun`, `BuiltOnCulprit`), cleanup.go (`CleanupRequest`: ownership captured before landing, run after it through `Env.CleanupLanded`), options.go; imports only exitcode, gatereport, git, landing and rotatree
- internal/gatereport/ — report.go (`RenderReport`: the gate report text and its bug-report marker; imports bugreport, landing, marker; used by postgate)
- internal/overlap/ — overlap.go: Shared, Filter, Both, Paths, Exact, Dirs; `Paths`, `Exact` and `Dirs` are views over one pair rule (`clash`/`collect`); `Exact` is `Paths` minus directory-only clashes (the readiness refusal); `Shared` to `pathglob.MatchEntry` with the `SingleLevel` flavour
- internal/ship/ — body.go (PR body), closes.go, merge.go (merge failures worded by `mergeWords`), pr.go (`OpenPR` returns the branch's open PR unchanged), refusal.go, restore.go, strategy.go, undo.go, worktree.go (ClearWorktree; only rota's empty sidecars and debug marker do not count as ignored files; the verdict repo key comes from `repos.VerdictRepo`), git.go
- internal/release/ — changelog.go (commit buckets, changelog heading), flow.go (push/publish plans; a draft is checked against the `release.assets` config list, empty means no check), host.go, notes.go, pending.go (release nudge), version.go (version-file registry, semver bump via `internal/semver`; an unknown `release.versionFile` name or kind is refused, not written as plain)
- CLI: internal/cli/gate.go, gate_report.go, ship.go, ship_finish.go, ship_strategy.go, release.go , release_gate.go, round_freeze.go; gate_report.go also wires landed cleanup (`captureLandedCleanup`, `applyLandedCleanup`)

## Stack
Go, stdlib only. Git and forge access through injected ports (`land.Git`, `ship.Git`, `release.PushPorts`, `tracker.Adapter`), so logic runs against fakes.

## Conventions specific here
- Invariants: a merge is pinned to a commit the caller verified (`land.ErrUnpinned`); gates (verdict, approval, proof, provenance, freshness) stay with the callers, run before landing.
- Invariants: `landing.verdictMeanings` is the one table of what a gate or train verdict means (success, exit-4 refusal and its blockedBy, notify, hold, hold at head, route to a worker); postgate, roundtick, worker and cli read it through `ClassifyVerdict`, and `TestVerdictsAreClassified` fails on a verdict missing from it.
- Invariants: a gate with `Verbs` refuses without `--confirm` plus a non-empty `--confirm-note`; one without is skill judgment, listed for inventory.
- Invariants: a verdict may clear a landing freeze only when its `Evidence.ClearsFreeze` (the selected full or reduced tier, or test.e2e, passed); a verified base is recorded only when `Evidence.Records` (unreduced local clean test.full); only an unreduced test.full pass ends a manual base-check override (`landfreeze.Record.BaseCheckOverride`). `GateBaseDue` holds a landing while the periodic base check is red, blaming no member.
- Invariants: landfreeze writers hold the worker landing lock; the state is never source-controlled and survives a failed gate.
- Invariants: postgate is the single bounce rule for gate and train; train members on the base are booked even when a later member fails; a stale merge and a provenance failure count nothing and never park; no gate or train verdict counts a bounce (review bounces are counted by the round review verbs).
- Invariants: overlap works on path lists only (callers own the git diff, and take it from `git.DiffFiles`, which lists both names of a rename so a file moved out of a protected path still counts; ship's merge approval, the gate and the train footprint all use it); `pathglob.Clean` runs first everywhere (overlap no longer exports `Clean`); `Shared` takes config entries and reads `**` as one level only (`pathglob.SingleLevel`; shared-path exemptions must not widen); `Paths`/`Exact`/`Dirs` take footprints (only trailing `/` marks a directory). Recursive `**` and entry matching live in internal/pathglob (`Match`, `MatchEntry` with its `Flavour`, `MatchUnder`).
- Invariants: `ship.Strategy` owns the landing rule (tracker backlog: pr; local forge: direct); `ship` resets only in `ApplyUndo`, which carries uncommitted backlog files (`Keep`) over the reset; with no `Cycle`, `PlanUndo` takes the newest cycle merge on base (`latestCycleMerge`) instead of requiring HEAD to be the merge. `release publish --draft` over an already published release is refused (blockedBy release-order).

## Test commands
- go test ./internal/gate/... ./internal/land/... ./internal/landfreeze/... ./internal/landing/... ./internal/postgate/... ./internal/gatereport/... ./internal/overlap/... ./internal/ship/... ./internal/release/...
- SECTION_LIST=test/sections/77_manual_gates.sh bash test/runner.sh (also 08_ship, 35_undo, 14_release, 96_release_order, 104_gate_stale_merge, 107_gate_lock, 131_gate_closes, 172_round_freeze)

## Concerns
- ship (about 1160 non-test lines) mixes unrelated rules (PR body, merge, undo, worktree clearing) in one package.
- Landed cleanup is advisory: its holds and warnings never fail the landing, and it skips PRs with no recorded slot attempt (internal/cli/gate_report.go).
- overlap.Shared and pathglob.Match both answer "entry vs file" with different `**` semantics, chosen by `pathglob.Flavour`.
