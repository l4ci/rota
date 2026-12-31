---
subsystem: cli-dispatch
summary: the rota command dispatcher, exit-code contract, error translation, per-verb gates and support fence
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose

Turns `rota <group> <verb>` into a verb call and owns the global conventions: global flags, the `--json` envelope, the stderr format and the exit codes (`docs/contributing/contract/cli-conventions.md`). Verbs return data or an `*Error` and never print those parts themselves. Also holds the project-root lookup and the per-verb gate and support-fence tables.
Depends on (by map file): knowledge-and-map, config-and-setup (config, initproj, projects, repos, toolver, update, stalebin, version, migrate, hvmigrate, legacystate, rotastate, rotatree), doctor-and-reap, foundations, backlog-items, tracker-issues, round-orchestration (round, roundtick, roundwatch, roundcfg, ...), workers (worker, harness), gate-landing, terminal-hosts (host), hooks-guard (hook) and review-verdicts. `internal/cli` imports most of `internal/`; `exitcode` imports nothing.

## Entry points
- cmd/rota/main.go:11 — `main`: `os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))`
- internal/cli/cli.go:289 — `Main`: builds the tree and default deps, calls `run` (cli.go:303, then `runWithContext` at :311); a verb panic becomes an error (cli.go:320)
- internal/cli/cli.go:28 — `Command`: tree node (groups are `Subs`, verbs `Verb`); `RunFunc` at :64, `Result` at :69, `Ctx` at :75
- internal/cli/tree.go:14 — `Tree`: the whole command tree; `landingTree` (round_landing.go:30) is a second one holding only the internal `__landing` entry that `Main` routes to
- internal/cli/tree_gates.go:12 — `applyGates`: applies `gateDecls` (:30, the per-verb pre-verb gate policies) to the tree; the support-fence class is not here but `Command.Fence` (cli.go:43, a `roundcfg.FenceClass`) declared where each verb is registered
- internal/cli/root.go:17 — `findRoot`: the one project-root lookup in cli (masking on or off)
- internal/cli/deps.go:44 — `Deps`: the injectable seams (clock, env, git, host, forge) verbs reach through `Ctx`
- internal/exitcode/exitcode.go:12 — exit-code constants (0, 1, 2, 3, 4, 5, 6, 70, 71, 130); `Error` at :42
- internal/exitmap/exitmap.go:96 — `Translate`: domain error to exit-coded error, per `Options` (`Class` bit flags at :21, config classes in `exitmap/config.go`)

## Key files / dirs
- `cmd/rota/` — binary entry; otherwise tests (`frozen_test.go`, `scenarios_*_test.go`, `testdata/frozen`)
- `internal/cli/` — one file group per verb family (`round_*.go`, `worker_*.go`, `knowledge*.go`, `item*.go`, `doctor*.go`, `migrate*.go`, ...); `cli.go` (dispatch), `round_landing.go` (the autopilot watch starts the landing detached), `round_verify_base.go`, `git.go` (`workDir`, `uncommitted`, `findSlot`), `root.go`, `tree.go`, `tree_gates.go` (`gateDecls`), `gates.go` (`Gates`, `runGates(c, g, fence)` at :131, `checkProjectLayers`: refuses a project or local config that `config.CheckLayer` refuses; also called by `config.go`), `deps*.go` (seams, incl. `Deps.SameVolume`, which a test swaps), `hook_identity.go`, `refusal.go`, `testdata/`
- `internal/exitcode/` — exit-code table and the one exit-coded `Error`/`Refusal`; imports nothing from rota
- `internal/exitmap/` — `exitmap.go` (`Translate`: backlog sentinels, `tracker.Error`, busy lock), `config.go` (config usage and internal classes)

## Stack
Go, standard library only (`flag`, no cobra).

