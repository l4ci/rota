# Autopilot and solo mode

Loaded by `skills/rota-orchestrate/SKILL.md` section 3 (autopilot) and the Solo mode section.

## Contents

- [Autopilot](#autopilot)
- [Solo mode](#solo-mode)

## Autopilot

Under `autonomy.level` set to `auto` ([`../references/autonomy.md`](../references/autonomy.md)), run `rota round watch --autopilot` in place of the plain watch. `roundtrip` runs the round without the tick, and `off` and `roundtrip` refuse `rota round tick` with the hint `rota config set autonomy.level auto` (`rota round tick --observe`, a read-only preview of the pass, runs under any level). Each wake it ticks:

- repairs safe drift;
- assign-ahead: a done slot whose PR it is about to land gets its next ready candidate first, so its worker does not wait for the gate. Its PR moves to the review queue and lands from there; the new branch starts on the base before the train lands, and a later conflict comes back as `stale`;
- gates and merges finished PRs (never where `ship.mergeApproval` asks for a person, never without a pass);
- under `round.reviewLoop` `auto`, hands a queued PR whose head failed the gate (`stale`, `provenance-fail`, `verify-failed`, `vacuous-tests`) to a free or reserve slot with the verdict as its brief; an `interaction`, or a `manual` loop, stays yours;
- assigns ready candidates to idle slots at the default tier. With `round.autoBundle` on (unset: on under `auto`), strictly related small items go to one slot as a bundle: declared `## Touches` overlap, all Minor or Cosmetic, no dependency among them, no `decision:*` or `needs-human` label, at most `round.bundleMax` items, lowest issue number as lead. The tick output names the bundle and the shared paths. Anything looser stays your call.

It returns for support news (`support:` lines) and an escalation that was answered or timed out (`change` lines), which no tick handles, and for unseen `autopilot.needsYou` items: a blocked, limited or dead slot, a failed gate, a done slot waiting for review verdicts (`awaiting-review`: run `/rota-review` on it), a known CONCERNS hold (`review-held`: send the uncounted fix or use the printed release command), a done slot whose review probe or readiness read failed (`review-unconfirmed`: fetch or git failure, forge read or missing forge config, landing freeze, unreadable records; verdicts may be fine, and a retry helps only the transient causes), drift it won't repair, a merge a policy leaves to you. Those stay yours: answer, escalate, bounce or fix as usual.

- A gate or train it starts runs in its own process, so the watch can return while that landing goes on (`autopilot.landing`, a `landing` line in text). Act on the item and re-arm: the next watch picks the landing up and reports its outcome once. Don't start a gate or train of your own beside it. Until it ends, ticks report and, under `round.reviewLoop` `auto`, still relay review input, so do not relay it by hand; repairs, assigns and further merges wait. `rota round status` names it.
- `landing-lost` means the landing process died without a result for that PR, which may already be merged. The next tick checks; if it repeats, read the log it names.
- Interrupting the watch (SIGINT or SIGTERM) stops the landing too. A wind-down waits for it before it verifies the base.
- It never answers a `ROTA-BLOCKED`; a quiet watch is not "no questions".
- It is still the one watch the Stop hook wants, and a wind-down stops it.
- `rota round tick` runs one pass by hand.

## Solo mode

`rota round start` picks the host once per round. With `round.dispatch` unset or `subagent` it uses herdr inside a herdr pane, tmux inside tmux, and otherwise solo; `rota round status` shows which. Under solo each worker is a subagent you launch, working in its slot's worktree. That needs a harness whose subagent can be pinned to a directory: only Claude Code (its `Agent` tool), so below `Agent` means that. In Codex, Hermes or opencode, if `rota round status` reports solo, don't start workers: tell the maintainer to run the round in tmux or herdr (`rota config set round.dispatch tmux`, then relaunch `rota orchestrate`).

- **Launch.** `rota round assign` starts nothing: it returns `data.brief` and `data.worktree`. Launch one `Agent` per assignment, in the background, with the brief as the prompt and an opening line telling it to work only in that worktree. A worker that edits your checkout has broken the round; reset its work before assigning again.
- **Collect.** When an `Agent` returns, record it: `rota round report <slot> --state done --pr <url>`, or `blocked`, `dead`, `limited`, with `--evidence` quoting its last line. `rota round wait` doesn't block under solo; the `Agent` completion is your wait. Then review and gate as usual.
- **No panes.** `worker dispatch`, `--relay`, `poll` and `session` refuse. To answer a blocked worker, launch a fresh `Agent` on the same worktree with the brief and your signed answer. Report a runaway `dead` and reclaim the slot.
- **Unchanged.** Gates, merge policy, escalations, `reconcile`, `reap` and wind-down work as in tab mode. An escalation reaches the maintainer only as the thread comment; there is no notification.
- **Limits.** Every subagent shares your account, rate window and context. One `limited` stops them all and you with them: keep to two or three slots and ask each `Agent` for a short result (PR URL, one line). `--kind codex` refuses (a Codex subagent cannot be given the worktree).
