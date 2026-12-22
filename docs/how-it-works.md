# Behind the scenes

Your coding agent coordinates the round. The rota CLI starts workers, reads their progress and runs the checks that decide whether a change can merge.

## Follow one issue

Imagine two workers taking the [first round](getting-started.md) from the setup guide. One fixes a CSV export while the other updates the help screen.

1. **Assign.** Each worker gets its own Git worktree. The export worker can change code and run tests while the help worker edits the documentation.
2. **Ask.** Should an empty export contain column headings? The worker sends that question to the orchestrator. You can answer in your original session while the other worker continues.
3. **Review.** The export worker opens a PR with a test for your answer. The orchestrator routes the change for review. A failed review can send the issue back to the same worker.
4. **Merge.** If the help update landed first, the gate checks the export fix together with that update. It uses the current base branch and checks the configured approval policy.

## The orchestrator calls the CLI

The orchestrator is your Claude Code, Codex or other supported [agent session](usage/orchestrator-harnesses.md), following the `rota-orchestrate` skill. It calls `rota` through its shell tool, just as a coding agent calls git or a test runner.

```mermaid
flowchart TD
    Agent["Your agent session: orchestrator"] -->|CLI commands| Rota["rota binary"]
    Rota -->|Launch, send prompts, read output| Host["herdr or tmux"]
    Host --> Workers["Claude Code, Codex, OpenCode workers"]
    Workers -->|Status and questions| Rota
    Rota --> Project["Worktrees, tracker, review records, merge checks"]
```

| Command | What the binary does |
|---|---|
| `rota round assign` | Checks readiness, assigns an issue and starts or resumes a worker in its worktree. |
| `rota worker dispatch` | Sends a brief or relays a message into a worker session. |
| `rota round watch` | Watches for worker, PR and question changes; returns a report when something changes or a heartbeat is due. |
| `rota worker gate` | Checks required reviews and approvals, tests the combined code and merges on a pass. |

These are commands the orchestrator uses internally. The [CLI reference](reference/cli-helpers.md#rota-round) covers their arguments.

## Why herdr or tmux is involved

herdr and tmux host the terminal sessions where workers run. rota uses them to launch a harness, send it instructions and read its output or status. Each worker has its own git worktree and can use a different configured account.

The tmux adapter sends input with `send-keys` and reads output with `capture-pane`. herdr also exposes agent-status events.

Without a host, Claude Code can run workers as subagents in separate worktrees. They share the orchestrator's account. [Worker setup](first-round.md) explains the choices.

## Keeping routine work out of model context

Watching sessions, checking git state and running tests happen in ordinary code. A CLI call can perform those steps and return a result, instead of asking the model to work through each operation.

`rota round watch` runs in the background. The process checks workers and the forge while the orchestrator remains available to you. With tmux, the binary polls without a new model turn for each check.

`rota round wait` is the blocking alternative. On tmux and classic herdr, rota can read four independent panes at once. If several workers finish together, the requested slot order determines which eligible worker you hear about first. A timeout returns the last complete poll, which can be empty on the first attempt. [Wait behavior and timeouts](usage/parallel-rounds.md)

This reduces orchestration chatter and repeated terminal output in context. Coding, reviews and decisions still use your agents' tokens.

### What faster polling changes

In a [local benchmark](contributing/worker-runtime-benchmarks.md#round-wait-and-status) with eight simulated workers, reporting and saving a completion took 58 ms, down from 131 ms. The test disabled the settling pause to measure just the work around it. With recent heartbeats from all eight workers, `rota round status` ran Git 12 times instead of 38 and took 45 ms, down from 90 ms.

These are median times over 30 runs per build. The default five-second pause still applies to tmux, and model and network time depend on your setup.

## Questions and merges come back through the orchestrator

A worker can record a question with `rota worker send`. The watcher reports it, the orchestrator asks you, then relays your answer to the worker. Issue notes and project state preserve the decision beyond that conversation.

Workers open PRs. The orchestrator calls the merge gate, which checks review records and runs the configured verification on the PR combined with current main. A failure returns to the orchestrator for action; a pass can merge under your approval policy. [Safeguards and limits](agent-mistakes.md).
