<p align="center">
  <img src="docs/images/rota-icon.svg" alt="rota icon" width="64">
  <br><br>
  <img src="docs/images/rota-logo.svg" alt="rota" width="220">
</p>

# Run coding agents in parallel

Give two issues to your coding agent. rota starts a worker for each in a separate Git worktree. Your original session coordinates reviews and runs your checks against the latest base branch before merging.

Use Claude Code or Codex to run the round. Mix Claude Code, Codex and OpenCode workers. Keep using your issue tracker and your own accounts.

## Start in your coding agent

Open your project in your coding agent and paste:

```text
Install rota and set it up in this project. Follow https://raw.githubusercontent.com/l4ci/rota/main/install.md
```

Alternative: [Homebrew](docs/reference/installation.md#homebrew) · [curl](docs/reference/installation.md#install-script) · [Claude Plugin](docs/reference/installation.md#-plugin-marketplace) · [Codex Plugin](docs/reference/installation.md#codex) · [More](docs/reference/installation.md).

For separate worker sessions, open Claude Code or Codex inside **herdr or tmux**. Choose two independent issues. Run the first skill to confirm settings, then the second to start the round.

```text
/rota-init
/rota-orchestrate
```

In Codex, use `$rota-init` and `$rota-orchestrate`.

Try “Work on issues #12 and #13 in parallel with two workers. Ask me about unresolved product decisions.” Use your own issue numbers.

By default, a passing gate merges automatically. The [first-round guide](docs/getting-started.md) shows how to require approval before each merge and how to set up tests.

## What happens to your tasks

```text
Issues → parallel workers → review → checks on the merged tree → merge
```

The gate checks recorded reviews and actual command results. Failed checks send work back; repeated failures can require your help. Project knowledge and decisions stay in the repo for future sessions.

These checks depend on your configuration and test coverage. [See the safeguards and their limits](docs/agent-mistakes.md).

## Documentation

- [Get started](docs/getting-started.md)
- [How changes are checked](docs/agent-mistakes.md)
- [Reference](docs/reference/README.md)

[Website](https://volkerotto.net/rota/) · [Contributing](docs/contributing/README.md) · [MIT license](LICENSE)
