# Implementing

Items captured in the backlog ([`BACKLOG.md`](../reference/rota-folder.md), or issues on the [issue backend](issue-backend.md)) reach "merged" through `/rota-work`, an orchestrator that plans, dispatches parallel workers, and lands one atomic commit per task.

## /rota-work

The orchestrator plans tasks, dispatches workers in parallel (one per task), verifies each result, then merges to main or opens a PR per your `work.mergeStrategy`. On the issue backend it always opens a PR.

**Trigger phrases:**

- `/rota-work` with no argument reconciles the backlog, reports a round in flight or an item that failed its gate, suggests an item, then works it
- `/rota-work [B03]` to implement a specific item by ID (`/rota-work 42` on the issue backend)
- `/rota-work [B03] [F07]` to implement a batch of items together
- `/rota-work "add retry logic to the upload pipeline"` takes a brief; run `/rota-capture` first so the work has an ID to close

**Precondition:** a clean working tree. Files that tools generate beside your work (a lockfile, a codegen output) are swept into a `chore:` commit and the run continues. Any other uncommitted change of yours stops it: commit or stash first.

On the file backend, the target item's `.rota/designs/<ID>.md` and `.rota/plans/<milestone>-<ID>.md` are swept too: for `B07`, a plan is named `M01-B07.md`. Another item's plan or a slice plan remains a user change. The files rota's own verbs leave uncommitted are committed for you in one `chore: record backlog changes` commit: `.rota/BACKLOG.md`, `.rota/ARCHIVE.md`, `.rota/counters.json`, item detail files and milestone files. If you edited one of them by hand, that edit is in the commit too; the output lists every committed file. An empty or whitespace-only design or plan file does not satisfy `rota item ready`.

**Status tracking:** registers in `.rota/status.json` at start so [`/rota-work` (no argument)](picking-work.md) in another session knows those items are in progress.

