---
name: rota-plan
description: Use when an item or milestone slice is too big to one-shot, or when alignment matters before code lands, or on "plan 42", "write a plan for this".
---

# rota-plan — Implementation Plan as Artifact

Write a plan the user signs off on before `/rota-work` runs. Keyed by a backlog item (`#42` on the issue backend, `M01-B07` on the file backend) or a milestone slice, `M01-S01`. **Only a file-backend item plan needs a milestone.** Issue backend: an item plan is a note on the item's issue, a slice plan lives on the milestone's tracking issue. File backend: `.rota/plans/<key>.md`.

Copy this checklist and track your progress:
```
- [ ] Step 1 — Resolve target
- [ ] Step 2 — Load context, once
- [ ] Step 3 — One proposal
- [ ] Step 4 — Write
- [ ] Step 5 — Report
```

## Step 1 — Resolve target

- **Item** (`#42`, `B07`, …): item mode. Issue backend: the key is the ref as given. File backend: it is `<milestone>-<ID>` (`M01-B07`), with the milestone from `rota item field get <ID> --name milestone`. When that is empty the plan cannot be stored: say so before proposing, and offer `/rota-work`, whose brief holds the plan (under `autonomy.level: roundtrip` or `auto`, take it), or a tag (`rota item field set <ID> --name milestone --value <MID>`).
- **Milestone** (`M01`): slice mode; the next slice number is minted.
- **Free-form**: find the item with `rota backlog` / `rota item show`; ask only if still ambiguous.

`rota plan show <key>` exits 3 for no plan. If one exists, ask once: view, edit (use it as the starting proposal), or replace (`rota plan rm <key>` first).

Keep an item's `Repos:` field for `--repos` in Step 4 (full comma list). Slice plans carry no repo.

## Step 2 — Load context, once

Follow `references/context-load-protocol.md` (parallel, silent): item detail and thread (`decision` comments bind), K+D queries, git history, existing plans. For an item, also `rota design show <ID>`; mirror a `/rota-brainstorm` design's chosen approach rather than re-exploring. For a slice, read the milestone (`rota milestone show <MID>`). For a `Repos:` item, resolve it via `.rota/repos.json`. DECISIONS matches are boundaries: redesign, or surface the conflict, before proposing.

**Acceptance in the issue body?** Treat it as the goal; go to Step 3. Otherwise take the design's list, or draft one (`- [ ]` observable outcomes) as part of the proposal. Issue backend: once approved, before `rota plan check`, write it into the body with `rota item section set <ID> --name Acceptance --body-file <file>` (the lines only, no heading; the verb numbers them `AC-n`). `plan check`, `plan pass` and the done and merge gates read only the body. File backend: keep it in the design (`rota design add <ID> --title "<title>"` if none exists, then `rota design put <ID> --body-file <file>`).

**Choose the planning level.** Apply [`references/planning-dial.md`](references/planning-dial.md) to the loaded context and state the level in one line to the user. Level 1 (pointers) is today's plain plan: continue to Step 3. A higher level adds its artifact first (design, spike, or a grilling pass before the Step 3 confirm).

**Package check (opt-in).** Read `rota config show research.packageCheck`. `false` (default): make no registry call. `true`: before the plan names a new package, run [`references/package-check.md`](references/package-check.md) on each one. Drop a `missing` package; list a `suspect` one with its reason and keep it only after the user says yes.

**Grep before claims.** Validate quantified claims in the detail (*"≥5 callers"*) with `git grep` before drafting tasks; the codebase is ground truth. `ls -d` any path you cite.

## Step 3 — One proposal

Show the plan as unsaved markdown:

