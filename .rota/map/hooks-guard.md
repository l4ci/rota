---
subsystem: hooks-guard
summary: Claude Code hooks: statusline state dump, Stop/prompt context guard, SessionStart handoff, PreToolUse worker guard, settings merge, plugin hooks/ dir
touched: 2026-12-05
last_mapped_commit: 3bac6b93f2042bf9ba1d1facf3bd7eb223a88c25
---

## Purpose
Logic behind `rota hook` and `rota statusline`: records session state, makes a long orchestrator hand off before context runs out, delivers the handoff at session start, recalls path-scoped knowledge and denies destructive git and gh for workers (PreToolUse), and merges these entries into Claude Code settings files. hooks/ holds the plugin's own SessionStart hook.
Depends on: config, fsio, jsonx, keepstate, knowledge, rotastate, rotatree, shlex, stamp, status (the `internal/hook` package imports no round or worker code; the lease identity check lives in cli).

## Entry points
- internal/cli/hook.go:36 — `hookCommands`: `rota hook` verbs (stop, prompt, guard, session-start, install); :30 `statuslineCommands`; `hookGuard` at :405 (`hookGuardFor` :414, `hookGuardBase` :224 resolves the base branch lazily); `hookInstall` at internal/cli/hook_install.go:84
- internal/cli/hook_identity.go:19 — `hookIdentify`: is the hook process the orchestrator, from the round lease
- internal/hook/guard.go:50 — Guard: reason a worker may not run a Bash line, "" if allowed (git rules in guard_git.go, gh rules in guard_gh.go)
- internal/hook/guard_decide.go:36 — DecideGuard: one PreToolUse payload (base branch and slot worktree are memoised getters, called only when a line needs them); `DecidePreTool` :100 is the one tool_name split (Edit/Write recall, else worker guard)
- internal/hook/stop.go:34 — DecideStop; internal/hook/contextguard.go:38 DecideGuardPrompt (`DecideGuardStop` :73); internal/roundhook/roundhook.go `Prompt` :36 (the prompt hook's line or silence) and `StopBlock` :186, sharing one watch rule (`roundView.watchWanted` :122)
- internal/hook/handoff.go:116 — ShouldInject: SessionStart handoff injection
- internal/hook/settings.go:34 — LoadSettings (context-guard settings); internal/hook/scope.go:60 SettingsPath (user/project scopes), :118 ReadSettings; internal/hook/install.go:84 `Install`, :271 `Uninstall` (the settings merge and its removal)
- internal/hook/state.go:30 — State: per-session statusline record
- hooks/hooks.json:1 — plugin SessionStart hook; hooks/session-start.sh:1 version check

## Key files / dirs
- internal/hook/ — apply, contextguard, doc (package doc listing every duty), guard, guard_decide, guard_gh (`gh`, `glab`, `gh api`, GraphQL, `trackerCall` merges), guard_git (per-subcommand git rules), guard_parse (script scanner: here-document headers and bodies, `$(...)`/`${...}` nesting), handoff, install (settings merge/removal), payload, recall, scope (`Scope`, settings paths, `IsOurs` entry matching), settings (`Settings`, `LoadSettings`), state, stop, usage, view
- internal/roundhook/ — `roundhook.go` only: the orchestrator-facing round view the Stop and prompt hooks print (`Prompt`, `ExitDigest`, `StopBlock`; `watchWanted` and `needsWatch` on the round view); reads the registry and the `roundlease.Armed` marker, nothing else of the loop; imports escalation, landfreeze, rotastate, roundlease, worker; called from internal/cli (the watcher loop stays in round-orchestration)
- internal/keepstate/ — records the keepalive supervisor and the Stop hook share (see workers); `hook` imports it
- hooks/ — hooks.json and session-start.sh (plugin only: points at /rota:rota-install when the binary is missing or version differs)
- internal/cli/hook.go — verbs; internal/cli/hook_install.go — `hook install` (`writeSettings` writes through symlinks and keeps modes; a project-scope file linked out of the project is refused, exit 5; uses `fsio.WriteProjectFile` / `fsio.WriteUserFile`); internal/cli/hook_identity.go — lease-based identity

## Stack
Go 1.22 for the hooks; POSIX sh for hooks/session-start.sh. Hook input is the Claude Code JSON payload on stdin.

## Conventions specific here
- Invariants: the guard is a guardrail against a mistaken agent, not a security boundary (a script calling git is not seen); it fails closed only when the line mentions git or gh and cannot be parsed or its repo state cannot be read; DecideGuard requires a non-nil Git func once a line reaches a git check; hook logic is pure or takes clock, env, lease and paths from the caller.
- Orchestrator-or-not is decided in cli (`hookIdentify` over `roundlease.Env.Holds`), then passed into the pure `Decide*` functions.
- Worker guard only reaches worker worktrees from user or project scope, not project-local.

## Test commands
- go test ./internal/hook/...
- go test ./internal/cli/ -run 'Hook|Statusline'
- go test . -run Hook (plugin_hook_test.go at repo root); bash test/sections/90_orchestrator_hooks.sh

## Concerns
- `hvmigrate`, `doctor` and cli import `hook`, so it is shared by migration, preflight and verb code. `roundhook` is the round-aware half of the Stop and prompt hooks and imports escalation, landfreeze, rotastate, roundlease and worker; `hook` itself does not.
- guard parses shell lines itself (guard_parse.go) and carries per-subcommand git and gh rules (guard_git.go, guard_gh.go), so exotic quoting, here-documents inside substitutions and new flags are fragile spots. Rota flag values are judged only where rota executes them, and a bare `git push` is checked against the base branch.
