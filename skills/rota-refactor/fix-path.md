# Fix path (`--fix`)

Config read only here:

- `round.tiers.claude.standard`: the `standard` tier: `--fix` implementation subagents (default `sonnet`)
- `test.full`: shell commands run as gates in `--fix` verification (default `[]`)
- `refactor.confirmBeforeExecute`: pause before fixing (default `true`)

Before dispatching, run `rota git guard clean --context "/rota-refactor"`. On exit 1 follow `skills/rota-work/sibling-sweep.md`: commit what it lists, and stop on any user change.

Fix only the findings the user named, or all filed in this run if they said "all". With `refactor.confirmBeforeExecute` true, confirm the list once with a question first.

1. **Group.** Independent files run in parallel; one agent per file when files overlap; order real dependencies.
2. **Dispatch** `standard` subagents. Each brief names the exact files, the problem, the chosen approach (the design from `--designs` for structural items), the acceptance criteria from the issue and its Behaviour to keep section, if any. Constraints: read before editing, minimal diff, no unrelated cleanup. Once tests cross the new seam, delete the unit tests they supersede (those that exercise internals now behind it); do not keep both. Do not widen the public interface just to reach it from tests.
3. **Verify** with one subagent on the main session's model (`orchestrator.model`) that reads the changed files, runs every `test.full` entry verbatim and reports PASS / FAIL / CONCERN per fix. A non-zero exit is a FAIL. With no commands configured, say the tree was not gated. Re-dispatch FAILs once; report what still fails.
4. **Commit** once: stage explicit paths, subject `refactor: <summary>`, body listing the issues (`Closes #<n>` each). Then restart the pressure counter (file mode zeroes counters.json; issue mode stamps the review time):

```bash
rota refactor reset
```

Report the commit and closed issues in a few lines.
