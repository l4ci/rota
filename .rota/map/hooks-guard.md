---
subsystem: hooks-guard
summary: Claude Code hooks: statusline state dump, Stop/prompt context guard, SessionStart handoff, PreToolUse worker guard, git pre-push guard, settings merge, plugin hooks/ dir
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose
Logic behind `rota hook` and `rota statusline`: records session state, makes a long orchestrator hand off before context runs out, delivers the handoff at session start, recalls path-scoped knowledge and denies destructive git and gh for workers (PreToolUse), installs and runs a git pre-push hook in worker worktrees (the effect-level push guard), and merges these entries into Claude Code settings files. hooks/ holds the plugin's own SessionStart hook.
Depends on: config, git, repos, fsio, jsonx, keepstate, knowledge, rotastate, rotatree, shlex, stamp, status (the `internal/hook` package imports no round or worker code; the lease identity check lives in cli).

## Entry points
- internal/cli/hook.go:37 — `hookCommands`: `rota hook` verbs (stop, prompt, guard, session-start, install); :31 `statuslineCommands`; `hookGuard` at :410 (`hookGuardFor` :419; `hookGuardBases` :236 resolves lazily the slot's `ProtectedBases()` plus the project base; `hookSpecificOutput` builds the additionalContext replies); `hookInstall` at internal/cli/hook_install.go:84
- internal/cli/hook_identity.go:18 — `hookIdentify`: is the hook process the orchestrator, from the round lease
- internal/hook/guard.go:64 — Guard: reason a worker may not run a Bash line, "" if allowed (git rules in guard_git.go, gh rules in guard_gh.go)
- internal/hook/guard_decide.go:37 — DecideGuard: one PreToolUse payload (`Bases` and slot worktree are memoised getters, called only when a line needs them); `DecidePreTool` :125 is the one tool_name split (Edit/Write recall, else worker guard)
- internal/hook/stop.go:37 — DecideStop (`AutoCompactOn`, autocompact.go, changes the closing instruction); internal/hook/contextguard.go:43 DecideGuardPrompt (`DecideGuardStop` :77); internal/roundhook/roundhook.go `Prompt` :36 (the prompt hook's line or silence) and `StopBlock` :183, sharing one watch rule (`roundView.watchWanted` :126)
- internal/hook/handoff.go:117 — ShouldInject: SessionStart handoff injection; `ResolveHandoff` keys a work session's note by branch and sub-repo
- internal/hook/settings.go:35 — LoadSettings (context-guard settings); internal/hook/scope.go:62 SettingsPath (user/project scopes), :116 ReadSettings; internal/hook/install.go:118 `Install`, :332 `Uninstall` (the settings merge and its removal)
- internal/hook/state.go:30 — State: per-session statusline record
- internal/cli/hook_push.go:20 — `hookPrePush`: `rota hook pre-push`, run by git; judges the ref updates (protected bases from `slot.ProtectedBases()`) via pushhook.Check, then runs the project's own pre-push hook. When `pushhook.PoolRoot` fails with not-exist it falls back to the registry in the git common dir's parent (main checkout); with no slot there it refuses only if a worker hook is installed (`prePushWorkerHookPresent`), else allows; any other pool-root error is refused (`prePushPoolRootRefusal`)
- internal/pushhook/check.go:14 — Check: judge the ref updates git supplies on stdin (independent of shell and harness)
- internal/pushhook/install.go:65 — Install: write the pre-push hook into a worker worktree (`hookScript` :24 execs the installing binary; `Directory` :44, `ProjectHook` :266, `PoolRoot` :280; other hooks get a launcher or link to the project's own, `forwardProjectHooks`; a reinstall keeps the saved project hooks path); called from internal/worker (pool.go, reset.go) and internal/round/move.go:1448
- hooks/hooks.json:1 — plugin SessionStart hook; hooks/session-start.sh:1 version check

## Key files / dirs
- internal/hook/ — apply, autocompact, contextguard, doc (package doc listing every duty), guard, guard_call (`guardCall`, hidden/lost-word markers), guard_config (`configFacts`: per-call `-c`/`--config-env` and `GIT_CONFIG*` pairs classified as push redirect, push map, alias, unreadable key, `core.hooksPath` or a config-file load), guard_decide, guard_gh (`gh`, `glab`, `gh api`, GraphQL, `trackerCall` merges), guard_git (per-subcommand git rules; `core.hooksPath` denial; `hookRunners`/`runsHooks`: builtin subcommands that run a client-side hook, and any non-builtin `git-<name>` counts too, so config that names a file is denied for them), guard_options (wrapper option grammar), guard_parse (script scanner: here-document headers and bodies, `$(...)`/`${...}` nesting), guard_pattern (`patternNames`: brace/glob words that may expand to a program), guard_supply (wrappers that hand a command unreadable arguments: `sh -c` positional parameters, parallel, find -exec), guard_xargs (xargs), handoff, install (settings merge/removal), payload, recall, scope (`Scope`, settings paths, `IsOurs` entry matching), settings (`Settings`, `LoadSettings`), state, stop, usage, view
- internal/roundhook/ — `roundhook.go` only: the orchestrator-facing round view the Stop and prompt hooks print (`Prompt`, `ExitDigest`, `StopBlock`; `watchWanted` on the round view; a standing question counts as blocked); reads the registry and the `roundlease.Armed` marker, nothing else of the loop; imports escalation, landfreeze, rotastate, roundlease, worker; called from internal/cli (the watcher loop stays in round-orchestration)
- internal/pushhook/ — `check.go` (push-update judging) and `install.go` (hook script and its install into worktrees, with the project's own hook preserved via `ProjectHook`); depends on internal/git and internal/repos
- internal/pushhooktest/ — `rota.go` only: `BuildRota` builds the current binary for real-git hook fixtures (sets `pushhook.Executable` use in tests)
- internal/keepstate/ — records the keepalive supervisor and the Stop hook share (see workers); `hook` imports it
- hooks/ — hooks.json and session-start.sh (plugin only: points at /rota:rota-install when the binary is missing or version differs)
- internal/cli/hook.go — verbs; internal/cli/hook_install.go — `hook install` (`writeSettings` writes through symlinks and keeps modes; a project-scope file linked out of the project is refused, exit 5; uses `fsio.WriteProjectFile` / `fsio.WriteUserFile`); internal/cli/hook_identity.go — lease-based identity

## Stack
Go for the hooks; POSIX sh for hooks/session-start.sh. Hook input is the Claude Code JSON payload on stdin.

## Conventions specific here
- Invariants: the guard is a guardrail against a mistaken agent, not a security boundary (a script calling git is not seen); it fails closed only when the line mentions git or gh and cannot be parsed or its repo state cannot be read; DecideGuard requires a non-nil Git func once a line reaches a git check; hook logic is pure or takes clock, env, lease and paths from the caller.
- Orchestrator-or-not is decided in cli (`hookIdentify` over `roundlease.Env.Holds`), then passed into the pure `Decide*` functions.
- The git pre-push hook checks what git actually pushes, so it also covers pushes the PreToolUse line parser cannot read (guard_pushhook_test.go ties the two); the guard denies config that would disable it (`core.hooksPath` via `git config`, `-c`, `--config-env`, `GIT_CONFIG*`, `HOME` and `XDG_CONFIG_HOME` variables, `include` keys, and config files it cannot read) and `git push --no-verify`.
- A session belongs to its launch directory (`State.ProjectDir`), not the cwd that `cd` moves.
- Worker guard only reaches worker worktrees from user or project scope, not project-local.

## Test commands
- go test ./internal/hook/... ./internal/pushhook/...
- go test ./internal/cli/ -run 'Hook|Statusline'
- go test . -run Hook (plugin_hook_test.go at repo root); bash test/sections/90_orchestrator_hooks.sh

## Concerns
- `hvmigrate`, `doctor` and cli import `hook`, so it is shared by migration, preflight and verb code. `roundhook` is the round-aware half of the Stop and prompt hooks and imports escalation, landfreeze, rotastate, roundlease and worker; `hook` itself does not.
- guard parses shell lines itself (guard_parse.go) and carries per-subcommand git and gh rules (guard_git.go, guard_gh.go) plus wrapper handling that fails closed when arguments are hidden (guard_call, guard_options, guard_pattern, guard_supply, guard_xargs). pushhook is imported by worker and round (hook install into worktrees), so a change to the hook script reaches every worker slot. Exotic quoting, here-documents inside substitutions and new flags are fragile spots. Rota flag values are judged only where rota executes them, and a bare `git push` is checked against the protected bases.