- **Goal**: one sentence
- **Approach**: 3-6 sentences: the design choice and why
- **Tasks**: each with **Observable behavior** (true after it ships), **Serves** (`Serves: AC-1, AC-2`: the acceptance ids it delivers), **Honors** (`Honors: D1, D2`: the item's `decision` comments it respects; `rota plan check` numbers them D1, D2 oldest first), **Files**, **Interfaces**, **Verify** (the command or check that proves it done)
- **Review Focus**: `## Review Focus`, at most 5 lines: risky inputs or edges the spec implies but never names
- **Open questions**: decisions needed before or during execution
- **Assumptions**: implicit constraints made explicit
- **Test seam**: mirror the design's `Test seam:` line, or name where a test can observe the change; `none: docs/skill change` for docs and skill text
- **Relies on**: `## Relies on`, one line per KNOWLEDGE bullet (`<Topic>: <bold title>`) and DECISIONS entry (title) the plan depends on, taken from the Step 2 queries; `none` when it leans on neither

Rules:

- **Verify is non-negotiable.** No verify step, no task.
- **Serves is non-negotiable too.** Every task carries a `Serves: AC-n` sub-bullet (several ids allowed), and every criterion is served by at least one task. A task that serves no criterion is scope creep: drop it or raise the missing criterion first. `rota plan check <key>` enforces this after the write.
- **Honors covers decisions.** When the item has `decision` comments, every one is cited by some task's `Honors: D<n>` sub-bullet. A decision no task honors, or a task citing a `D<n>` the item lacks, fails the check. Split a task rather than weaken a decision to fit.
- **Size is advisory.** `rota plan check` adds a `warn:` line for a plan with more than `plan.maxTasks` tasks (default 3) and one for each task whose `Files:` line names more than `plan.maxFilesPerTask` paths (default 5), each with a split suggestion. Warnings never fail the check; `0` turns one off. Tasks are vertical slices and may be wide on purpose, so split only when a task would not fit one execution window.
- **Behavior tasks name the RED.** Verify states the failure the new test shows before the change (`RED: <command> fails with <expected message>`). The test follows [`references/test-quality.md`](references/test-quality.md). A docs or skill-text task with no test seam writes `no test seam: docs/skill change` instead.
- **Interfaces** is `Consumes:` (what the task relies on) and `Produces:` (what it creates for later tasks). Write `none` rather than omit a line.
- **Relies on** lists only entries the plan's approach actually depends on, not every bullet the queries returned. `/rota-review` checks the diff against this list and records a hit only for entries it followed.
- **Review Focus** entries are each pinned by a test in the owning task's Verify. An edge with no test goes in Open questions instead.
- Tasks fit one execution window; too big means two tasks.
- Vertical slivers, not horizontal layers: each task crosses every layer it needs to be observable.
- **Tracer first.** In a plan with two or more tasks, T1 is the tracer: the thinnest end-to-end path through every layer the change touches, with its own Verify. Later tasks widen it. A one-task plan needs no tracer.
- No stubs: real runnable code.
- When the work is a rename, a wide refactor, or ships docs, read [`plan-edge-cases.md`](plan-edge-cases.md) for the task-shaping rules.

**Self-check before asking** (silent): every Acceptance criterion maps to a task through its `Serves:` line; no placeholders (`TBD`, `...`, `similar to Task N`); names, paths and signatures match across tasks, each Consumes against an earlier Produces. Fix misses, then say in one line what you fixed (omit if nothing).

**Critic (level 4, or level 3 when the item has a `decision` comment).** When the planning dial picked the adversarial pass or the item has at least one `decision` comment, follow [`references/plan-critic.md`](references/plan-critic.md): dispatch a fresh `standard` subagent (at level 4 with `plan.criticHarness` set, a read-only run on that harness, falling back to the subagent with one printed line) that sees only the item, its design (when it has one, by path) and the proposal, then fold accepted findings into the plan and list rejected ones with a reason under `## Critic findings` (headed by the harness that produced them), before asking. Otherwise skip this; the flow is unchanged.

Ask once: *"Confirm this plan? (yes / changes)"*. *yes* writes it; *changes* means apply the edits and write; don't loop. Silence is not approval. If the redirect moves the Goal itself, re-propose. Under `autonomy.level: roundtrip` or `auto` ([`references/autonomy.md`](references/autonomy.md)) do not ask: approve the plan yourself (a process call; the plan stays on the item for review), report it in one line, and write it. A product-behavior, public-name, breaking-change or scope-cut question still stops with options and your recommendation. `off` asks as above.

## Step 4 — Write

```bash
KEY=$(rota plan add --json '#42' --title "<title>" | jq -r .data.key)                 # item (file backend: M01-B07)
KEY=$(rota plan add --json '#42' --title "<title>" --repos web,api | jq -r .data.key) # Repos: item (multi-repo items pass the full comma-list)
KEY=$(rota plan add --json --milestone <MID> --slice --title "<title>" | jq -r .data.key) # slice
```

Quote `#42`. Pass `--design <ID>` when a design exists; the frontmatter records it. Issue backend: draft in a scratch file and publish with `rota plan put <key> --body-file <file>|-`; file backend: edit the stub's sections, keep the frontmatter. List with `rota plan list [--milestone <M>]`. Record plan-shaping answers with `rota item comment add <ID> --kind decision --body-file -`.

Issue backend: run `rota plan check <key>` (read-only; exit 1 lists uncovered criteria, tasks with no `Serves:` or an unknown AC id, tasks with no Verify, decisions no task `Honors:` and unknown `D<n>` ids; `warn:` lines for size are advisory) and fix the plan until it passes. On the file backend it exits 1 with `blockedBy: backend`; rely on the Step 3 self-check there.

When the plan splits into separate items, or after writing, read [`plan-edge-cases.md`](plan-edge-cases.md) for dependent-item filing and the docs-path check.

## Step 5 — Report

```
Plan written: #42 Auth foundation
  Tasks: 4   Open questions: 1
Next: /rota-work #42 (or --preview to peek first).
```

Under `autonomy.level: off`, offer `/rota-work` in one line. Under `roundtrip` or `auto`, dispatch `/rota-work` on the item by reading and following its instructions immediately: no prompt, no confirmation, no "want me to" question.

## Key principles

- **Plans are committed alignment, not rough notes.**

## References

- [`plan-edge-cases.md`](plan-edge-cases.md): rename/refactor/docs task rules (Step 3); splitting into dependent items and `validate-docs` (Step 4).
- [`references/breakdown.md`](references/breakdown.md): the child issue shape and confirm line for a 3+ split.
- [`references/planning-dial.md`](references/planning-dial.md): the level rubric Step 2 applies.
- [`references/plan-critic.md`](references/plan-critic.md): the critic dispatch (level 4, or level 3 with a decision comment), brief and fold-in rules (Step 3).
- [`references/dependent-items.md`](references/dependent-items.md): declaring `## Depends on` edges; expand → migrate → contract.
- [`references/context-load-protocol.md`](references/context-load-protocol.md): shared parallel context load.
- [`references/knowledge-consult.md`](references/knowledge-consult.md): the K+D query pattern the load uses.