**Start in one call:** `rota work start` does the clean-tree guard, the sibling sweep, the branch name (`rota/<id>-<slug>`, or `--branch <name>`), the branch or worktree per [`work.isolation`](#isolation-branch-vs-worktree), the status registration and, on a tracker, the claim. The new branch starts at the base branch, also when another cycle's branch is checked out; to stack on a milestone, start from its `milestone/<id>` branch. When a PR landed on the remote base and your local base is only behind it, the verb fetches, fast-forwards the local base and starts there. If your local base has commits of its own, it stays the start, with a warning when the two have diverged. Offline, the verb starts from what is here. Files to sweep are committed on the base first; if they cannot move there, the verb stops and names them. On the file backend it also stops when an item is recorded only on the checked-out branch, for example one captured during a cycle whose PR is still open: land that branch and update the base first. Rerunning it changes nothing. An item that already has a branch resumes there, also after a review asked for changes or its title was edited; on a tracker it goes back to `in-progress`. On the file backend no claim says whose branch it is, so once `rota ship finish` has dropped the status entry the verb stops and prints the `rota status add` command that registers the branch again; run it, then start again. Round workers and umbrella projects keep the step-by-step path; the verb refuses them.

Xcode project-definition edits (`*.xcodeproj/project.pbxproj`) stop a fresh `rota work start`, even alongside generated siblings. Commit or stash them first; the command cannot tell harmless regeneration from a meaningful project change and leaves the entire dirty tree untouched.

```mermaid
sequenceDiagram
    participant U as User
    participant O as Orchestrator
    participant W1 as Worker 1
    participant W2 as Worker 2
    participant G as Git

    U->>O: /rota-work [B03] [F07]
    O->>G: rota work start: guard, sweep
    O->>O: plan tasks into waves
    O->>G: branch rota/<id>-<slug>, status, claim
    par Wave 1 (parallel, write-only)
        O->>W1: brief: edit files for Task A
        O->>W2: brief: edit files for Task B
    end
    W1-->>O: report files modified
    W2-->>O: report files modified
    O->>O: verify diffs match briefs
    O->>G: commit Task A
    O->>G: commit Task B
    O->>G: merge --no-ff (or open PR)
    O-->>U: summary: branch landed
```

## One commit per task

Each task lands as its own atomic commit. The skill doesn't fix a message format: each worker brief carries a suggested message and the orchestrator commits with it verbatim. Naming the item ID in the message (for example `[B03]`) is what lets `/rota-ship` find the item for the PR body. Commits might look like this:

```
a1b2c3d fix: retry logic on network timeout [B03]
d4e5f6a feat: per-project theme support [F07]
g7h8i9j chore: update CI to Node 20 [T02]
```

This keeps reverts surgical (drop one task without touching others) and lets you review a PR commit by commit. `/rota-ship` reads the history to build PR bodies: it lists the items whose IDs the commits name.

## Isolation: branch vs. worktree

Set `work.isolation` in [`config.json`](configuration.md):

| Mode | How it works | When to use |
|------|-------------|-------------|
| `"branch"` (default) | Feature branch in the current worktree | Solo work, simple workflows |
| `"worktree"` | Isolated directory under `.claude/worktrees/` | Parallel sessions, keep main clean while agents work |

With `"branch"`, your main worktree switches to the feature branch for the duration of the run. With `"worktree"`, the main worktree stays on `main`, so you can keep editing there while agents work in isolation.

To run multiple `/rota-work` sessions at the same time on different item batches, pick `"worktree"`. See [parallel-work](parallel-work.md) for the multi-session pattern.

## Capture, then work

For a single ad-hoc fix, run `/rota-capture` and then `/rota-work` on the printed ID.

```
/rota-capture "fix the off-by-one in RingBuffer"
/rota-capture "add a Cmd+K shortcut to the project picker"
```

The item gets a real ID (`#N` on the issue backend, `[B07]` on the file backend). Capture prints the ID and stops; it never starts work. If the scope is fuzzy, refine the item before running `/rota-work <ID>`.

## Capture vs. Work: picking the right entry

Pick by intent, not by the verb typed:

| The user wants to… | Use | Why |
|---------------------|-----|-----|
| Brain-dump items into the backlog without acting now | `/rota-capture` | Records only; no execution, no clean-tree guard |
| Get one specific thing done right now (not yet captured) | `/rota-capture`, then `/rota-work <ID>` | Capture records only; work is a separate step |
| Implement an item that's already in the backlog | `/rota-work <ID>` | Plans, dispatches workers, verifies, commits per task |
| Pick the next thing from the backlog and execute | `/rota-work` (no argument) | Reconciles, suggests, then works the pick |

**Rules of thumb:**

- *"fix X"* / *"add Y"* / *"do Z"*: clear single thing, not yet captured: `/rota-capture`, then `/rota-work <ID>`.
- A list of things, no immediate action, *"capture this"* / *"add to backlog"*: `/rota-capture`.
- Reference to an existing `[B##]`/`[F##]`/`[T##]` plus *"implement"* / *"build"* / *"do this one"*: `/rota-work <ID>`.
- *"what's next?"* / *"pick something"* / *"what should I work on?"*: `/rota-work` with no argument.

When intent is ambiguous, `/rota-capture` is the cheapest path: it only records, so nothing runs until you say so.

See [capturing work](capturing-work.md) for capture details and [picking work](picking-work.md) for how the no-argument `/rota-work` selects and prioritizes.

## Proof: what Step 7 records

After each task, `/rota-work` checks the diff against the brief, then writes proof: rows saying what ran and whether it passed.

- `rota proof record <ID> -- <command>` runs the command and writes the row itself: PASS when it exits 0, FAIL otherwise (and it exits 1 then). A row is measured, never typed. For a docs-only task with no command, `rota proof add` writes the row; its check says `no test seam: docs/skill change`.
- For a behavior change, run the new test through `rota proof record` before the change. The FAIL row is the red run. Run it again after the change for the PASS row. A test that fails on a build or setup error (missing import, undefined symbol) is not a red run; it has to fail on an assertion. Set [`work.tdd`](configuration.md#worktdd-red-first-on-or-off) to `false` to drop the red-first rule. PASS rows are still recorded.
- When `test.fast` is set, Step 7 runs `rota test run fast`, and that row is the PASS proof.
- A FAIL gets a fix dispatch, at most three per task. `rota debug work-fix attempt <ID> --task <N>` counts them across sessions and exits 4 on the fourth; `/rota-work` then stops, prints the failing rows and points at `/rota-debug <ID>`. A PASS clears that task's count only; only a human reset (`rota debug work-fix reset`, a manual gate) lifts the cap.
- If the issue's body has a `## Acceptance` list, each line carries an id (`AC-1`, `AC-2`, ...). `rota item complete` closes an item only when it has proof and exits 4 otherwise. On the issue backend, a plan's tasks name the ids they deliver (`Serves: AC-1`), and `rota plan pass <key> <AC-id> --proof <sha>:<check>` marks a criterion met by one proof row. See [vision and plans](vision-and-plans.md#rota-plan-write-the-implementation-plan).

## Merge or PR

On the issue backend, mark acceptance after recording PASS proof and before shipping:
`rota plan pass '#2150' AC-1 --proof '<sha>:<check>'`. Use the sha and check from
`rota proof show 2150`, and repeat for each verified criterion. When the check itself
contains quotes, put the whole value in double quotes instead:
`--proof "<sha>:go test ./x -run 'A|B'"`. Leave unmet criteria
unmarked and state their ids and reasons. In a round, report them with
`worker done --outcome partial --summary-file <f>` on the summary's third line;
`--outcome done` refuses while explicit criteria on tracker items the PR closes remain unmet.
Non-closing `Refs` slices and file-mode items keep their existing done flow. An intentional
close with unmet criteria uses `rota item complete <ID> --commit <sha> --unmet-reason <text>`
to record the gaps and reason; in a round, this is the merger's responsibility. The gate
skips acceptance for explicitly closed issues. Items without `AC-n` ids need no marks.

After `/rota-work` finishes, `work.mergeStrategy` in `config.json` controls what happens next:

| Strategy | Behavior |
|----------|----------|
| `"direct"` (default) | Merges the branch to main with `--no-ff`, deletes the branch |
| `"pr"` | Pushes the branch and opens a GitHub PR or GitLab MR with a summary |

On the issue backend the strategy is treated as `pr`, the PR closes the issues when it merges, and `/rota-work` never merges (`/rota-review --queue` does). Ship-time gates (review, second opinion, QA, PR body composition) are in [review and ship](review-and-ship.md).

## Many items at once

`/rota-work` takes items one session at a time, with subagents inside that session. To run several issues in parallel, each worker in its own worktree and terminal tab, use a round: run `rota doctor`, then ask for `/rota-orchestrate`. See [parallel rounds](parallel-rounds.md), the [`rota round` verbs](../reference/cli-helpers.md#rota-round) and [`/rota-orchestrate`](../skills/rota-orchestrate.md).
