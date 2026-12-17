---
subsystem: doctor-and-reap
summary: read-only preflight checks (rota doctor) and fail-closed cleanup of what a round left behind (rota reap)
touched: 2026-12-17
last_mapped_commit: 1e3bc22b3f2b51a41bedb1adcfe8327a90fae106
---

## Purpose

`doctor` runs one read-only check per thing a parallel round depends on (git, jq, the dispatch host, the forge CLI, worker accounts, herdr's agent integration, installed skills, disk, labels, decisions, external knowledge) and reports pass/fail/skip/warn. `reap` finds processes, worktrees, branches, tabs, leases, skill caches and project and system temp entries that nothing live owns and, on request, removes only what is provably safe.

Depends on (by map file): config-and-setup (config, rotatree, rotastate, initproj, stalebin), foundations (fsio, git, jsonx, pidlive, proc, strutil, stamp), knowledge-and-map (knowledge), skills-packaging (skills), cli-dispatch (exitcode, reap only). Also imports workers (`harness`, `worker`, `usagelimit`), hooks-guard (`hook`), terminal-hosts (`host`), tracker-issues (`labels`, `tracker`), backlog-items (`backlog`), round-orchestration (`round`, `roundlease`, `roundcfg`) and `repoconfig` (below). The verbs live in cli-dispatch (`internal/cli/doctor*.go`, `reap.go`).

## Entry points
- internal/doctor/doctor.go:300 — `Run`: all checks, returns a `Report`
- internal/doctor/doctor.go:68 — `Input`: working dir, config-derived settings (incl. `RoundRosterSize`) and remote scan data the checks read (`Exec` and `Look` are injected by the caller)
- internal/doctor/doctor.go:38 — `Check`: one report line (Name, Status, Detail, Hint)
- internal/reap/reap.go:72 — `Kinds`: built from the `finders` table (:257; process, worktree, branch, tab, lease, skill cache, tmp, systmp, in removal order)
- internal/reap/reap.go:392 — `Find`: list candidates for the given kinds
- internal/reap/reap.go:674 — `Apply`: remove the provably safe candidates
- internal/reap/census.go:53 — `TakeCensus`: read-only tally of leftovers per class, which `doctor` reports (`Census` at :19; `CensusInput.Reap` is the one `reap.Input`, and the prunable-worktree class counts through `Find`)
- internal/repoconfig/repoconfig.go:142 — `Check`: compares repo-scope git config against the stored per-key digest baseline and returns the `Drift` (:35) naming the keys that moved; `Snapshot` (:115) reads the config and returns a `save` func, so `round start` keeps the baseline only when it succeeds
- internal/cli/doctor.go:39 — `doctorCommand`: the `rota doctor` verb (`runDoctor` at :43)
- internal/cli/reap.go:42 — `reapCommand`: the `rota reap` verb

## Key files / dirs
- `internal/doctor/` — `doctor.go` (`Input`, `Report`, `Run`, `checkTable`), `runner` and the checks split by theme: `toolchain.go` (git, jq, host), `project.go` (config dir, gitignore, stale claims, state dir), `tracker.go` (connection, forge, accounts), `hooks.go` (hook, statusline via `hook.IsOurs(hook.StatusLineEntry, ...)`, stop hook, guard hook; `rotaHooks` is the shared skeleton, `kindInUse` decides the unguarded-harness warning), `skills.go`, `codex.go` (Codex homes and kinds), `disk.go` (`Disk`, `lowDisk`, repo-config drift; `Input.ScanLeftovers` returns leftovers and warnings), `decisions.go`, `labels.go`, `external_knowledge.go`, `ports.go` (`SlotBlock`), `sessions.go` (`agentSessions`: read-only check of each slot's recorded session against the host agents; `SessionState` is fed by cli/doctor_sessions.go), `remote.go` (`RemoteScanner`)
- `internal/reap/` — `reap.go` (Candidate (incl. `Prunable`, `Size`), HostOps, LeaseOps, Input (incl. `InstalledVersions`, `ProcessUses`, `Progress`), Result, `Find`, `Apply`), `ownership.go`, `tmp.go` (`listTmp`, `findTmp`, `removeTmp`, `humanAge`: all unexported now; `sharedUses`/`removeUses`, the shared process-table read), `process.go` (the process kind, #5462: lists a process a dead worker or gate run left; held while a host agent works in its tree, listed and never signalled unless provably orphaned), `systmp.go` (`findSysTmp`, `removeSysTmp`: smoke, gate and review dirs leaked in the system temp dir), `procuse.go` (`ProcUse`, the path-use data reap consumes; the readers live in `pidlive`: `ReadPathUses` picks `ReadProcUses` from /proc, else `ReadLsofUses` through `lsof -Fpn` on macOS; both fail closed), `census.go`
- `internal/repoconfig/` — `repoconfig.go` only (`Snapshot`, `Check`, `Drift`); also called by `rota round start`
- `internal/cli/doctor.go`, `doctor_disk.go`, `reap.go` — verb side; `Deps.reapInput` (reap.go:170) builds the one `reap.Input` for both verbs and `Deps.doctorReapInput` (doctor_disk.go:103) reuses it; `Deps.ProcessUses` (deps.go:211) is `pidlive.ReadPathUses`

## Stack
Go 1.22, standard library. No direct `os/exec`: `doctor` takes `Exec`/`Look`, `reap` takes injected `Git` and `HostOps`/`LeaseOps`.

## Conventions specific here
- Invariants (doctor): read-only; a missing tool is a failed check, never an error; every `Fail` carries a `Hint`; `Warn` does not fail the report.
- Host-specific checks branch on `host.CapabilitiesForKind(...)` (a host's `Diagnose` and `Harness.HerdrIntegration`) rather than on the host name.
- Invariants (reap, fail-closed): the live set is the round's status rows plus the host's agents matched by cwd, never the registry alone; a running agent is never killed; a candidate holding work is listed with `Held` and never deleted; registered slots, `park/*` worktrees and branches, the base branch and any branch checked out in a worktree are never candidates.
- Tab candidates need proof no agent is under them; what a host cannot prove is not listed. Skill-cache trees of installed rota binaries (`Input.InstalledVersions`) are never listed; when the versions cannot be read, other trees are held. Tmp candidates (entries under `<main checkout>/.rota/tmp`, only when `rotatree.Owned`) are held unless the process table (`pidlive.ReadPathUses`) is readable and shows no live process holding them; systmp candidates (leaked run dirs in the system temp dir) follow the same hold rule. `Find` reads the process table once and the installed versions once per state (`installedVersions`); `Apply` reads it once after the listing and its removers share that read (`removeUses`) for up to `applyUsesMaxAge` (30s, counted from when the read returned), re-reading sooner for an entry written at or after the read started. `Input.CheapProcessUses` (set by the cli when `/proc` exists, `procFS`) makes `Apply` re-read the table before every removal, since a read-only open leaves mtime alone; with lsof the shared read stands and the race is accepted. A prunable worktree on a detached HEAD is held unless that HEAD is proven merged (`heldUnmerged`). A worktree with ignored files outside `initproj.IgnoredRuntimePath` is held as "ignored files"; `scratchCheckout` is now unexported. `Input.Progress` also reports every `applyProgressEvery` (100) removals,  and the census takes its process table from `CensusInput.ProcessUses` when set. The disk check counts leaked temp dirs only when the temp dir shares the low volume (`Deps.SameVolume`).
- `doctor` counts leftovers through `reap.TakeCensus` over the same `reap.Input` `rota reap` builds, so doctor and reap apply one rule for what is left behind; worktree candidates carry `Prunable` and the census counts the prunable ones that are not `Held`.
- Tests fake git, the host and the lease; `isolate_test.go` keeps config global-free.

## Test commands
- `go test ./internal/doctor/ ./internal/reap/`
- `go test ./internal/cli/ -run 'Doctor|Reap'`

## Concerns
- The checks hang off one `runner` type across the `internal/doctor/*.go` files (`doctor.go` is about 333 lines); the table of checks is `checkTable` in `doctor.go`.
- `reap.go` is about 902 lines covering the worktree, branch, tab, lease and skill-cache kinds (ownership proofs in `ownership.go`, processes in `process.go`, tmp in `tmp.go`, system temp in `systmp.go`).
