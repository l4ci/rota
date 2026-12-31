# Sweeping tool-generated siblings

Loaded by `SKILL.md` Step 8.5 (after the task commits) and the step-by-step guard in `umbrella-and-issue-mode.md`; `/rota-debug` and `/rota-refactor --fix` follow the list on their own guard. `rota work start` (Step 1) applies the list in code (`internal/cycle`), except for Xcode project definitions: it treats `*.xcodeproj/project.pbxproj` edits as user changes and refuses before any sweep, claim or branch creation. A filename cannot establish harmless regeneration. In the skill procedure below, inspect the diff before sweeping a regenerated project definition; keep that judgment here.

Exit 1 from `rota git guard clean` (dirty tree): if **every** dirty path in `git status --porcelain -uall` is a tool-generated sibling, sweep them into their own `chore:` commit (never inside a task commit) and continue; any user change stops with the guard's message. Siblings are:

- a `.uid`, `.import` or `.meta` file beside a tracked file (e.g. `Foo.gd.uid` beside tracked `Foo.gd`; any other suffix is a user change), or
- one of `*.gd.uid`, `*.xcworkspace/contents.xcworkspacedata`, `Package.resolved`, `*.xcodeproj/project.pbxproj` regenerated without a meaningful diff, `.DS_Store`, or
- the target item's own fresh artifacts from the `/rota-brainstorm` → `/rota-plan` → `/rota-work` chain (file backend): `.rota/designs/<ID>.md` and `.rota/plans/<milestone>-<ID>.md` (e.g. `.rota/designs/B07.md` and `.rota/plans/M01-B07.md`). File plans always require a milestone; the item ID is `B07` in both paths. Match the target's ID exactly: another item's or a slice's design/plan is a user change. Commit them as `chore: capture <ID> design` / `chore: capture <ID> plan` (one commit each, or one `chore: capture <ID> design and plan`), or
- the files rota's own backlog verbs wrote (file backend): `.rota/BACKLOG.md`, `.rota/ARCHIVE.md`, `.rota/counters.json`, `.rota/{bugs,features,tasks}/<ID>.md` and `.rota/milestones/<MID>.md`. Commit them as `chore: record backlog changes`.

An untracked directory that `git worktree list` names is another cycle's checkout, not a change: the guard skips it. Leave it in place, never stage it.

Stage by name:

```bash
git add -- <sibling paths>
git commit -m "chore: sweep tool-generated siblings"
```

If a tool only regenerates siblings when the editor loads (Godot `class_name` → `.gd.uid`), force generation once headless first (`godot --headless --editor --quit`). Don't narrate the sweep unless it happened.

On a fresh `git init` with no commits the guard points at a `chore: import initial files` baseline; run it and re-invoke.

## Step 8.5 — after the task commits

Sweep untracked toolchain siblings into their own `chore:` commit (staged by name), as above, or the next `/rota-work` guard refuses a dirty tree. Non-sibling dirt is an unexpected subagent change: investigate before merging.
