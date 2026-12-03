// Package hook is the logic behind the Claude Code hooks rota installs:
//
//   - statusline state: the statusline command dumps the context state
//     that the other hooks read;
//   - Stop and prompt context guard: a long-running orchestrator hands off
//     before its context runs out;
//   - SessionStart handoff: the next session receives that handoff;
//   - PreToolUse worker guard: a worker session cannot run the forbidden
//     commands;
//   - path recall: knowledge for the paths a tool call touches;
//   - settings install: the merge of these entries into Claude Code
//     settings files, and their removal.
//
// Everything here is pure or takes its clock, environment, lease and file
// paths from the caller, so tests need no real process table, git or Claude.
package hook
