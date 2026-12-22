# Your first parallel round

Start with two independent issues. By the end of this guide, you’ll have a worker on each issue and a way to check both changes before they merge.

## Bring a project and two tasks

For this walkthrough, use a Git repository with a pushed base branch. Sign in with `gh auth login` for GitHub or `glab auth login` for GitLab. One agent account is enough.

Pick issues with separate files and clear outcomes. For example, one worker could fix an empty CSV export and add a regression test. The other could document keyboard shortcuts in the help screen. If one change depends on the other, finish the first one before assigning the second.

Open Claude Code or Codex in the repository **inside herdr or tmux** so rota can start separate worker sessions. [Worker setup](first-round.md) covers terminal hosts and additional accounts.

## Install rota

Paste this prompt into your agent in the project.

```text
Install rota and set it up in this project. Follow https://raw.githubusercontent.com/l4ci/rota/main/install.md
```

Prefer a shell? Use [Homebrew or the install script](install.md). Reopen your agent session if the new skills are missing.

## Set up the project

If you still need to choose settings, run `/rota-init` in Claude Code or `$rota-init` in Codex. Confirm the issue tracker, the worker agents and the command that checks your project. Choose a command you’ve seen run real tests.

If the project has no tests, choose **leave for later**. The orchestrator revisits verification at the next round start. You can add tests with the first change and must agree on checks before merging. See [starting without tests](first-round.md#starting-without-tests).

**Decide who can merge.** A passing gate merges automatically by default. To require [your approval on every PR](usage/parallel-rounds.md#merge-approval), run this in the repository before starting.

```sh
rota config set ship.mergeApproval all
```

Workers run with unattended permissions by default. Review [worker permissions](usage/parallel-rounds.md#worker-guard) and commit the shared setup files. Keep personal account paths in local configuration.

## Start the round

Use the skill for your agent, then replace the issue numbers in the request below.

| In your agent | Run |
| --- | --- |
| Claude Code | `/rota-orchestrate` |
| Codex | `$rota-orchestrate` |

> Work on issues #12 and #13 in parallel with two workers. Ask me about unresolved product decisions.

The orchestrator runs `rota doctor` before assigning work. If a check fails, follow its hint and retry. You can also [run doctor yourself](usage/doctor-and-reap.md#rota-doctor).

## Follow the work

Each worker gets a separate Git worktree. Ask the orchestrator “Which issues are running, and does anyone need me?” Answer questions in the conversation or on the linked issue.

When a worker opens a PR, the orchestrator checks the required reviews and tests the change combined with the latest base branch. A failed check sends the work back for repair. If you enabled approval, follow the instructions on the PR before it can merge.

Once the issues are finished, ask the orchestrator to wind down. Check its report against the two issues you picked. It should tell you what merged, what remains open and where it needs your help.

[Follow a complete round](walkthroughs/round-cycle.md) · [Understand the checks](agent-mistakes.md) · [Troubleshoot a problem](troubleshooting.md)