## Conventions specific here
- Verb shape: `RunFunc func(c *Ctx, args []string) (Result, error)`; `Result.Data` fills the `--json` envelope, `Result.Text` is the plain output.
- Invariants: verbs never print the envelope, stderr line or exit code themselves; `exitcode` imports nothing from rota (so cli, artifact and worker share it).
- Every verb sets its own `Command.Fence` (never inherited; `Gates` has no Fence field, cli.go:422 passes the verb's own `Fence` to `runGates`); a verb with none is `FenceUnclassified` (internal/roundcfg/support_fence.go:25) and refused on a support machine, so a new verb fails safe. `gateDecls` names verb paths in the tree and `applyGates` panics on a path that is not there.
- Branch review verbs share one span: `resolveReviewSpan` (internal/cli/review_span.go:57) returns a `reviewSpan` (branch target, `DefaultBase`, name, head, PR number, since); `review_package.go`, `review.go`, `change.go` and `ship_finish.go` read it. `worker.BranchIssue` and `tracker.BranchPR` are the branch-to-issue and branch-to-PR readers used in verdict and watch glue.
- A state file that is unreadable (`fsio.ErrUnreadable`) or a symlink rota refuses to write through (`fsio.ErrLinkRefused`) is translated to exit 5 by `exitmap` (the `Unreadable` class), not 70.- Global flags: `globalFlags` / `isGlobalFlag` (cli.go:238, :245) name the flags `register` adds; `c.verbArgs` keeps everything else as typed and drops only a global and its value.
- `hook pre-push` (`hookPrePush`, hook_push.go:21) is fail-closed: it resolves the push worktree and its slot from the worker registry (`pushhook`, `worker.LoadRegistry`), never from `ROTA_SLOT`, and checks the push against `slot.ProtectedBases()`. When `pushhook.PoolRoot` fails with a missing path it falls back to the registry beside the git common dir and refuses through `prePushPoolRootRefusal` unless that slot-less checkout has no worker hook installed (`prePushWorkerHookPresent`).
- A refusal that carries a `worker.BlockData` in `Error.Data` gets its `blockedBy` and `changed` folded into the verb's failure data by `foldBlockData` (cli.go:559, called from `failWith` at :514); a `changed` already in refusal data stands (`blockedData`). Help leaves out a verb flag that `globalFlags` also names.
- `hook guard` hands one `hook.DecidePreTool` call both the knowledge-recall and worker-guard decisions; the protected branches beyond main/master resolve lazily (`hookGuardBases`, hook.go:236: the slot's `ProtectedBases()` plus the project base; `findSlot`, git.go:203, finds the slot registry in the root and the main checkout's projects); every hook reply with `additionalContext` goes through `hookSpecificOutput` (hook.go:151). `writeSettings` (hook_install.go:58) writes user-scope settings with `fsio.WriteUserFile` and project-scope with `fsio.WriteProjectFile`, checked before `.claude` is created.
- Project root comes from `findRoot`; masked (a stray `.rota/` in a registered sub-repo) and missing roots are different errors (`rotatree.ErrMasked`, `ErrNoRoot`).
- `--repo` is checked after the gates for every verb; a command with `Gates.UmbrellaScope` (knowledge, glossary, block) also takes `umbrella` (`knCheckScope`). A verb whose state is at the root and code in a sub-repo uses `workDir`.
- Dirty-tree guards use `guardDirty`/`uncommitted`, which ignore the repository's own untracked linked worktrees.
- Verb families differ in which domain errors `exitmap.Translate` recognises (`Class` bit flags in `Options`).
- Tests isolate from the real machine with `isolate_test.go` / `testiso` (blank import) so global config loads as absent.
## Test commands
- `go test ./cmd/rota/ ./internal/cli/ ./internal/exitcode/ ./internal/exitmap/`
- `go vet ./...`

## Concerns
- `internal/cli` is the largest package (462 `.go` files, 146 non-test); adding a verb touches `tree.go`, its `Fence` on registration, plus its own file group.
- `internal/cli/doctor.go`, `reap.go`, `migrate*.go` are thin verbs over packages mapped in other files; the logic is not here.
