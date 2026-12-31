# Changelog

## v0.47.0 — 2026-12-31

Built with Go 1.27, which clears the known Go vulnerabilities from the binary and needs macOS 13

## Before you update

- **macOS 13 (Ventura) or later.** Go 1.27 no longer supports older versions. The install script and Homebrew do not check this for you. On macOS 12 or older, stay on 0.46.1: `curl -fsSL https://raw.githubusercontent.com/l4ci/rota/main/install.sh | sh -s -- --version 0.46.1`
- **Building from source needs Go 1.27.5.** Go 1.21 and later download it on their own unless you set `GOTOOLCHAIN=local`. The released binaries need no Go.

Nothing changes in your projects or your config.

## Security

Earlier releases were built with Go 1.22, which no longer gets security fixes. `govulncheck` lists 70 known vulnerabilities in the Go standard library code inside the 0.46.1 binary, and none in this one. We did not check which of the 70 an attacker could reach through rota. ([#6072](https://github.com/l4ci/rota/pull/6072))

## Fixes

- A percent sign in what you typed no longer garbles the error message, for example in `rota round accept --issues`.
- A build from a checkout reports `dev` with any Go version. Go 1.24 and later wrote a version number into it, so `rota update` compared an unreleased build with the latest release.

## Stats

10 commits, 54 files changed, +471 −308 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.46.1...v0.47.0

## v0.46.1 — 2026-12-31

Solo cycles run from capture to undo without manual commits, and rounds no longer lose landings, review comments or questions

## Before you update

Almost everything here is a fix, but some commands now act differently or refuse. If you use worktree isolation, finish your open cycles first. Rota now keeps their state in the main checkout and does not move what an older version left in a worktree: proof, verdicts, handoff notes, active work streams and knowledge hits. `rota status show` names the streams it no longer reads.

- **`rota work start` cuts the branch from the base.** It used to start from whatever was checked out, so a second cycle carried the first one's commits. It fetches the base first. In a cycle worktree it only resumes that worktree's item. ([#6051](https://github.com/l4ci/rota/pull/6051), [#6058](https://github.com/l4ci/rota/pull/6058), [#6062](https://github.com/l4ci/rota/pull/6062))
- **`rota work start` commits rota's own backlog files** as `chore: record backlog changes` instead of stopping on them. A hand edit in those files goes into the same commit. ([#6034](https://github.com/l4ci/rota/pull/6034))
- **More acceptance headings count.** Unmet `AC-n` lines under `## Acceptance criteria` or `### Acceptance` now stop `rota item complete` and the merge gate, as they already did under `## Acceptance`. ([#5990](https://github.com/l4ci/rota/pull/5990))
- **`rota milestone status <id> --to shipped` refuses while the milestone branch has unmerged commits.** It used to delete the branch. A squash-merged branch needs `--force`. ([#6008](https://github.com/l4ci/rota/pull/6008))
- **`rota round assign` refuses an item the worker could not read** (file backlogs). Commit the `.rota/` backlog files on the base first. ([#6064](https://github.com/l4ci/rota/pull/6064), [#6067](https://github.com/l4ci/rota/pull/6067))
- **A slot with an unanswered question gets no new work.** The refusal quotes the question. ([#5985](https://github.com/l4ci/rota/pull/5985))
- **`--approval` takes only an answer to a merge request.** A "yes" to some other question on the PR no longer clears the merge gate. ([#6007](https://github.com/l4ci/rota/pull/6007))
- **`rota ship finish` leaves file-backlog items open while the PR is open.** Close them after the merge with `rota item complete <ID> --commit <sha>`. ([#6063](https://github.com/l4ci/rota/pull/6063))
- **`rota release publish` no longer expects rota's own binaries in every GitHub draft.** It checks the asset names you list in the new key `release.assets`, and nothing while that list is empty. If the list names a `.minisig` file, every attached asset needs a signature. If you relied on the old check, set the key. ([#6021](https://github.com/l4ci/rota/pull/6021))
- **`release.versionFile` also applies in subdirectories and in every sub-repo of an umbrella.** A sub-repo without that file exits 3. ([#5999](https://github.com/l4ci/rota/pull/5999))
- **All worktrees read the main checkout's `.rota/config.local.json`.** A copy inside a worktree is ignored. ([#6032](https://github.com/l4ci/rota/pull/6032))

## Working alone

- Capture, start, ship and undo work one after the other on a file backlog, with no manual commit or stash in between. `rota ship undo` works right after `rota ship finish` and keeps items you captured during the cycle.
- With worktree isolation you can start a second item while the first is open. Proof, verdicts and active work are shared with the main checkout.
- `rota ship pr` pushes to the open PR and returns it instead of failing.
- `rota work start` picks up an item on its existing branch, also after a title change or a review that asked for changes.

## Rounds

- Every PR that reached the base is recorded as landed, also after a cancel, an error or a red check that follows the merge. If one member of a train is refused, the autopilot lands the others.
- Review comments survive a move to another slot, the wait in the queue and a new worker session. The autopilot no longer merges a queued PR past a requested change.
- A worker's question reaches the watch once, with its full text. A login problem or a refused model shows up next to an open question, and an older `ROTA-DONE` no longer closes it. ([#5989](https://github.com/l4ci/rota/issues/5989))
- The autopilot lands a lone PR when `round.trainFillMinutes` is over. Before, the PR could wait for the next heartbeat. ([#5988](https://github.com/l4ci/rota/issues/5988))
- The autopilot also wakes for support PRs and for escalations that were answered or timed out.
- Codex and OpenCode workers accept the resume prompt after a usage limit resets.
- Under tmux and herdr, relays reach the worker after you split its window, and rota keeps a tab open while it holds your other panes.
- Project git hooks run in worker worktrees again, husky 9 included. Existing worktrees pick this up at the next `rota round start`.

## Trackers, umbrellas and subfolders

- Jira, Linear and It's a Plan: `rota ship pr-merge` and `rota review queue` work instead of exiting 70, and landing an integration PR closes its member issues.
- GitLab: merges are confirmed on `git.remote`, and relays recognise `!7` and `MR 7`.
- A project in a subfolder of its repository works in rounds and at the gate.
- In an umbrella, plans, designs and `--depends-on` accept IDs like `api:3`, and shipping a milestone checks every sub-repo.
- `rota migrate issues` rewrites old IDs in issue bodies and can continue after an interruption.

## If you script rota

- Exit codes: `rota status show` without a branch lists all active streams and exits 0 (was 2). `rota ship pr` with an open PR exits 0 (was 5) and sets `existing: true`. `rota ship merge` blocked by backlog files exits 4 with `blockedBy: "dirty tree"` (was 5). `rota ship undo` with only backlog files changed exits 0 (was 4).
- New refusals, all exit 4: `rota knowledge tier fold` in a linked worktree; `rota knowledge add`, `append` and a rename into the `Glossary` topic; glossary definitions with more than one line; `rota ship pr-merge` with an invalid `git.remote`. In an umbrella, `rota proof record` outside a sub-repo exits 2.
- `rota round status` reports `state: "blocked"` for a slot with an open question; `hostState` still has the host's own state.
- `rota worker train` reports `changed: true` when it landed a member before a refusal.
- `rota knowledge`, `glossary` and `block` accept `--repo umbrella`, and `rota knowledge tier fold` reports `dropped`.
- `rota round start` keeps the round's `--base` when you run it again.
- `rota ship finish` has `items.leftOpen`. `rota work start` has `absent` and `activeBranch`, and `swept` lists backlog files. `rota round candidates` has a check named `on-base` on file backlogs.
- Proof rows read `true ok` instead of `'true' 'ok'`. Old rows still match.

There is one new config key, `release.assets`. Existing defaults are unchanged and no config needs a migration.

## Known limits

- With several projects in one repository, a landing freeze covers the base for all of them.
- On file backlogs, the worker of an integration train's interaction item cannot record proof yet. ([#6069](https://github.com/l4ci/rota/issues/6069))
- Filing an item inside a cycle worktree can make `rota ship merge` stop on `.rota/ledger.jsonl`. Move that file away and run it again. ([#6068](https://github.com/l4ci/rota/issues/6068))

## Stats

201 non-merge commits, 598 files changed, +20,852 −3,612 lines since v0.46.0.

**Full changelog:** https://github.com/l4ci/rota/compare/v0.46.0...v0.46.1

## v0.46.0 — 2026-12-28

Landings no longer hold up a round, and small review fixes can wait in line

## New

- **Hold a PR for a small fix.** `rota verdict add <branch> ... --verdict CONCERNS --hold` saves the verdict and stops the PR from landing. The gate, train, autopilot, `ship merge` and `ship pr-merge` all respect the hold. It ends when an independent review records a verdict on a new commit, or when you run `rota verdict add <branch> --release-hold`. A push alone does not end it. Send the fix with `rota worker dispatch <slot> --relay --body-file <file>`, which does not count as a bounce. CONCERNS without `--hold` still lands as before.
- **See where the time goes.** `rota round summary` splits the time from done to merged into waiting for review, review, waiting to land and verify. It also counts bounces by cause. Rounds recorded before this release lack some of this data.

## Faster rounds

- With `rota round watch --autopilot`, gates and trains now run in a separate process. If a worker finishes or gets stuck during a landing, the watch reports it right away. Before, the report waited until the landing ended. `rota round status` names a landing that is still running.
- On issue trackers, rota now tells you to start a reviewed landing first and assign new work while it runs. File backlogs still assign first.
- `rota round reconcile` asks for closed issues by label instead of listing the whole history three times. Jira and It's a Plan keep one full list, which is cheaper there.
- `rota round status` and `rota round candidates` read issue comments together instead of one at a time.

## Fixes

- With Claude Code's auto-compact on, the Stop hook no longer tells the orchestrator to ask you for `/clear` or `/compact`. It writes the handoff and carries on with the round. With auto-compact off, or when rota cannot read the setting, it still asks. ([#5975](https://github.com/l4ci/rota/issues/5975))
- Running `rota round start` again in a live round keeps its slot count. Before, it went back to `round.slots` and could add or drop workers. Pass `--slots <n>` to resize a round. ([#5977](https://github.com/l4ci/rota/issues/5977))

## If you script rota

- On tracker backends, `trainNudge[].assignFirst` is now `trainNudge[].assignWhileRunning`, with the same fields. File backends keep `assignFirst`.
- A held PR makes the gate, train, `ship merge` and `ship pr-merge` exit 4. The gate and train report `blockedBy: "verdict"`.
- `rota round status --json` has two new fields, `landing` and `verdictHolds`. `rota verdict show --json` has `hold`, and ticks report a running landing as `autopilot.landing`.
- New `needsYou` kinds are `landing-lost` and `review-held`.
- `ledger.jsonl` has two new row kinds, `review` and `hold`, and more detail on bounce, gate and train rows.

Config keys and defaults are unchanged, and there is nothing to migrate.

## Stats

30 non-merge commits, 148 files changed, +6,361 −424 lines since v0.45.0.

**Full changelog:** https://github.com/l4ci/rota/compare/v0.45.0...v0.46.0

## v0.45.0 — 2026-12-22

Faster multi-worker rounds, reliable wait deadlines and searchable docs

## Performance

With eight simulated workers, Rota reported and saved a completion **2.27× faster** with the settling pause disabled. Checking status was **2.03× faster**. With fresh heartbeats from all eight workers, status launched Git **12 times instead of 38**, a 68% reduction.

Rota reads up to four independent tmux or classic herdr panes at once. If several workers finish together, the first eligible slot in the requested order still gets attention first.

| Local CLI median | 1 worker | 4 workers | 8 workers |
| --- | ---: | ---: | ---: |
| `round wait --settle 0` | 46.35 → 42.98 ms | 82.35 → 43.41 ms | 135.25 → 59.46 ms |
| `round status` | 52.69 → 42.92 ms | 72.06 → 45.24 ms | 96.54 → 47.66 ms |

The [repeat run](https://github.com/l4ci/rota/pull/5945) alternated 30 runs per build on Linux with real Git worktrees and simulated terminals, comparing 7d2b870e1 with c43e2b3c0. The [first run](https://github.com/l4ci/rota/blob/c43e2b3c04462b7099061a3b05674d95462f9e51/docs/contributing/worker-runtime-benchmarks.md#round-wait-and-status) measured 2.26× and 2.01× respectively. With the default five-second pause, a separate three-pair check went from **5.14 s to 5.07 s**. These measurements exclude model and network time.

## Fixes

- A 100 ms `round wait` timeout interrupted the default pause after about 101 ms in a local test. Previously Rota waited the full five seconds. The command still exits 1 and reports the last complete poll, or an empty slot list if the first poll never completed.
- Timeout messages now distinguish an incomplete first poll from a previous complete poll and show subsecond waits in milliseconds. Scripts can use `--json` and check `data.timedOut` and `data.slots`.
- Interrupting `rota worker poll` with SIGINT or SIGTERM during a read or settling pause now exits 1 with `interrupted` and no partial results. Previously it could report success.
- Cancelling a pane read, PR lookup or notification preserves pending questions and relay state for retry. A worker reassigned during a PR lookup keeps its own record of previously reported questions.
- A newly unreachable worker gets the full grace period, even after a long task.

## Earlier gains in v0.44.0

- Across eight synthetic pane workloads, classification improved **13.07×** in the first pass and **2.20×** in the follow-up. Each figure is the geometric mean of the individual speedups.
- Classifying eight saved terminal screens fell from **746 to 427 microseconds** per warm batch.
- Reading a synthetic Claude transcript with 16 small subagent files went from **2.23 to 0.39 ms** and allocated **99% fewer bytes**. Large-row throughput was roughly unchanged.
- Counting idle workers in a two-slot assignment test took **one registry read instead of three**.

[Earlier benchmark details](https://github.com/l4ci/rota/blob/v0.44.0/docs/contributing/worker-runtime-benchmarks.md)

## Website and docs

- The [first-round guide](https://volkerotto.net/rota/docs/getting-started/) covers independent issues, merge approval and deferred tests. Follow three workers through review and merge in the [interactive example](https://volkerotto.net/rota/examples/#round).
- Press `/`, `Ctrl+K` or `⌘K` to search 91 documentation pages and 686 sections. The index loads when you open search.
- The [redesigned homepage](https://github.com/l4ci/l4ci.github.io/commit/b2033cf936f9681c145782df5b5a993698199f1d) loads **23% less** compressed HTML, CSS and JavaScript. The first-round guide loads **5% less**. In local production builds, the initial files totaled 35.8 → 27.6 kB and 18.9 → 18.0 kB respectively when gzipped individually. These totals exclude fonts, images and the on-demand search index.

## Stats

16 non-merge commits, 32 files changed, +1,155 −135 lines since v0.44.0 in the Rota repository.

[Full changelog](https://github.com/l4ci/rota/compare/v0.44.0...v0.45.0)

## v0.44.0 — 2026-12-21

Faster worker polling and reliable retries after cancellation

## Fixed

- When a Claude quota check is cancelled, the next scheduling pass can retry immediately. Interrupted or oversized responses no longer count as valid readings.
- Cancelling a stalled herdr subscription now stops the connection attempt. Established streams stay open.

## Performance

- Worker polling skips unrelated terminal output. On eight saved terminal screens, the final optimization reduced median classification time from 746 to 427 microseconds per batch.
- Claude and Codex transcript readers reuse buffers. In a synthetic Claude session with 16 subagent files, usage accounting allocated 99% fewer bytes than in v0.43.0.
- Each assignment pass reads the worker registry once to count idle slots.

## Documentation

- Clarified when merged work is cleaned up and where review reports appear.

## Stats

10 non-merge commits, 28 files changed, +1,375 −101 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.43.0...v0.44.0

## v0.43.0 — 2026-12-21

Automatic cleanup after merges and fewer duplicate reports

## Round cleanup

- After a gate or train confirms a merge, rota can immediately remove private scratch tied to that assignment and delete a local branch fully merged into the target base. Live sessions, checked-out branches and worktrees stay protected. Unmarked files stay for ordinary `rota reap`. The tick and the `landed-cleanup` audit entry report removals and bytes freed. (#5934)
- `rota doctor` adds a `temp-root` check. Both doctor and reap explain how to safely restore an overwritten temp-root `.gitignore`. (#5933)

## Reviews and issue comments

- Gate and review reports go to the PR when one exists. Only when there is no PR do they go to linked items, including file-backed items. Failed lookups stay pending. `rota verdict add --kind review-combined` records spec and quality decisions in one recoverable report. (#5938)
- The claim replaces the extra assignment comment. Research findings must belong to the current assignment. Compact `[v1]` acceptance marks store a fingerprint of the criterion text to detect edits. (#5938)

## Upgrade notes

- Upgrade all workers together. Rota still reads older marks, but older binaries may miss new marks and combined reports. Finish active research assignments before upgrading if the tracker cannot identify the current claim. No configuration migration is required.
- `rota review prepare` accepts `--branch` to identify a review export for cleanup. It exits 4 if the owning branch no longer matches the requested commit and 5 if recording ownership fails. Custom gates can use `ROTA_SCRATCH_OWNERS` to write `.rota-scratch.json` for their own private artifacts.

## Stats

22 commits, 111 files changed, +4723 −278 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.42.0...v0.43.0

## v0.42.0 — 2026-12-20

Landing checks now cover freeze recovery and cancelled trains.

### Landing verification

- Gate, train and periodic base checks share one decision function for automatic freeze changes. Existing rules still apply. A reduced or end-to-end-only landing leaves a manual override in place. (#5928)
- Tests cover 48 combinations of verification evidence and 17 freeze transitions. In two runs, the two-member train model explored the same 41 cancellation and recovery schedules, including cases where the first member had already landed. (#5927, #5929)

### CI

- The gate retry tests no longer count Go environment lookups as test runs when the runner starts without Go paths set. (#5935)

### Stats

13 commits, 8 files changed, +796 −24 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.41.2...v0.42.0

## v0.41.2 — 2026-12-20

Fixes Codex worker dispatch and keeps multi-author notes readable.

### Fixed

- `rota round assign` can start Codex 0.179.0 workers in Herdr Core again. Rota recognizes the faint “Ask Codex to do anything” suggestion even when Codex sets the text color afterward. Typing the same words as a draft still blocks dispatch. The same color handling applies to styled prompts in tmux, herdr and Orca. (#5924)
- Proof and acceptance notes stay readable when several trusted authors contribute or an account changes its display name. Trusted reads combine authors’ proof rows under one `## Proof` heading. Unfiltered reads still return the original parts joined together.
- Unchanged saves leave comments intact. Edits consolidate trusted parts under the current writer and leave untrusted comments untouched. If Rota cannot identify the writer, it refuses the rewrite. Previously incomplete notes still need manual repair. (#5920)

### Review and landing

- Review depth and change tier now use the same file list and line count, cutting Git diff calls from four to two per decision. (#5921)
- Gate and train share the rule for ending a manual base-check override. As before, a full-tier pass ends it. Reduced and end-to-end-only runs leave it in place. (#5922)

### Stats

7 commits, 16 files changed, +579 −108 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.41.1...v0.41.2

## v0.41.1 — 2026-12-18

The base can now get a full-tier check after every N small-tier landings, with a bisect that names the culprit of a red base, and the usage-limit watcher claims its marker atomically.

### New

- New project key `test.baseEvery` (default `0`, off). When it is above 0, a gate or train whose small-tier landings would take the count past N since the last green base check first runs `test.full` on the base. A green base lets the landing go on. A red base, or a check that cannot run, refuses the landing with exit 4, verdict and `blockedBy` `base-due`, and a hint that names the recovery paths. Docs-tier landings do not count, and a train counts all of its small members.
- `rota round verify-base [--base <branch>]` runs the same base check on demand. It runs nothing (`reused`) when the base tree and the `test.full` command both match the last green full-tier record. Exit 1 on a red base, 3 when the base cannot be resolved; under `test.fullWhere ci` or with an empty `test.full` it skips with a note and exits 0. JSON: `verdict`, `base`, `commit`, `count`, `due`, `changed`, and `culprit`, `culpritCommit`, `excluded` when set.
- A red base check retries the failed tests and then bisects the first-parent landings since the last green check. It names one landed PR as culprit, or reports a flake when the retry passes. A reproduced red freezes landings and records an `escape` against the culprit. `rota round summary` reports `Escapes:` (JSON `escapes`), counting distinct culprits.
- The freeze lifts when a designated repair lands, when a later clean base check passes (a green run with known-red exclusions keeps the freeze), or when the maintainer runs `rota round freeze --clear --reason <text>`. A clear is stored as `baseCheckOverride` on the freeze record and holds for every later landing until a base check or a full-tier landing verifies the base.
- Automatic base checks run only for the project base; `verify-base --base <branch>` can check another branch, and each base keeps its own anchor. Gate ledger rows gain `mergeCommit`, and new `base-check` and `escape` rows record the checks.

### Rounds and workers

- `rota limit watch` claims its marker under one lock, so two watchers started together cannot both act on the limits list. A failed marker write exits 5 with a hint, and the supervisor's embedded watcher stops with a warning instead of running unguarded.
- Poll and wait read the slot registry under its lock before they attach a PR, so a PR queued during a slow forge call no longer lands on a parked slot.
- An unreadable keepalive handoff file counts as no progress, so the restart breaker trips. `rota keepalive status` text shows `stale (pid not alive)` for a dead pid, matching its JSON; the JSON is now built from the parsed state, so unknown fields in the state file are dropped.
- A quoted `--append-system-prompt "a  b"` in a custom Claude command keeps its inner spaces.

### Stats

14 commits, 75 files changed, +3445 −235 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.41.0...v0.41.1

## v0.41.0 — 2026-12-18

Failed-test retries can be narrowed to the named tests per runner, `rota reap` can end orphaned test processes, `rota doctor` checks for leaked agent sessions, and the worker guard and state readers refuse more cases they used to let through.

### New

- Three project keys, `test.rerunTests.go`, `test.rerunTests.playwright` and `test.rerunTests.vitest`, set the command the gate and train run to retry only the named failures. `{tests}` and `{packages}` expand from the failing output. A green narrow retry gives a `FLAKY ... (narrow retry)` verdict. Empty (the default) keeps the full retry.
- `rota worker dispatch <slot> --confirm-delivered` clears a Core delivery that is stuck at `submitted`. Use it after you read the worker's screen and see it acted on the message. It sends no input and writes an audit record.
- `rota reap` finds orphaned processes in rota-owned paths (test runners, headless browsers, dev servers) under the new `process` kind. A bare `rota reap --apply` only lists them. Run `rota reap --apply --kind process` to end them. Ending needs `/proc`, so on macOS the processes are only listed. After a process or worktree removal, `--apply` looks again for the temp dirs and branches that removal freed.
- `rota doctor` has an `agent sessions` check. It warns about a live agent left in a slot worktree after its round ended, outside the roster, or under a different session handle than the registry records. It never ends a session.
- `rota proof record` keeps the command output for passing runs as well as failing ones. The path is on stderr and in `data.log`.

### Gate and landing

- Integration trains always run the full test tier, even when every member is docs-only.
- When a train's only failure is a timeout on a run that took more than three times the median of earlier green runs, it gets no blame and no bisect. A ledger read error stops the train with `check-broke` before verification.
- Train git fetches are retried, and a missing forge merge SHA is re-read after a short wait. `CHECK-BROKE` now hints at the cached verify.
- Merge confirmation is shared between `ship` and the worker gate. Locked GitLab merge requests count as pending, not failed.
- The remote probe fails closed and runs once across the gate, CI and freeze.
- Landing freezes are also checked before a transfer to a worker. Transfers and queued PRs continue only for the repair issue or PR, and adopting existing external work still works.
- Test-name parsing for gate exclusions and flakes now reads Playwright, Vitest and `node --test` failure names, and the flake ledger records `retryScope` (`narrow` or `full`).
- `lightBelow` review depth no longer applies to a diff with an unknown line count (binary or `-diff` paths).
- Release commit thresholds count non-merge commits only. Release notes are written under the project temp root so a snap-confined `glab` can read them.

### Rounds and workers

- A worker can finish the next slice of a split issue on a new `<agent>/<issue>-<slug>` branch. `worker done` records the new branch and PR on the slot, and `round status` shows it.
- `round bounce` without `--head` uses the tip of the branch held by the slot or queued PR. The same head counts once.
- `round assign` checks `--kind` and `--model` before it looks up the issue, so a bad flag fails with exit 2 even offline and leaves no receipt.
- The autopilot tick holds a PR and warns when it cannot read the review policy, train fill settings or bounce count, instead of guessing. A tick that fails after doing work still returns its partial report. The tick refuses to run when `round-autopilot.json` is unreadable, and so does wind-down.
- Assignment re-reads the tracker before it assigns and refuses closed issues. One unreadable issue no longer drops the whole candidate slate.
- A slot waiting on review no longer counts as stalled. Reclaiming it needs `--force`. Usage-limit waits are bound to the worker, account and assignment that created them, so a reused slot does not inherit an old wait or resume.
- Worker cleanup finds descendants of retained live processes before it closes a terminal, and refuses while any survive or cannot be read. Core and Orca reject an empty bare process array as evidence.
- `round watch` fails with a named target when an agent lookup fails, and when it cannot read the ledger it warns and leaves out its gate cues. `round wind-down` warns when it cannot read status.
- The review relay, train nudge and `worker train --plan` JSON always carry `conflicts` and `orderBlocked` (as `[]` when empty), keyed `pr`.

### Worker guard

- Persistent `git config include.*` and `includeIf.*` writes are refused. So are config files the guard cannot read (`-c include.path=`, `GIT_CONFIG*`, `HOME`, `XDG_CONFIG_HOME`, hidden `GIT_CONFIG_PARAMETERS`) under `git push` and every other subcommand that runs hooks.
- Writes of an alias that would run a refused command (`git config alias.*`, `gh alias set`, with `--shell`) are refused, with `gh alias import`. `gh api` writes to `/merges` or to a protected base ref, and the GraphQL `mergeBranch` and `updateRef` mutations, are refused too.
- Pushes from a worktree with broken or unreadable hook metadata (`pool-root`) stop with exit 4 and name the reinstall commands. A worktree not in the registry passes if it has no worker hook installed.
- Hook installs collapse duplicate rota entries and keep the one that already runs the current command, with its path. Your own hooks are untouched.

### Backlog and tracker

- A corrupt `status.json` is refused (and kept) instead of being replaced by an empty document, which used to erase every other active entry on `work start`.
- Fenced examples are literal in `## Touches`, `## Capabilities`, `## Files`, `## Pointers`, `## Change` and Try it. Finding appends keep fenced `## Acceptance` examples and insert before the real section.
- Jira, Linear and It's a Plan refuse issue keys from another project or team, and comment edits require the comment to belong to the given issue. Linear reads and lists include more than 50 labels.
- A GitLab not-planned close sets the `not-planned` label, and a completed close removes it. If label removal fails, the issue stays open.
- Issue titles read the same in item reads and the review queue: `*` and trailing periods removed, blank shown as `(untitled)`.
- `rota glossary read` matches aliases, and `rota glossary write --not` replaces the Not list. `rota knowledge rename-topic` ignores headings in code fences. External knowledge handles wrapped stamps. `knowledge rm --external` drops the removed bullet's hits.
- `rota migrate` refuses to run (exit 5, with the path) when a source detail, proof, design, plan, milestone or slice file cannot be read.
- `rota migrate labels` reports `planned` in its JSON. It no longer reports `changed` for a preview.

### CLI and doctor

- `rota doctor` reports an unobservable subject (tracker down, no process table, host down) as `warn` with a retry hint, not `skip`. In a linked worktree it reads the shared registry from the main checkout, and it checks Stop and guard hooks per account.
- `release.versionFile` must name a known manifest file name, or detection exits 3. A bare `VERSION` is plain.
- `rota release changelog` also refuses a leftover `## [Unreleased]` heading.
- `rota skills install` keeps a root's recorded stub or full mode, as `update` does. `--stub` is the default only for fresh roots.
- `rota work start` stops on edits to `*.xcodeproj/project.pbxproj` and leaves the dirty tree untouched.
- Typed JSON state reads reject invalid UTF-8. A blank global config reads as an empty object. `rota config check` and `rota doctor` check stored values with the rules `config set` uses. Count thresholds cap at 2^30.
- `rota plan validate-docs` exits 5 with the OS cause on a read failure. A missing plan still exits 3.
- `rota labels sync` and `rota migrate labels` exit 4 with `blockedBy: backend` on the file backend, where they exited 3.

### Exit codes

- `round assign` of a closed issue exits 4 (was 3). An unknown Core delivery exits 5 (was 6) and keeps its result data.
- Debug-counter verbs refuse a detached HEAD with exit 4. `limit watch` stops with exit 5 on an unreadable `keepalive.json`. `round accept --issues` with a bad list exits 2 before any lookup.
- `round summary` warns and exits 0 on an unreadable gate audit, where it exited 70.

### Tests and tooling

- Many internal refactors: shared helpers for Markdown fences, bullet edits and list parsing, and fixture builders for the smoke suite. Smoke and Go test isolation keep Go paths, and cleanup after a gate is stricter.

### Stats

327 commits, 825 files changed, +22810 −6992 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.40.0...v0.41.0

## v0.40.0 — 2026-12-13

`rota plan split` turns a plan task into a child issue, merges hold when their readiness inputs cannot be read, and worker cleanup refuses to kill what it cannot see.

### New

- `rota plan split <key> --task <Tn> [--child <ID>]` files one plan task as a child issue, or links an existing one. Running it again adopts the child it already filed instead of filing a second. It needs the issue backend and an open parent labelled `partial-slice`.
- New machine key `orchestrator.contextGuard`: `block` (default) makes the orchestrator's Stop hook ask for a handoff once per context crossing; `rota config set orchestrator.contextGuard off` turns the block off.

### Gate and landing

- A PR is held, not merged, when a merge readiness input fails to read. Every gate re-read of a PR checks its state, base and branch again, and ship verdict checks are pinned to the selected PR and head.
- Train previews probe every pair of PRs for Git conflicts, including PRs that touch disjoint paths. Train failures are diagnosed from the per-command verify results.
- The gate snapshot refuses torn acceptance and proof notes. Readiness footprints count rename sources. Landing-freeze repairs accept tracker keys.

### Rounds and workers

- Park re-reads HEAD before it switches a worktree to its park branch, and a queued PR skips Park when the slot has changed hands. Transfers reserve the receiver before they move work.
- Worker cleanup fails closed: when the host cannot list a worker's descendant processes, the kill is refused. Status and watch reads still work. Herdr descendants are observed before cleanup, and a Core worker that exits at startup records empty process evidence.
- The watch and `round status` name the head and a failed gate. Repeated train nudges are quieter, and a nudge is dropped only when a gate holds every PR in it.
- Review reuse needs recorded coverage, not one PASS verdict. A review relay records the slot's open PR.
- Orchestrator context handoffs complete across a crossing. Codex worktrees are trusted through an inline table, so dotted paths survive.

### Backlog and tracker

- Fenced code examples no longer count as real content in item sections, Try it steps, acceptance criteria or plan checks. One Markdown fence scanner serves every body reader.
- Note document edits and note-backed design creates run under a lock. Itsaplan edits check for missing labels first. Decision counts stay inside their displayed topic.

### CLI and doctor

- An explicit global flag keeps its value for the whole verb when it is repeated. Diff path lists stay repository-wide when run from a subdirectory.
- `rota doctor` now fails its `skills` check (exit 1) when it cannot read the installed skills, where it used to skip them. Disk warnings keep the census diagnostics. Dependency sharing is refused after a lockfile read error. Session hook decisions are written together with their state.

### Tests and tooling

- Test setup ignores Git config from the inherited environment, and a check keeps the Go and shell Git isolation lists in step.

### Stats

88 commits, 293 files changed, +7468 −1828 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.39.6...v0.40.0

## v0.39.6 — 2026-12-11

The worker guard closes the remaining ways to hide a merge or force push, crashed Core workers can be reclaimed, and the file and issue backends follow one set of create, edit and complete rules.

### Worker guard

- Merge refusals now cover hidden words in gh, glab and `rota tracker call`: a subcommand or endpoint built from an expansion, an unquoted expansion anywhere in an api call (`gh api repos/o/r/pulls/$N`), and any api call to a merge or merge-train path with hidden `--input`, `-f` or `-X` values. Quote read options such as `--jq "$Q"`; the refusal says so.
- Brace groups and globs that can expand to `gh`, `glab` or `rota` are refused in any position, also behind wrappers the guard does not unwrap (`strace {gh,pr} merge 12`). Letter sequences (`{a..c}`) and a bare `*` or `??` after a program the guard does not know are refused too; `ls *`, `mkdir d/{a,b}` and `go test ./internal/{hook,shlex}/...` still pass.
- `xargs -I -`, `parallel -i-` and other lone-dash replacement strings can no longer hide a force push.
- Push base and force rules live in one function, and workers get a worktree-local pre-push hook that enforces them.

### Rounds and workers

- `rota round architecture --skip --note <text>` skips a due architecture review and records why.
- A crashed Core worker whose terminal is finished now reads as gone, so reclaim runs.
- Bundle members count toward `round.batch`, and `--take-over` applies to them.
- `round summary` counts PRs merged outside a gate: reconcile and queue write the same merged park row as wind-down.
- A tmux worker whose Enter was lost gets its brief resubmitted once, not pasted twice. A failed pane capture no longer reads as a finished turn.
- Shared dependency links are all or nothing: when a later link fails, the earlier ones are removed and env setup runs.
- Train diagnosis, transfer relays, freed-slot cleanup and quota refusals each follow one rule.

### Backlog and tracker

- The file backend refuses `item complete --reason blocked` (exit 2): it never closes an item as blocked. Issues keeps a blocked item open, as before.
- Create, closed-item and body-edit rules are the same on File, Issues and Umbrella. A bad `Repos: a,b` line now exits 2 (was 3).
- Repeated acceptance edits keep sibling sections.
- Tracker calls cancelled by the user exit 130 (was 70), and Linear edits check field size before they write.
- Bug-report redaction keeps argument boundaries, so a secret with spaces (`--token "a b"`, `API_TOKEN=a b`) is hidden whole.

### Knowledge

- `knowledge query` hides undated deprecated bullets, as path recall does.
- Glossary rewrites keep unparsed lines byte for byte, and external knowledge stops warning about stray files that are only indexed.

### Tests and tooling

- Gate scripts set `PYTHONDONTWRITEBYTECODE`, and shell fixtures ignore the user's global and system Git config.
- Reap keeps worktrees that hold ignored files.

### Upgrade note

- Worker slots now install a worktree-local pre-push hook. This turns on Git `extensions.worktreeConfig` and sets a per-worktree `core.hooksPath`. A repository that uses a shared `core.worktree` or `core.bare=true` must move that setting first.

### Output and exit-code changes

- Exit 2: `item complete --reason blocked` on the file backend; an umbrella `Repos:` line naming several repositories (was 3); a blank `design put` or `plan put` body (was 0); a malformed file-backend milestone field (was 3); invalid, duplicate or empty roster and support names in `config set` (was 0).
- Exit 3: claiming a closed file-backend item (was 0); issue-backend `plan add --design` when the design note is missing (was 0).
- Exit 4: a bad date in `knowledge amend --external --date` (was 2).
- Exit 5: a verb that resolves a worker's base with an unreadable slot registry (was a silent fallback to the project base). Read-only `layout` now tolerates a corrupt registry (was 5).
- Exit 124: a worker command that is cancelled or times out before it starts (was 127).
- Exit 130: a cancelled tracker call (was 70).
- `config show round.commands.<harness>` for one layer now works (was 3).
- Failure envelopes keep `blockedBy` and `changed`, so a verb that wrote something before it failed (`item complete`, `milestone put`, `skills update`) says so in its JSON. `skills install/update` gain an `unavailable` list.
- `round architecture --json` gains `skipAt`, `skipNote` and `skipped`. `worker done` gains `--final-slice`.
- Issue-backend item plans point at designs as `note:<ID>:design` (was `note:design`). Ledger `detail` must be a JSON object. Glob patterns with `.` or `..` segments are refused.
- Cross-harness review markers carry `harness=<name>`, and report delivery posts the newest record per harness.

## Stats
189 commits, 591 files changed, +14068 −5136 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.39.5...v0.39.6

## v0.39.5 — 2026-12-08

The terminal UI is gone, the worker guard catches git calls with a hidden program or hidden arguments, and the config verbs now agree with the readers.

### Breaking: the terminal UI is gone

The skills are rota's entry point, so the interactive terminal UI is removed. Every core verb keeps its text and `--json` output.

- Bare `rota` no longer opens a command palette. It exits 2 "missing command" in every environment, and it no longer meets the stale-config gate (was exit 4).
- `--ui` is gone from every verb: it is now an unknown flag (exit 2).
- `rota config edit` is gone: it is now an unknown command (exit 2; it was exit 4 off a terminal). Use `rota config set`, and the new `rota config unset` to remove a key.
- The round status screen and its browser opener are gone. Plain `rota round status` keeps its text and JSON output and now includes the support queue with waiting, active and unknown claim states. Live quota burn and per-slot PR titles leave with the screen; `rota round summary` keeps the completed-round quota share.

### Config

- `rota config unset` removes a key in any scope and leaves the files untouched when there is nothing to remove.
- `config set` agrees with the readers on three keys, and `config check` reports more of the values `config set` would refuse. Layer validation and choice ownership are fixed.
- `round.role` in the global config is now ignored on read and dropped on save. Move it per project with `rota config set --local round.role <role>`.
- `rota init` reports every config change it makes. In consumer projects the managed AGENTS.md block no longer names rota's source paths: skill text comes from the installed binary, and skill problems go upstream through `/rota-bugreport`.

### Worker guard

- A git call whose program name comes from an expansion (`$(echo git) push`, `x=git; $x push`) is judged as `git push`.
- Denied when they hide what git runs: an expanded subcommand with no visible arguments, xargs input that supplies the program or its arguments, `sh -c` / `bash -c` scripts that run git on positional parameters, `parallel`, `find -exec` / `-execdir` / `-ok` / `-okdir`, `-c alias.*` and config includes.
- Ambiguous ANSI-C quotes, and escaped ANSI-C words after an earlier parse error, are refused; locale quotes are read as quotes.
- Two ordinary lines are now refused too: `git push "$REMOTE" <branch>` and `bash -c 'cd "$1" && git status' _ dir`.

### Rounds and workers

- A tmux socket connection failure reads as unverifiable, and the unverifiable reason stays beside standing worker events.
- Bounce heads are deduplicated by one rule across stores, and `round bounce` resolves the bounced PR once.
- Wind-down stops the item clock when it parks an unstarted item.
- Transfer and rebuilt briefs use the same fields as `assign`; `round transfer` validates worker flags before it reads round state.
- OpenCode workers on hosts that cannot run them are refused before the session is torn down.
- A Claude quota window reads as stale after its reset time. Gate and done build the citable relay set in one place, and relay numbers survive a confirmed-unsent Core retry.

### Tracker and backlog

- GitHub PR body, base and assignee writes go through REST, and the PR body read-back normalizes line endings.
- Item-body section headings match the same way for readers and writers.
- Proof notes lock by the resolved item, not the typed spelling. `plan check` numbers only trusted decision comments and names decisions dropped by a failed access lookup.
- Refactor age and reset work on the issue backend, and refactor pressure counts by one rule on close and reopen.
- The CLI verbs that spelled `origin` read `git.remote`. Knowledge bad-text refusals and external clone refusals carry exit-4 data.
- The frozen gate-policy migration tables are deleted.

### Output and exit-code changes

- On the issue backend, `refactor age --json` reports `{closed}` in place of `{features, bugs}`, and exits 5 when the tracker count is unavailable.
- `ship pr-merge` failure ids drop their type prefix; umbrella failures carry the repository name.
- A batch `item create` that fails after creating an item lists it in `data.items` with `changed: true`.
- Exit 2 (was 1): an unknown `milestone add --kind`, and `skills install/update --stub --full`. More invalid enum values in `config set` exit 2.
- Exit 5: a stored `review.fileDeferred` that is not valid, and a non-boolean `issues.autoCreateLabel`.
- Exit 4 before anything runs: a non-string entry in `test.refs`.
- Completing an already archived file-mode item is a no-op (exit 0, was 3).
- `config show --json` reports `orchestrator.escalateIssue` as type `issue` (was `int`), since the key also takes tracker keys such as `PROJ-123`.
- Worker slots in `.rota/workers.json` carry a new `relaySeq` field, so relay numbers count across a slot and its queued PRs within one session.

## Stats
106 commits, 335 files changed, +6118 −12906 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.39.4...v0.39.5

## v0.39.4 — 2026-12-07

Trusted proof notes, a stricter worker push guard, and retry-safe tracker and transfer steps.

### Proof and acceptance notes

- Proof and acceptance notes count only from the current user or an author with push access, as PR verdicts already did. `item complete`, `ship merge` and `worker done` name an untrusted author in the refusal; notes rota wrote read as before.
- A re-run PASS now restores a proof that a FAIL withdrew at the same commit.

### Worker guard

- Pushes to `heads/<base>` (`HEAD:heads/main`) are denied like `refs/heads/<base>`, and `env -S` / `--split-string` scripts are judged as the command they run.
- A refspec with no destination is checked against the remote's push mapping, a later `--no-X` wins in the flag parse, and exported `GIT_DIR` / `GIT_CONFIG*` variables carry to later git calls.

### Rounds and landing

- A half-done `round transfer` can run again, and a transfer routes the receiver's base and tag as `assign` does. `round return` and `round reclaim` restart the item clock; `round pick` finishes its last steps on a retry.
- The train verdict cache keys each tier by its command list, a train re-verifies a landed base in full when the forge tree differs, and the train culprit matches by exact slot name (`w1` is no longer blamed for `w12`).
- `ship pr-merge` reports a merged PR with its SHA and the items it closed and failed to close (`merged: true`, `failed`, `changed: true`). It exits 1 in that case; before, it exited with the close error's own code.
- The autopilot tick keeps its merge state when a later phase fails, and a lock timeout inside a landing no longer reads as a busy land lock.
- The gate and train refuse a `test.e2e`, `test.ciChecks`, `test.docs` or `test.small` that is not a list of strings, as they already did for `test.full`.

### Workers and hosts

- tmux confirms that a brief was picked up only from a pane change after the submit, so a paste chip alone no longer counts.
- Pane sentinel scanning is linear, so long pane reads no longer slow the watch quadratically.
- A dismissed usage-limit line is judged again on a newer meter reading. `worker wait` no longer panics on a stale-handle resubscribe, and the tmux and Herdr Core boot waits stop when their context is cancelled.

### Refusals and exit codes

- Parking a slot refuses with exit 4 (`blockedBy: merge-in-progress` or `gate-running`) while a merge or gate runs; `round reclaim` checks before it stops the session.
- A pending-decision item is refused as a bundle member (exit 4, `blockedBy: human decision`). Adoption refuses only on a blocking overlap; a warning-only overlap no longer needs `--accept-overlap`.
- An invalid `ship.mergeApprovalPaths` glob exits 2 when the merge policy is read.

### Fixes

- `item create` and migrate keep the new issue id when a later step fails, so a retry does not file a duplicate.
- Inferred footprints keep dot-prefixed paths such as `.github/`. Strict config reads reject invalid UTF-8, and approval and shared-path globs are validated on write and read.
- Review-cross reports carry the reviewer harness, so a recovered report can satisfy cross coverage.
- Config screen writes go through the same guards as `rota config set` and send machine keys to `config.local.json`. Isolated and sandboxed environments drop `OPENCODE_CONFIG_DIR`.
- A bundle promotion no longer rewrites the slot's `issue` field; the slot is found by the item it holds.

### Skills

- `/rota-refactor` adds a parity lens (the rules each side of a seam implements, compared across explorer slices), fixed explorer slices with read and target coverage, and a resume from the last run's Not-checked list.

## Stats
69 commits, 192 files changed, +3692 −635 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.39.3...v0.39.4

## v0.39.3 — 2026-12-06

Stricter worker push guard, exit-5 for bad hand-edited settings, and safer queued PR transfers.

### Worker guard

The guard closes more routes by which a bare push could reach a shared branch:

- It reads the push target from `remote.<name>.push`, `push.default`, `branch.<name>.merge` with no fetch mapping and mirror mode (`remote.<name>.mirror`; a bare key reads as true). Per-call `-c` pairs, includes and `GIT_CONFIG*` variables that could move the target are refused outright. An unreadable `--repo` value counts as any remote.
- Forced pushes, HEAD pushes and branch rewrites under `--git-dir` or `GIT_DIR` are refused, since the cwd branch is not the one git acts on. Remote names with a slash are read correctly.
- Abbreviated long options (`--mirr`, `--forc`), `--no-<option>` negations and the value of `--recurse-submodules` no longer skip the rules. An ambiguous prefix counts as every option it could mean.
- `enqueuePullRequest` through `rota tracker call` is refused like a merge, and `<<` inside `${...}` no longer opens a false here-document.

### Exit codes

- A bad `limits.resumePrompt`, `orchestrator.escalateIssue` or `orchestrator.restartPrompt` exits 5 with a next step instead of exit 70.
- A busy connection lock is its own tracker error and exits 6 (retryable) everywhere, including `escalate check` and issue migration. Tracker verbs map a raw unreadable-file error to exit 5 instead of 70.
- An interrupted `worker gate` verification exits 130 and records no failure verdict.

### Fixes

- `rota round transfer` resumes a queued PR transfer when the receiver already has the branch checked out.
- Review routing reuses the same-commit quality partner, a relay carries both failing core reviews, and recovered reports are filtered against the forge head before a bounce.
- Herdr Core treats the startup notice as a banner only when it opens its own line.
- Knowledge: fenced text stays out of bullet scans, and an external retitle refuses a title already taken in the topic family.
- Comments on Jira, Linear and Itsaplan are never trusted by author name, since that name is a shared display name there. Only GitHub authors count.
- The fast smoke tier runs a changed section once.

### Internal

`lint-verbs` fails on stale ALLOWED entries. Test builds fail when a verb drops data on exit 5 outside the known cases.

## Stats
50 commits, 82 files changed, +2038 −179 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.39.2...v0.39.3

## v0.39.2 — 2026-12-05

Hardened worker push guard, adoption of orphaned round PRs, and reuse of a clean full gate at wind-down.

### Rounds

- `rota round assign --accept-open-pr` adopts an open round PR whose slot or claim is gone, and `transfer` rebuilds from a reaped or released owner.
- Wind-down reuses a clean full verification of the current base instead of running the gate again (`data.verifyReused`; `--reverify` forces a fresh run). The new `rota worker verified --base` looks up that record (exit 3 on a miss). A train records verification for the prefix it actually landed.
- Wind-down keeps tracker claims when it cannot open the tracker. A detached, prunable worktree with unmerged commits is held instead of pruned.
- The review relay drops FAIL verdicts for superseded heads, and spec and quality verdicts at one sha combine in either order.

### Worker guard

The guard that stops workers from pushing to shared branches is much stricter:

- It refuses `push --all`, a bare push to the base branch, a bare push under `--git-dir`, and forced pushes from a directory it cannot resolve. Every current-branch read fails closed.
- Workers can no longer merge through `rota tracker call` or `glab`.
- Shell parsing reads here-documents, `${...}` and `[...]` the way bash does. Text the scan cannot prove safe is refused, and rota flag values count as data unless rota executes them.

- `rota init umbrella` runs init's finishing steps and refuses an uninitialized home directory unless `--force` is given.

### Fixes

- Exit codes: a corrupt `projects.json`, project config or settings file is refused with one next step instead of being overwritten or reported as a rota bug (exit 70). An invalid stored `limits.mode` exits 5, and `config set limits.mode` refuses a bad value (exit 2). Connection verbs exit 5 for unreadable state and 6 for a lock timeout, interrupted operations exit 130, and update failures of unreadable documents report as unavailable (exit 5).
- `rota ship pr --items` no longer writes `Closes #0` for key-based trackers. `ship undo` refuses merges that are not on the base.
- `rota release publish --draft` refuses to turn a published release back into a draft. Changelog sections land after the intro.
- Jira Cloud descriptions stay intact on field-only edits, and key-based trackers can update their own item reports.
- Herdr Core sends follow the startup-notice rule, and Claude's prompt suggestion under a startup notice is accepted.
- The registry is not rewritten when an update changes nothing. Managed-block writes to the instructions file are serialized.
- Knowledge: external add checks titles across a split topic family, split keeps topic prose, and a stamp must sit on one line of a wrapped bullet.

### Internal

Cleanup across `internal/worker`, `internal/cli`, host and foundations helpers. Test-only entry points were deleted, the escalation fallback is shared between keepalive and limits, and the verb lint now covers every skill and doc page.

### Upgrade notes

- `test ledger check` now rejects exclusions that name a subtest (`Parent/sub`). Replace them with the top-level test name.
- `round.adoptPattern` is matched with path globs, so `**` and a trailing `/` now match recursively. Check that your pattern adopts only what you expect.
- Handoff counters in the old top-level format are no longer read.

## Stats
110 commits, 496 files changed, +10247 −3407 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.39.1...v0.39.2

## v0.39.1 — 2026-12-04

Rounds and workers recover more cleanly, damaged state files are refused instead of overwritten, and knowledge harvest marks several comments at once.

### New

- **Batch harvest marks.** `knowledge harvest --mark` takes several comment ids, and `--mark-all` marks every comment the listing shows. Each issue gets one mark comment (#4563).
- **Release notes coverage warning.** `release notes --from commits` warns when most commits fall in Other, and `--json` reports `unbucketed`, `other` and `total`. `/rota-release` then marks no bump type as recommended and asks you to choose (#4566).
- **`round assign --accept-needs-human`** assigns an issue labelled `needs-human`; the label is cleared once a slot takes the issue (#4528).

### Changed

- **Rounds and takeovers.** `round assign --take-over` takes an issue back from the support machine (#4523) and accepts any open claim for `--reclaim-stale` (#4524). `round support offer --withdraw` releases the support claim (#4565). `round transfer` skips a queued PR that is already merged or closed (#4561), and assign-ahead tries the next item after an item refusal (#4465).
- **Workers and hosts.** Dispatch tolerates harness startup notices (#4564). Workers stop chasing the base after green proof (#4539). herdr-core panes are detected, and tmux targets sessions and windows by exact name (#4474, #4470). Orca boot pane exits fail fast, and pre-input failures report "not submitted" (#4615, #4472).
- **Reap and processes.** On Linux, `reap --apply` re-reads `/proc` before every removal, so newly opened temp entries are kept (#4594). Process kills check process identity first, so a recycled pid is never killed (#4616). Reap keeps the installed rota's skill trees (#4469).
- **Safer file writes.** Corrupt `counters.json`, debug sessions, `issue-map.json` and `repos.json` are refused instead of overwritten (#4440, #4597, #4660). Project symlinks must stay inside the project, and user files keep their links and modes on rewrite (#4438). `repos.json` writes are locked (#4427), and a torn trailing line is repaired before an append (#4439).
- **Knowledge.** Pending contradictions survive identity edits (#4608), knowledge hits are serialized with bullet edits (#4607), and glossary term names are checked before a write (#4446).
- **Skills.** The skill cache is keyed by version and digest (#4462). `skills status` reports unmanaged paths (#4457), and the manifest is checked under the root lock (#4461).
- Large internal cleanup: shared helpers for launch scanning, worker accounts, XDG lookups, git ancestry and worktree parsing; dead forge and backlog code removed.
- Exit codes and JSON for scripts:
  - `repo add` and `repo rm` exit 5 on a corrupt `repos.json` (they exited 70 and 3), and 6 when the registry lock times out (#4660, #4427).
  - `knowledge harvest --mark` with an unknown id exits 3 after it marks the other ids, and keeps the batch `data` (#4563).
  - `migrate` exits 5 on a corrupt `issue-map.json` instead of overwriting it (#4597).
  - Every unreadable knowledge source is reported for exit 5 (#4448). Corrupt counter and debug session writes, and refused symlink writes (hook install included), exit 5.
  - Plain `round assign` refuses an issue held by `needs-human`, `needs-info` or an open-source-PR deferred finding (exit 4).
  - Orca and herdr-core dispatch failures before input is sent exit 6 (retryable), not 5.
  - `plan check` reads acceptance criteria from the issue body only; criteria kept only in a design note now fail (exit 1). Move them into the issue's `Acceptance` section with `item section set`.
  - Renames onto an invalid target and invalid glossary names exit 4.
  - `debug counter inc-cycle` is removed, and `debug counter show` drops `hypothesisCycles`. `summary.failedFixes` and the `ship finish` learning prompt count failed debug verdicts.
  - `decisions topics` and `stats` add a `decisions` count, and `bullets` counts decisions.
  - `item release` adds a nullable `reason`. The landing-lock holder file is JSON; a legacy text holder blocks every slot.
  - Trailing-slash globs (`dir/`) match the directory recursively, in knowledge path scopes and change classification.

### Stats

197 commits, 574 files changed, +13579 −4544 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.39.0...v0.39.1

## v0.39.0 — 2026-11-27

Refactor reviews gain a less-code lens, on-hold issues stay out of work selection, and landing and cleanup get safer when a step fails.

### New

- **Less-code lens in `/rota-refactor`.** The exploration pass also looks for code to delete or shrink, under the same 8 to 12 finding cap. Each finding gets an impact tier (must, should, nice) with an `If skipped:` line and a net line estimate. Small findings (20 lines or fewer, no design choice) are batched per package directory, at most 10 per issue (#4379).
- **On-hold issues stay out of work selection.** An issue labelled `on-hold` (new key `issues.labels.onHold`) is no candidate for a round, and `round assign` refuses it (exit 4). The terminal backlog browser and `backlog --json` keep its hold marker (#4261).

### Changed

- **Landing.** When the fetch after a forge merge fails, `worker gate` tries it three times, then reports `merged-remotely` instead of `check-broke`. The merge gets one ledger entry and the usual item bookkeeping (#4305). A renamed file counts under both names for merge approval in `ship merge`, `ship pr-merge`, `worker gate` and `worker train`. Fork PRs are no longer adopted as a slot's unrecorded PR.
- **`rota reap`.** The preview reads the process table once and prints progress on stderr; `--apply` still checks each entry before it deletes it (#4287). Tab and skill-cache removal stay fail-closed: old skill versions are kept while this repository's round lease may still use them.
- **Releases and plans.** `release milestone-check` counts uncovered plan criteria in its `check:` line, also below three features, counting closed features and every sub-repo; `--json` lists them as `data.check.uncoveredIds`. It still only warns (#4304). `plan check` reads acceptance ids from the design note when the issue body has none (#4302).
- **Ship and config.** `ship pr --items` no longer adds `Closes #N` for an issue the body already names in a `Refs #N` line (#4301). The repo config drift check ignores the `branch.<name>.remote` and `.merge` keys git writes itself (#4286).
- **Tests.** Isolated test runs keep the pnpm store at its real path through `pnpm_config_store_dir`, like the Go caches (#4303).
- **Knowledge and doctor.** `knowledge replace` and bullet moves refuse a title that already exists in the topic. Milestone creation refuses to overwrite an existing detail file. Doctor reports unreadable external topics, and its cleanup hints only name commands that can run.
- Review views and change classification all use the PR's base and its integration-fix boundary; review issue references accept tracker keys such as `PROJ-12`. Map indexes and stale reports key subsystems by file name.
- Large internal cleanup: one seam each for branch PR lookup, footprints, process reads and terminal key decoding.
- Exit codes and JSON for scripts:
  - Unreadable knowledge, map and other user source files exit 5; some used to succeed with partial results.
  - `knowledge replace` and bullet moves onto an existing title, and a whitespace-only `knowledge add` title, exit 4.
  - `knowledge tier get/set` exit 3 on an unknown title and 4 on an ambiguous one, and print the stored title.
  - File-mode milestone creation over an existing detail file exits 4.
  - `plan check` exits 1 on a plan with neither acceptance ids nor tasks.
  - GitHub merge approval exits 5 at the 3,000-file API limit.
  - Explicit review package ranges that are empty exit 3 again.
  - `worker gate` reports `merged-remotely` after a confirmed forge merge whose fetch failed (still exit 1).
  - `reap` has a `--prunable` flag (with `--kind worktree`); `release close` reports `changed` from writes that succeeded.

### Stats

216 commits, 465 files changed, +9374 −3304 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.38.0...v0.39.0

## v0.38.0 — 2026-11-23

Autopilot gives done slots their next issue before it lands their PRs, manual assigns no longer wait for a slot's own gate, and train retries reuse a green rerun.

### New

- **Assign-ahead in the autopilot tick.** A done slot whose PR lands in this tick gets its next issue first, before the gate starts; the PR then lands from the review list. With `round.reviewLoop: auto`, a queued PR that fails the gate (`stale`, `provenance-fail`, `verify-failed`, `vacuous-tests`) restarts as a follow-up on a free slot, with the verdict in its brief (#4247).
- **Assign a done slot during its own gate.** `rota round assign` can give a done slot new work while a gate or train holds its PR; the PR moves to the review list first. Trains now land each member by its verified PR and head, so an assign mid-train never changes what lands (#4248).
- **Review depth measures against the PR's base.** `rota review depth` diffs a branch against its open PR's base (a milestone branch, say) instead of the default branch, and prints a `REVIEW-BASE` line (#4242).
- **`rota setup` offers `test.slots`** at the roster size with the other global defaults, and writes it only on yes or `--save-global` (#4241, #4245).

### Changed

- A train retried after a `FLAKY` verdict reuses the green rerun of the red tier when base and heads are unchanged, instead of re-running the full verify (#4244).
- `rota round assign` without `--agent` skips slots a running gate or train holds when another free slot exists (#4246).
- `rota worker dispatch --relay --pr N` accepts the target slot's own PR. When another slot holds the PR, the refusal names the dispatch command to use (#4243).
- rota-orchestrate: *Before the gate* now describes the acceptance check the gate runs (marks on the closing issue; the PR body is not read for it), and a held item is recorded as a `## Depends on` section naming `#<PR>`; it stays out of candidates until that PR merges (#4256, #4257).
- Exit codes and JSON for scripts:
  - A failed flake-ledger write in a train is a warning, not exit 70.
  - `rota review depth --json` adds `baseSource` (`pr` or `default`).
  - `rota round tick --json` can list a `needsYou` item of kind `assign-ahead`.

### Stats

34 commits, 48 files changed, +2179 −184 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.37.0...v0.38.0

## v0.37.0 — 2026-11-23

Faster, safer merge trains, tmux workers that get past startup dialogs, and a large internal cleanup.

### New

- **Narrower train re-runs.** With `test.rerunCheck` set (a command template with `{check}`), a train that goes red re-runs and bisects only the failing check rather than the whole gate. For this to work, the gate log must print `FAIL <check> (exit N)` lines. `test.goCheck` (default `gotest`) names the Go check, so a red Go check can narrow further to the failing tests.
- **Smoke section numbers.** The new `test.smokeSectionsDir` key lets `rota round assign` reserve the next free smoke section number for an issue that needs one, and the brief tells the worker which number it got. The key is empty by default, which turns reservation off. Before, rota reserved numbers in `test/sections` without asking. To keep that behaviour, run `rota config set test.smokeSectionsDir test/sections`.
- **`rota init` seeds `test.slots`** from the roster size when the global value is unset, so the workers of a round do not queue on one test slot. `rota doctor` warns when a round still shares a single slot. `rota setup` does not seed it yet (#4241).
- **tmux workers answer startup dialogs.** The boot wait clears a trust or startup dialog up to twice. A pane that stays stuck reports the dialog by name instead of a generic boot timeout.
- **`rota reap` cleans leaked system temp dirs** through a new `systmp` kind. On hosts without `/proc`, reap and doctor read the process table through `lsof`.

### Changed

- **Manual gates and trains refuse while an autopilot watch is armed.** The tick trains reviewed PRs itself, so a hand-started `worker gate` or `worker train` would race it. Pass `--ignore-autopilot` to override.
- The autopilot watch exits when `round.roster` changes, so a new roster takes effect on the next arm.
- The `--since` review package leaves base-merge changes out of its diff. It also refuses a local head that differs from an existing `origin/<branch>`. Before, that mismatch was caught only at `verdict add`, after the review had run.
- `rota release changelog` refuses to write while an `Unreleased` block is left over.
- `rota config` warns when a list in the local config hides values from the global config.
- `rota skills status` lists agents it cannot install for, and doctor reads the same wanted-skills digest.
- Exit-code changes for scripts:
  - Manual `worker gate`/`train` under an armed autopilot exit 4 with `blockedBy: autopilot-armed`.
  - A leftover `Unreleased` block makes `release changelog` exit 3.
  - Review packaging exits 3 on a head that does not match `origin/<branch>`.
  - `knowledge add`/`amend`/`replace` exit 4 on text that spans more than one line or contains `-->`.
  - An ambiguous `knowledge rename-topic` title exits 4.
  - A failed proof save exits 5.
  - A failed projects registry move and a failed blame in `backlog stale --kind knowledge` now exit 70 instead of passing in silence.
- New JSON fields:
  - `testSlotsSeeded` in the `rota init` output.
  - `logPath` and `saved` in `proof record` output.
  - `autopilot` in the round-watch marker.

### Fixed

- Done detection finds a `ROTA-DONE` line that wrapped or scrolled deep in the pane, and says why when none matched.
- Resetting a slot onto a milestone branch ignores commits already merged into the base, and reuses an existing task branch.
- The gate retries JS runner failures and rota test-lock output as infrastructure flakes, and starts large Go packages alongside the other checks.
- The projects registry migration runs under the lock and reports a failed move.

### Internal

Ongoing deepening work: item-ID grammar moved to `internal/itemid`, bullet title and marker handling consolidated in `bulletfmt`, a single `issues.source` resolver, typed debug-counter readers, a split worker guard, and fewer exported test-only helpers. The contract docs, knowledge file and project map are restamped.

## Stats
155 commits, 461 files changed, +10675 −4136 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.36.1...v0.37.0

## v0.36.1 — 2026-11-20

Safer worker and host handling, stricter doctor checks, and a large round of internal cleanup.

## Fixed

- **Doctor fails on bad state.** `rota doctor` now fails on config values that do not parse and on a corrupt workers registry, instead of passing over them. It also fails the Codex line when herdr is missing on a herdr host.
- **Overlap checks name files.** `rota round assign` refuses on an exact file clash; two issues that share only a directory now warn instead (unless `round.scopeOverlap` is `block`). Refusals list the clashing files.
- **Process cleanup fails closed.** Core kill refuses when it has no process evidence, train runs are signalled only while their start time still matches, and Core and Orca share one process-evidence store.
- **Worker sends and relays.**
  - tmux reports session and send-keys failures at launch, and returns the window handle so it can be reaped.
  - Orca no longer treats a leftover brief on the prompt as a human draft.
  - A relay is logged against the queued PR its body names.
  - `worker done` reports every PR-body refusal the gate would raise.
- **Usage meter.**
  - The Claude usage fetch now sits behind the harness quota seam.
  - An account with no `configDir` is still metered from `~/.claude`.
  - Each read keeps its own time budget, and a read rota cancels itself writes no backoff into the shared cache.
- **Trackers.** Label names are matched by one rule per tracker. `issues.autoCreateLabel` is honoured on Linear and It's a Plan edits. An unknown forge is read-only and refuses every write.
- **Environment.** `CLAUDE_CONFIG_DIR` and `CODEX_HOME` are scrubbed from test and worker environments and kept out of the shell prefix file.
- **Skills.** `skills update`, `status` and `uninstall` refuse a corrupt manifest (exit 5) instead of reading it as absent; `skills install` still repairs it.

## Changed

- Verdict output names a finding's blocking override, and `--help` explains verdict bodies and combined results.
- The fast test tier reads one path-to-check table, so doclint's own scripts now queue the docs check.

## Contract changes

- JSON: `skills links` adds `data.files[].siblings`; `verdict add` adds `combinedWhy` and `overrides`, and `verdict show` adds `overrides` (`title`, `severity`, `blocking`).
- PR references share one grammar: `!N` is accepted; forms like `12/foo`, `12?x` and scheme-less PR URLs are refused.
- Stricter input (exit 2): knowledge `--path` scopes with braces, empty segments or an embedded `**`; item titles that cannot round-trip through front matter (multiline, padded, bracket-wrapped); proof check or sha values containing ` · `.
- `rota doctor` exits 1 on the new failures above. A relay whose body names several queued PRs exits 4 until `--pr` picks one. Setting a local `autonomy.level` exits 5 when the project config is not an object.
- Recall receipts keep only `sessionId`, `updatedAt` and `recalledEntries`, and expire after seven days.

## Internal

About 70 refactors from the round-63 and round-64 architecture reviews:
- one owner each for PR references, proof rows, item front matter, issue-body edits and go test output parsing
- `planAssign` split into named phases
- the train's verify and bisect pulled into a testable seam
- temp-root ownership moved to `rotatree`
- test fakes unified across Go and Python

The project map, knowledge base and config were refreshed after round 64.

## Stats

102 commits, 433 files changed, +9268 −4441 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.36.0...v0.36.1

## v0.36.0 — 2026-11-18

A safer merge gate and worker guard, `rota round switch`, and a large cleanup of round, gate and tracker internals.

### New

- `rota round switch` moves a slot that hit a usage limit to another account or harness in place: it checkpoints, pushes and relaunches the worker. It refuses before the checkpoint when the move cannot work. If the relaunch fails after the checkpoint, the pushed checkpoint and the new account stay; rerun `rota round switch <slot> --account <new-account>` to resume.
- Integration trains accept `--on-fail stop` and `--no-verify`.
- The round summary reports full verifications and gate refusals.

### Fixed

- **Worker guard.** It now catches destructive git commands hidden in `$((…` bodies that Bash runs as command substitutions. It also reads the arguments of unknown programs, checks every `rg --pre`, and judges nested substitutions in the directory where they run. Prose flags of rota's own verbs no longer trigger false denials.
- **Merge gate and landing.**
  - The gate and the autopilot tick share one blocking rule.
  - A gate whose head cannot be resolved now refuses instead of judging verdicts against an empty head.
  - Local landing now has one owner across ship, gate, train, integration and stacks, and a failed post-merge read-back stops the gate instead of passing as success.
  - A red train re-runs once before it bisects.
  - A gate refusal lists every missing record at once.
- **Tracker comments.** An edited Jira or Linear comment is restored when its out-of-band store write fails. A Jira write whose old stored body cannot be read is refused instead of deleting that body.
- **Config.** Verbs read root and config through one cached lookup. `rota init` and `setup` drop that cache after writing config, so they no longer act on a stale `issues.source`.
- **Hooks.** SessionStart handoffs use the configured base again. Expired session state and its lock are swept together, and hit-buffer claims are rename-only.
- **Locks.** Lock sidecars are kept instead of unlinked, which closes a race where a newcomer could lock a fresh inode.
- **Other fixes.**
  - `round adopt` patterns are validated in one place.
  - Reap fails closed on a missing live-status report.
  - Landed slices release their claims.
  - Test-lock waiters are served in arrival order.

### Changed

- The merge gate (`internal/worker/gate.go`, about 2,700 lines) is split by stage around one run type. Gate and train result types moved to a new `internal/landing` package, and postgate no longer imports worker.
- Forge capabilities (`ClosingRefs`, `PRSetBody`) are declared once on `tracker.Forge`. Tracker REST dependencies are injected, and pane reading, dialog text and relay-delivery evidence each have one owner across host backends.
- Tests that touch config must import `internal/testiso` (enforced), and host-environment scrubbing has one source.
- Many test-only and dead exports were removed. The bullet grammars, the fields block and the symlink guard each have one implementation.

### Output and exit-code changes

- New JSON fields:
  - gate results and train culprits: `gaps`
  - `skills files`: `pairs` (its text output is now tab-separated path and source)
  - `hook install`: `guardReachesWorkers`
  - `round start`: `testAudit`
  - worker refusals: `blockedBy: "round worker"`
- `skills status` reports `unavailable: ["codex"]` when the Codex home is unknown.
- `doctor` warns when `round.trainMax` is set and `round.trainFillMinutes` is 0.
- Read failures now exit 70 instead of passing silently:
  - `backlog drift` when its history walk fails
  - `summary` when KNOWLEDGE, DECISIONS or ARCHIVE cannot be read
  - an unreadable file-backed item detail
- A failed local post-merge read-back is now `check-broke` (exit 1), not a pass.
- Test-lock acquisition can exit 6 after a 30-second queue-guard timeout.
- With Claude skill roots available and `HOME` unset, all-agent skill commands continue instead of exiting 3.
- Hook state seeds the nested `orchestratorHandoff` and `guardHandoff` records from the legacy top-level handoff counters, then writes only the nested form. Tools that read the hook state file directly should read the nested records.

### Stats

144 commits, 589 files changed, +17,929 −8,217 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.35.1...v0.36.0

## v0.35.1 — 2026-11-17

Worker-guard hardening, read errors that no longer vanish, and the round 62 cleanup sweep.

### Fixed

- **Worker guard.** Closes several ways a worker could still push the base or merge: stdin-fed shells (`bash -`, `/dev/stdin`, `/dev/fd/N`), busybox and toybox shell applets, `gh api graphql` merge mutations (any endpoint spelling, joined field flags, queries read from a file or variable), `git branch -f`/`-C` onto the base, `git push --prune`, and refspec globs or brace expansion. (#3530, #3531, #3580)
- **Read errors surface.** Knowledge read paths, ship undo planning, umbrella init and config fill used to treat a failed read as "absent" and carry on. They now stop with the error. An unreadable `.gitignore` is refused instead of overwritten. (#3547, #3533, #3510, #3511)
- **Item sections.** A `### Setup` inside `## Try it` no longer cuts the section short, so the behaviour run is no longer skipped. (#3585)
- **Frontmatter.** Updating an empty field no longer overwrites the next key. (#3543)
- **Reap.** Branch removal re-checks that the branch belongs to a round or an adopted worker. (#3521)
- **Connection secrets.** Reading a secret no longer migrates legacy files as a side effect; the move happens once when the secret stores open. (#3587)
- **Trains.** The autopilot no longer trains a PR the gate would refuse on a stale cross-review FAIL under `review:none`, and the train nudge sends a PR whose base moved to its own gate, as the tick does. (#3479, #3411, #3558)
- **Knowledge.** Remove, Replace, Amend and Hit pick a bullet by one rule in both stores; a hit typed in another case bumps the stored bullet. (#3396, #3476, #3549)
- A wrapped refusal reaching the tracker error path no longer panics. (#3506)
- Tests run under a worker slot's TMPDIR no longer write the real `.rota/`. (#3478, #3508)

### Changed

About 30 refactors from the round 62 architecture review. Semver comparison, the current round number, exit-4 refusal envelopes, read-only verb declaration and the verdict blocking rules each have one owner now. Usage-limit detection moved to `internal/usagelimit` and the Stop-hook digest to `internal/roundhook`.

## Stats
137 commits, 331 files changed, +6027 −3209 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.35.0...v0.35.1

## v0.35.0 — 2026-11-16

Safer merges and transfers, a per-project temp root, and review accounts for cross-harness review.

### New

- **Per-project temp root.** Scratch files, gate logs, review workspaces and each worker slot's `TMPDIR` now live under `.rota/tmp/` (`rota git tmp-dir`). `rota reap` lists and removes stale entries there and holds any entry a process still uses.
- **Review accounts.** `review.accounts` names the account a cross-harness reviewer runs on. Cross review is judged per harness at the PR head, and the gate ignores a stale `review-cross` FAIL on an issue labelled `review:none`, saying so in a `REVIEW-CROSS` note.
- **Round transfer.** `round transfer` moves a whole bundle in one call. It also takes `--settled-file`, which adds to the settled answers carried over from the original assign. A refusal prints routes that actually work.
- **Account balancing and bundling.** `round assign` places workers on the account with the most headroom, and the slate and the autopilot tick bundle related issues.
- **Harvest hint.** After a gate or train lands a PR whose issue carries unharvested `learning` comments, rota prints a `HARVEST` line naming them and the command to read them.
- **Plan critic design lens.** With a design note on the item, the plan critic also reports a `Consistency` heading.
- **Decision marks.** A decision comment from a writer can mark an acceptance criterion (`plan pass --decision`).

### Changed

- `knowledge hit` exits 3 on a bullet that is not in KNOWLEDGE.md. `knowledge rm` matches titles case-insensitively in both stores and refuses two bullets that differ only by case. `knowledge add` refuses a multi-line title or one holding `*`.
- The worker guard hook protects the project's configured base branch, not only `main`.
- Overlap footprints treat `**` as any number of directories, as everywhere else in rota.
- A `round tick` that sees a stop mid-pass now reports `stopped: true`, keeps that pass's merges and exits 0. `round watch --autopilot` stops on it.
- `worker done --proof` and `proof record` print the working directory and, on failure, the last 20 lines of output.
- `ROTA_TEST_*` clock and version overrides only work in test builds (`-tags rotatest`).

### Fixed

- The gate, verdicts and proofs share one commit-matching rule (at least 7 characters, either direction), so a 1 to 6 character sha no longer matches.
- `git merge-base --is-ancestor` goes through one helper with three outcomes. An error no longer reads as "not an ancestor" in the gate, train or reap.
- A train reads the gate config once, before any member lands.
- Reap keeps a worktree when the main checkout's `node_modules` points into it, or when it cannot check.
- A Core delivery clears when the worker really finishes, and assign skips a slot with an unresolved delivery.
- `round status`, `round watch` and `round summary` no longer report a reassigned busy slot as done or stalled, log merges a tick did not make, or count a transferred PR as unmerged.
- The bug-report log is redacted with the real hostname and repo name.
- `site-sync` checks everything before it deletes the generated docs.

## Stats
132 commits, 400 files changed, +14151 −2175 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.34.2...v0.35.0

## v0.34.2 — 2026-11-13

Relay provenance that survives parking, range checks on `config set`, and a registry migration that keeps file permissions.

### Fixed

- The merge gate no longer fails a parked PR whose `## Approvals` cites a relay that was really sent. Relays now stay on record when a slot is parked, its PR re-queued, or the slot handed a new task. A citation of a round with no relay for that branch still fails (#3266).
- `rota config set` refuses an integer outside the range its reader accepts, for every bounded key, with exit 2 and the allowed range. Values that used to save and then fail or get ignored at read time, such as `change.smallBelow -1`, `round.slots 0`, `learn.promoteThreshold 0` or `test.slots 65`, are now refused up front; existing config files are not rewritten (#3197).
- Migrating the legacy project registry keeps its file mode (a `0600` file stays `0600`), including across filesystems, and removes the old copy and its lock. The migration runs automatically on first use; a registry migrated by an earlier version keeps the mode it got then (#3267).
- Hand releases now survive on ClaimStore trackers (Jira, Linear, Itsaplan), the same as on GitHub (#3246).
- `rota layout split|tabs` skips hosts that can't lay out panes (herdr-core, Orca, tmux, solo) instead of querying herdr, and exits 5 when there was nothing to arrange (#3242).
- Document reads and removals report filesystem errors other than "not found" as `unavailable` (exit 5); before, a read error exited 70 and a stat or remove error exited 3.
- A SessionStart handoff note is picked up only when it carries the `<!-- rota-handoff: orchestrator -->` marker on its first line, for the lease holder too. Unmarked notes are ignored (#3208).
- Legacy knowledge bullets with no tier record show as `(provisional)` in `rota knowledge query` and match `--tier provisional`, the same as in `tier get` and `tier list` (#3212).
- The gate's smoke retry reads its infrastructure-failure markers from the same file the Go path uses, so smoke no longer retries a failure the Go path rejects (#3239).

### Changed

- Internal cleanup with no behaviour change of its own: one owner each for the worker brief contract and reap path containment; postgate runs through its bookkeeping port; unused knowledge and staleness wrappers are gone.

### Documentation

- Contract docs cover relay targets and their archive writers, hand releases on ClaimStore trackers, layout skips, smoke marker ownership and registry permissions; stale host and worker comments now match the code.

## Stats
33 commits, 92 files changed, +1677 −707 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.34.1...v0.34.2

## v0.34.1 — 2026-11-13

Safer smoke runs, real read errors, and steadier doctor and init.

### Fixed

- **Smoke runs keep out of the real repo's git identity.** A shim refuses any `git config user.*` write aimed outside the run's scratch root, `-C` targets included. A static scan flags `-C "$PWD"` and `-C .` identity writes, and the runner fails the run if the real repo's local `user.*` config changes.
- **Real read errors.** `rota milestone show`, `rota spike show` and file-backed design and plan reads now report a permission error or a directory in the way instead of "not found". Such a failure exits 70 where it used to exit 3.
- **`rota doctor` port check** bounds each `ss`/`lsof` call to 20 seconds and stops on Ctrl-C.
- **`rota init` and CRLF.** Lines added under an existing rota header in a CRLF `.gitignore` keep CRLF endings.

### Changed

- **`rota reap --kind process` is gone.** The kind never matched anything. Passing it exits 2 and lists the valid kinds, and `--json` output no longer carries it.
- **`.gitignore` handling.** `rota doctor` ignores CR and treats `.worktrees` spellings alike when it lists missing lines. `rota init` no longer starts an empty `.gitignore` with a blank line, and adds a missing `.worktrees/` under the existing worktrees header.
- **Symlinks.** `rota doctor`'s port check resolves symlinks when it decides whether a listener's working directory sits inside a worktree.

### Known issue

- Migrating a legacy project registry writes the new file with mode 0644, even when the old one was 0600 (#3267). If yours was private, run `chmod 600 "${XDG_STATE_HOME:-$HOME/.local/state}/rota/projects.json"`.
- `rota debug session rm` still reports "not found" when the stat or remove fails for another reason, such as a permission error.

### Internal

- Shared `fsio` helpers for moves, appends and the machine test lock, one owner for heading matching (`section.HeadingRe`), backlog lookups through helpers, and one plan-slice numbering rule for both stores.
- Contract docs are restamped and round 57 learnings are folded in.

### Stats

19 commits, 91 files changed, +1553 −1232 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.34.0...v0.34.1

## v0.34.0 — 2026-11-12

### New

- **Integration branches.** `rota worker train --integration <name>` pushes the members onto `integration/r<round>-<name>`, files an interaction item when members conflict or interact, and opens one integration PR. Review covers only the fix commits on that branch, and the gate can land the verified tip without verifying it again. `--onto <name>` stacks one integration branch on another that is still open. New JSON: train `data.integration`, gate `data.integrationMembers`, and an `integrations` map in `workers.json`. Bad flags or names exit 2, no recorded round exits 3, and a missing or already-landed integration record exits 4. An open integration PR cannot be a train member (exit 2); land it with `rota worker gate`.
- **Repo-config drift warning.** `rota round start` and `rota round status` warn on stderr when repo-scope git config keys changed during a round (keys only, never values). `rota doctor` gains a read-only `repo config` check that lists program-running and identity keys such as `core.hooksPath`.
- **Verdict re-ask.** A malformed reviewer verdict block for `review-spec`, `review-quality`, a lens or `second-opinion` is refused once (exit 2) with a hint to resend it to the same reviewer session. A second malformed block for the same branch and kind exits 4.
- **Account picker.** `rota worker account list --json` marks the account the next assign will use with `picked: true`.
- **`ROTA_HOOK_DEBUG`.** Set it to print a recovered hook panic on stderr. Hooks still exit 0 with no output.

### Changed

- **Round watch** returns a permission prompt once instead of on every pass. If the prompt is still unanswered, it comes back after each heartbeat exit.
- **`rota round assign --accept-open-pr`** now refuses an issue whose open PR sits on another agent's round branch (exit 4, `blockedBy: open PR`) and names the `rota round transfer` that picks it up. Redoing your own branch, or a PR whose head is not a round branch and matches only by `Closes #N`, works as before.
- **Core delivery refusals** report the slot's state after reconcile, and show the `--confirm-not-submitted` hint only for `unknown`. Confirming a `prepared` or `submitted` delivery exits 4 with that state named.
- **Tracker close order** is now the same on every adapter: comment first, then the not-planned label, then the state. A retry after a failed state change can post the comment again.
- **Claude usage** is read through a shared cache with backoff. Only cache files owned by the current user are trusted, waits are capped at an hour, and a planted FIFO can no longer hang the read.

### Fixed

- Integration landings: closed a race and several recovery gaps. Every member ends when the integration PR lands, and a gate run after the forge merged the PR redoes the cleanup.
- The tracker adapter factory refuses an unknown `forge.provider` value instead of guessing.

### Internal

- `round tick --observe` enforces read-only through one place, the round-tick world, with no per-method checks.
- Hook wiring: managed hooks are listed once, `cli/hook.go` is slimmed, and install now lives in its own file.
- The architecture review state uses a typed object-section codec.
- The `round.Block` alias constants are removed; use `blockedby`.
- Contract docs are restamped, and rounds 55 and 56 learnings are added to project knowledge.

## Stats
54 commits, 164 files changed, +7160 −1589 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.33.0...v0.34.0

## v0.33.0 — 2026-11-11

Train red classification, fail-closed config and verdict reads, and a tighter worker guard.

### Upgrade notes

- **A corrupt or non-object config file exits 5, not 70.** A `.rota/config.json`, `.rota/config.local.json` or global config that does not parse, or holds JSON other than an object, is the user's file: the verbs that read it exit 5 naming the file, with no "bug in rota" hint. `config set` refuses such a file instead of overwriting it, and merged `config show` exits 5 for a bad project or local file (a bad global one is still skipped with a warning). `config check` exits 5 for a bad local file and still exits 1 for a bad project file. The support fence no longer refuses a bad `config.local.json` with exit 4 `blockedBy: "config"`: it exits 5 with no `blockedBy`, so scripts must read the exit code (#2924).
- **Every verb refuses a corrupt project or local config.** Such a file used to read as missing, so verbs ran on defaults and exited 0, silently losing `issues.source` and every other key. Now every verb but `config`, `migrate`, `init`, `setup`, `version`, `update`, `skills`, `hook`, `statusline` and `worker prompt-check` exits 5 naming the file. A blank file still reads as `{}` (#2935).
- **A verb cancelled by SIGINT or SIGTERM exits 130 `interrupted`, not 70.** Ctrl-C, or a harness killing a background command, no longer prints the "bug in rota" hint or writes to the bug-report log. An interrupted `worker gate` keeps its `data`; an interrupted `worker train` still reports `cancelled` with exit 1 (#2926).
- **The merge gate and `ship` refuse an unreadable verdict store.** A corrupt `.rota/verdicts.json` used to read as empty, so the gate saw no failing verdict. It now refuses with exit 4; a missing file is still empty (#3034).
- **`ship.mergeApprovalPaths` `**` matches at any depth.** `migrations/**` now also covers `migrations/v2/a.sql`, so merges that skipped approval before may now ask for it. Every glob config key shares one validity rule, and a trailing `/` entry such as `docs/` is accepted (#2918).
- **Adopted worker slots are written as `provenance: "external"`, not `kind: "external"`.** Old records still load, but an older rota cannot read adoption records this version writes, so finish or reassign adopted slots before a downgrade.

### New

- **Train reds are classified.** Before naming a culprit, a local `worker train` reruns the failing tests (the failed command when it cannot pick tests) on the base plus that member, then on each earlier member paired with it. A CI train (`test.fullWhere: ci`) skips this and notes `TRAIN-UNCLASSIFIED`. A red that needs two members is verdict `interaction`: no culprit, no PR notice, no cache blame, and the needs-you line says to fix it on one member. A red no rerun reproduces is a flake: it names the tests, blames nobody, and the tick retrains every member. JSON adds `interaction[]` to train output and the needs-you kind `train-interaction` (#3095, #3113).
- `rota skills layout` lists files under a skills tree that the supported layout rejects, and `rota skills files` lists the files a skills tree ships (`data.files`). `validate-skills.py` and the Codex plugin build call `skills layout`, and both refuse symlinked skill folders and files.

### Fixed

- **Worker guard.** It follows `env -C`, `sudo -D`, `pushd` and `GIT_DIR`, and fails closed on `pushd` options it does not model. It now denies a worker's plain push to the base branch and `gh api …/merge`.
- **Round claims and labels.** A failed assign rolls back the claim it posted (#2997). `round transfer --to human` releases every open claim and its labels (#2999). Gate and train cleanup of a closed issue removes `needs-review` and `needs-human` (#2882). A parked done slot whose PR merged stops waking the watch (#3000).
- An armed autopilot stays stopped after a failed wind-down verify until a green one, and wind-down keeps tick state and receipts when verify fails. Wind-down and tick output add `autopilotStopped` (#2901, #2919).
- `backlog stale --kind todo` reads the selected tracker and reports items it could not date under `skippedUndated`.
- `host.New` refuses Solo and unknown kinds instead of falling back to tmux; herdr-core pane lookup reads `HC_TERMINAL_ID` (#3040, #3042).
- `rota review cleanup` accepts a workspace under a symlinked ancestor such as macOS `/var`, and still refuses a symlinked workspace (#3090).
- Decisions writes no longer rewrite legacy `/hv-` names in the preamble (#3021).
- The installed worker brief is served from every `round.accounts` skills dir, not only the default one.
- The statusline sweeps other sessions' state at most every ten minutes, by mtime.
- Docs no longer say the gate counts bounces and parks at the cap (#2861).

### Internal

- Most other commits are refactors from the latest architecture reviews: one owner each for config layers, remote URL parsing, timestamps, globs, retry, boot readiness and the host-session env scrub; `round.Env` built once; split `herdr.go`, `orca.go`, `doctor.go` and the worker registry by job; tracker adapters share field and comment codecs.

## Stats
204 commits, 751 files changed, +19108 −10242 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.32.0...v0.33.0

## v0.32.0 — 2026-11-07

Train cancel and stop-on-fail, autopilot preview and human follow-ups, a test audit and versioned team prompt overrides.

### Upgrade notes

- **`rota worker done` now waits on actionable mail.** A REVIEW or BASE relay stays pending until the worker resolves it with `rota worker inbox --handled` or `--returned` (each needs `--reason`); `--ack` only marks it read. Ending an assignment returns pending requests to the orchestrator instead of dropping them (#2757).
- **A damaged `.rota/prompts.json` exits 1, not 2.** A store written by a newer rota is reported as needing an upgrade, not as damage (#2759).

### New

- **Train control.**
  - `rota worker train cancel` stops a running or queued train. A cancelled train skips bisect and blame, lands nothing further, kills its verify process trees and records verdict `cancelled` (#2790).
  - `rota worker train --on-fail stop|bisect`. `stop` ends after the failed run with its evidence and names no culprit; `bisect` stays the default (#2754).
  - Train output prints `PHASE` lines, splits verify and diagnosis timing, and keeps the original failure apart from diagnostic prefix runs (#2761).
- `rota round tick --observe` shows what the autopilot would do, read-only, through the same ordering, caps and holds as a real tick (#2756).
- **Human follow-ups.** The autopilot starts a person's request for more work on a queued PR before backlog work. `round.followupReserve` keeps roster slots past `round.slots` for these follow-ups only (#2762).
- `rota test-audit` reports gate and train durations, flakes, per-module test files, repeated helpers, unwired scripts and README count drift without running a suite. Review gains test-placement rules, and the opt-in `test.audit.maxFullGateSeconds` and `test.audit.prsBetweenAudits` let reconcile suggest a maintenance round (#2758).
- **Team prompt overrides.** Teams can reword each agent role's report format (`agents.<role>.report`). `.rota/prompts.json` keeps revisions with the baseline each was written against, so an upgrade shows old baseline, new default and override side by side. Only `rota agents write` activates saved text (#2759).

### Fixed

- The PreToolUse worker guard no longer hangs on an `&>` redirect (#2875).
- `rota round accept` takes a hosted review's completion without a manual poll (#2748).
- A herdr-core send whose outcome failed to save reports maybe-submitted, not "never picked up" (exit 6) (#2886).
- A slot whose queued PR waits in a train is assignable again once it moved to other work (#2749).
- `--land-green` lands only prefixes whose own run was green (#2761).
- Rota's own review-bounce comment no longer counts as a person's follow-up request (#2762).
- Pending inbox requests survive a bundle-lead promotion or tracker migration (#2757).
- Architecture review mints are serialised, so a round run beside the tick no longer mints duplicates (#2760).

### Internal

- About 50 refactors from the latest architecture review: optional backend interfaces declared as capabilities, single owners for shared formats and rules, tree-scan leak guards widened to `.rota/` path literals, and smoke sections moved onto shared `test/lib.sh` helpers and `test/fakes/herdr`.

## Stats
84 commits, 355 files changed, +13797 −4149 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.31.0...v0.32.0

## v0.31.0 — 2026-11-05

Safer Core relay delivery, a strict config type check, pinned ship merges and a one-way knowledge tier format.

### Upgrade notes

- **Knowledge tier sidecars now use schema 2, and the change is one-way.** Upgrade every machine that shares the tracked `.rota/knowledge-tier.json` before any of them writes knowledge. rota 0.30.0 and older refuse the new file with `schema version mismatch — expected 1, got 2`. The [rollback with git](docs/usage/learning.md#tier-identity-and-legacy-repair) loses tier metadata written since the restored commit and does not revert the knowledge markdown.
- **Orca process records are versioned (one-way).** Orca's `.tree` files move from bare PID lists to versioned records that hold start times. An older rota reports `unreadable Orca tree proof` and refuses cleanup, so finish or reassign Orca slots before you downgrade. Slots started before the upgrade lose tracking of child processes started after it, so finish, reassign or restart them.
- **`rota config set` now checks value types.** A plain string for a list key such as `test.full` is refused with exit 2 and a hint showing the JSON list form (`'["go test ./..."]'`). `rota config check` lists stored values of the wrong type under `data.invalid` and exits 1, so a check that passed on v0.30.0 can fail now.

### New

- `/rota-init` can leave test setup for later. The next round start brings it back up, and it has to be settled before the first merge (#2576).
- The site has a videos page generated by the site sync, with episode 1 linked from the landing page (#2538).
- `rota worker dispatch <slot> --confirm-not-submitted` clears a herdr-core delivery stuck at `unknown` once the maintainer has read the screen. It refuses if Core's turn advanced or the worker started working after the send (#2732, #2741).

### Fixed

- **herdr-core relays.**
  - Relays now reach workers whose turn has ended. These are workers in `done` status, which includes every blocked worker (#2729).
  - A send that Core rejects outright no longer leaves the slot stuck (#2732).
  - Claude pickup is confirmed from the relay echo, and the input box and queued messages are ignored (#2676, #2708, #2716).
  - The startup-dialog error gives each harness its own recovery steps, with the real terminal address filled in (#2677, #2716).
- **Merging.**
  - `rota ship merge` checks, approves and lands the exact commit it verified.
  - If the branch moves after that point, the pinned commit still lands. It exits 4 with `changed: true`, `blockedBy: "branch moved"`, `pinned`, `tip` and `branchKept`, keeps the branch, and `/rota-ship` and `/rota-go` treat the merge as landed. `rota ship finish --commit <merge>` now uses that merge even while the branch still exists (#2700, #2722).
  - A malformed manual-gate confirmation is refused before any audit line is written (#2701).
- **Knowledge.**
  - Tier records no longer collide between topic and title names. Ambiguous legacy keys are refused with a repair link, while other keys keep working (#2706).
  - A second write to the shared external knowledge clone is refused with exit 4 while another is running, so retry once it finishes (#2704). Every writer applies the same topic-name rule (#2705).
- **Workers and cleanup.**
  - Core and Orca share one process identity of PID plus start time. When a recorded start time doesn't match, the PID belongs to some other process, and records with no start time still block cleanup (#2709).
  - `rota reap` checks again that a worktree is clean just before it removes it (#2698).
  - `rota doctor` checks harness readiness on the round host it actually resolved (#2699).
- **Smaller fixes.**
  - Long notes split into chunks stay within the tracker limit when the part count gains a digit (#2713).
  - Concurrent `rota plan pass` calls keep each other's marks (#2707).
  - Palette screens keep working after reload (#2694).
  - Read-only verbs share one error translator (#2696).
  - Config migrations share one file lifecycle (#2697).

### Tests and tooling

- The fast tier now always runs the guards that scan the whole source tree, from one registry that the gate validates. It fails when dependency discovery fails, instead of running fewer tests (#2712, #2727, #2733).

## Stats
118 commits, 168 files changed, +7290 −1568 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.30.0...v0.31.0

## v0.30.0 — 2026-11-04

Claude workers on herdr-core, a tagged relay format, and terminal status from the gate and watch.

### New

- **Claude workers on herdr-core.** Claude Code reports its own status to Core, so a Claude worker now runs on Core like a Codex one. A worker stuck on a startup dialog (folder trust on a new slot folder) fails with an error that names the dialog and says to retry the assign with the same request id, instead of a socket timeout. Each new slot folder needs Claude's folder trust once.
- **Relay tag.** Every brief and relay a worker receives sits inside one `<rota-relay round="N" from="orchestrator">` element (relays also carry `n="K"`). For Codex and OpenCode workers the element is inside the signed payload. The closing tag marks where orchestrator text ends, and quoted tags or signature lines in a relay body are escaped so they cannot end it early. Panes captured in the old format are still read.
- **Terminal status.** `rota worker gate`, `rota round watch` and `test/gate.sh` emit OSC 7501 `working`/`done`/`error` records (the gate adds progress), so herdr, Ghostty and the Core app show gate state in the tab. Only when stdout and stderr are terminals and not under `--json`.
- **Train nudge.** The nudge names the largest conflict-free set of reviewed PRs and warns about conflicting pairs before a train takes the lock (JSON: `conflicts` and `orderBlocked` on each `trainNudge`). Batching still uses `round.trainMax` and `round.trainFillMinutes`.
- **Create guard.** `rota item create` refuses a repeated title for the same target within 10 minutes, or more than 25 creates in one run, unless `--force`.

### Fixed

- Host cleanup: a reused PID on herdr-core no longer blocks a slot forever (PIDs are recorded with their start time), and an unreachable tmux, herdr or tab host no longer counts as proof a session closed.
- Changed paths are read byte-exact (`git diff -z`), so approvals and overlap checks see real filenames; unusual names are quoted wherever they are printed.
- Plan, design, notes and `plan pass` share one item-reference grammar and accept tracker keys such as `PROJ-123`.
- `Secrets.Save` fails instead of reporting success when it cannot rule out a stale keychain secret; hook upgrades keep a matcher shared with hooks rota did not write; `PlanPush` enforces the goreleaser push-mode guard itself.
- Triage, review and debug skills treat issue and PR text as data, not instructions.
- Core relay pickup is confirmed from turns, and autopilot holds epics and unplanned Major items (`autoHold` on candidates, `autopilot-hold` in `needsYou`). On forge-backed projects, assign is refused only for slots the running gate holds; the file backend still blocks every slot during a gate.
- `rota issues label` applies every repeated `--add`/`--remove` (several labels return `labels[]`); repeating the same label exits 2. The ledger records the harness's own account on every completion, which corrects Codex attribution.

### Exit codes and upgrade notes

- `rota item create` exits 4 on a duplicate or over-cap run; pass `--force` to override.
- Saving a connection exits 70 when the old keychain secret cannot be ruled out; fix the keychain or remove the entry, then retry.
- `rota worker dispatch` exits 5 when the previous session's cleanup cannot be verified (host unreachable), instead of starting a second session.
- Core worker PID records (`.pids`) move from plain PIDs to PID plus start time, rewritten automatically when the terminal is next observed. Old bare PIDs whose terminal is already gone are dropped, and older rota versions cannot read the new files, so upgrade every machine that runs rounds against the same Core state together.

### Tests

- Test environments scrub herdr-core (`HC_*`) and Orca (`ORCA_*`) variables, e2e scenarios run under the shared isolation, and source-scanning tests skip nested worktrees.

## Stats
34 commits, 155 files changed, +4314 −657 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.29.0...v0.30.0

## v0.29.0 — 2026-11-03

Herdr App workers, Codex weekly capacity, and more reliable parallel rounds.

## New

- Run independent workers in Herdr App through `round.dispatch: herdr-core`. Workers open in persistent app tabs, retain their app space, and survive viewer closure. Rota detects Core automatically inside an app terminal; explicit configuration is also supported. Validated with Herdr App 0.1.12 and Core 0.1.17.
- Read current Codex weekly capacity and reset time with `rota worker account list` (plain text, JSON, or UI). Round summaries add current readings for resolvable accounts. JSON gains `quota` on Codex account rows and `accountQuotas` in round summaries. These readings do not change scheduling or measure per-worker usage.

## Changed

- New projects receive eight randomly selected worker names. Existing rosters stay unchanged.
- Round status exposes accepted worker completion separately from the native `hostState`. Escalation reports expose delivery state, attempts, errors, and retry timing so interrupted delivery can be recovered without automatically reposting an uncertain comment.

## Fixed

- Core worker dispatch protects retained drafts, preserves terminal ownership and identity, and refuses uncertain startup, delivery, and cleanup states. Core names include the worker slot; app tabs may still need manual renaming.
- Relay polling retains completion evidence across captures and discards observations superseded by a new session or relay. Merge trains skip members missing required reviews and explain every exclusion. Failed legacy Herdr startup includes pane diagnostics.
- Config check and fill agree on required values supplied by local configuration. Filtered cleanup runs only the requested discovery sources. Read-only error translation preserves the supplied error. Fast test selection includes direct and transitive test imports.

## Known limitation

Some Codex completion events record the wrong account name, so affected round summaries report account quota as unavailable. Direct account listing works; historical per-worker quota shares remain unknown. Tracked in [#2638](https://github.com/l4ci/rota/issues/2638).

## Stats

76 commits, 158 files changed, +10,819 −1,416 lines.

**Full changelog:** https://github.com/l4ci/rota/compare/v0.28.1...v0.29.0

## v0.28.1 — 2026-11-02

Already-merged PRs pass the gate, `worker done` finds PRs the slot never recorded, and the gate and harness internals move to typed stages.

### Fixed

- `rota worker gate` on a PR that is already merged now succeeds (exit 0) instead of reporting a PR mismatch, and `rota worker train` skips already-merged members instead of failing the train. A closed, unmerged PR is still refused (#2345).
- `rota worker done` discovers an open PR on the slot's branch that was never recorded, and warns before done when the PR body is missing a required section (#2343).
- Slots started without an explicit harness kind read Claude's pane vocabulary instead of empty rules, so they no longer show as idle while working (#2444).
- External knowledge PRs open on the requested head branch; the GitHub adapter used to ignore it and open from the current branch (#2440).
- A Linear tracker's "no milestones" refusal is recognised like Itsaplan's, so migration skips milestones there instead of failing (#2436).
- The video drift check also tracks the render pipeline's inputs, not just the scripts (#2542).

### New

- **Video series.** A plan for an eight-episode series about rota, a render pipeline with a drift check (`scripts/videos.py --check`), and episode 1, "why rota exists" (#2535, #2536, #2537).
- `test/validate-skills.py` takes `--root` and also lints the plugin's own `rota-install` skill (#2421, #2423).

### Internal

- Most of the 44 merged PRs continue the architecture pass. Gate and train now pass typed step results between stages, with lifecycle orchestration moved into postgate (#2450, #2511). The 27-method harness interface is split into concern interfaces, with author-harness precedence owned by the harness package (#2451, #2452).
- One owner each for slot liveness, bounces, claim reads, account eligibility, forge opening, base-branch fallback and review-depth inputs (#2512, #2509, #2510, #2449, #2445, #2371, #2514). Process, directory and host file access go through injected seams (#2372, #2434).

## Stats
79 commits, 331 files changed, +15827 −4678 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.28.0...v0.28.1

## v0.28.0 — 2026-10-30

A fast-track skill for solo work, gates sized to the change, and one owner for most of rota's internal rules.

### New

- **`/rota-go`** implements an issue and lands it with only gofmt, vet and build: no slow tests, no review. It is for solo work and refuses inside a round (#2465).
- **Gates and reviews sized to the change.** The diff is classified into tiers (docs, small, full) by `change.*` settings; the gate runs `test.docs` or `test.small` for a lower tier, and `change.riskyPaths` forces the full gate and a full review. A train is classified once over its combined diff. Gate and train ledger rows record the tier and skipped checks (#2398).
- **`git.remote`** names the remote round workers fetch from and push to (default `origin`); an invalid name exits 4 (#2378).
- **`rota work start` and `rota ship finish`** do the cycle bookkeeping `/rota-work` and `/rota-ship` used to do by hand (#2368).
- **`rota skills links`** prints the relative link targets of skill markdown, the same set `skills get` lists in its footer; the skill validator reads links through it (#2496). The validator also enforces the supported skill layout (#2330) and parses folded `>`/`>-` front matter (#2492).

### Fixed

- Verdict writes refuse an unparseable store with exit 4 instead of overwriting it (#2329).
- Reap re-proves live ownership before it stops a process or removes a worktree (#2460).
- Train members dropped by the PR-section pre-filter are reported as gate-failed, not merged (#2351).
- Relays are logged where the PR's gate reads them (#2260); a racing assign keeps the winner's claim (#2259); `reconcile --apply` leaves a deliberate claim release alone (#2295).
- `worker done` frees a slot holding an architecture-review item (#2443); a stale `round.brief` path falls back to the current skills cache (#2252).
- Paginated GitLab issue comments are read in full (#2245); umbrella scope survives view loaders (#2269); local knowledge amendments stay inside their dated bullet (#2325).

### Internal

- Most of the 109 merged PRs were an architecture pass that gave each repeated rule one owner (verdicts, landing freeze, flake retry eligibility, autopilot wake decisions, reap ownership, herdr pane decoding and more) and deleted unused exports and local helper copies.
- Tests share one git setup in `gittest`, which isolates them from your global and system git config, and one host-environment scrub in `testiso` (#2508, #2503).

## Stats
306 commits, 625 files changed, +15937 −6562 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.27.0...v0.28.0

## v0.27.0 — 2026-10-28

Orca as a worker host, a one-line agent install, and stricter gates on what counts as done.

### New

- **Orca terminals as a round worker host.** Set `round.dispatch: orca` to run Claude Code and Codex workers in Orca terminals. Reclaim and reap prove the agent's process tree is gone before closing a slot (#2215).
- **Install rota from your agent.** Paste one line into Claude Code, Codex or OpenCode and it follows the repo's new `install.md`: binary, skills, `rota doctor`, project setup, asking before each command and never answering setup questions for you. An `llms.txt` indexes the docs for agents (#2221).
- **Merge trains that wait to fill.** Automatic trains hold until a count or age threshold (`round.trainMax`, `round.trainFillMinutes`) (#2199). The landing queue freezes after a red landed base until someone recovers it (#2190).
- **Flaky checks retried and recorded.** A failed gate sub-check or assertion gets one retry; recoveries go to a per-developer flake ledger, shown by `rota test flakes` (#2200, #2202, #2214).
- **Round insight.** `rota round summary` reports lead time, red-train rate and bounces per merged PR (#2189). A maintainer digest lists the decisions waiting on you (#2201).
- **Item templates** with create-time warnings and assignment checks (#2163), and one registry for tracker labels (#2166).
- **Knowledge and decisions where you edit.** Path-scoped knowledge and decisions are injected before edits (#2142); binding decisions go into worker briefs (#2139).

### Stricter gates

- Items with unmet acceptance criteria refuse to complete, and workers must mark each met criterion before reporting done (#2147, #2157).
- PRs need `## Assumptions` and `## Rulings` before they enter the gate (#2165). Vacuous tests are refused in the gate and train (#2149).
- Reviewer workspaces are prepared through fail-closed verbs, and reviewer binary probes run with isolated config (#2148, #2152). Review, QA and gate reports are posted durably on the PR (#2143).
- `/rota-work` Step 7 stops after three failed fix attempts (#2138).

### Fixed

- Autopilot waits for reviews and changed heads before gating, defers merges behind manual landing work, and reports failed heads clearly (#2183, #2197, #2198).
- Codex workers: background terminal waits count as working, and relays delivered after a prompt stall are recognised (#2193, #2186).
- `round transfer` honours harness and model overrides (#2184); missing-PR drift stays quiet while workers build (#2194); missing verdicts are recovered from current PR reports (#2164).
- `rota skills get` serves skill-local reference files (#2187); temporary repos stay out of the project registry (#2140); support machines can check for updates (#2168).

### Skills and docs

- Every `SKILL.md` keeps only the happy path inline; edge cases moved to referenced files, and the acceptance-marks rule has one owner file (#2217).
- The README is a short feature list linking the website docs (#2219). New pages cover the support machine, coding-agent mistakes rota enforces against, and one compare page per comparable tool (#2206, #2167, #2113).
- The repo has a real subsystem map under `.rota/map/` (#2224).

### Internal

- Temp body, brief and log files go through one `fsio.WriteTemp` seam (#2225); host, port and dependency settings are typed at the worker seam (#2213); bundle-holder lookup has one owner (#2212).

## Stats
227 commits, 687 files changed, +35386 −4898 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.26.0...v0.27.0


### New

- **Change tiers.** `rota change classify` puts a branch's diff in the `docs`, `small` or `full` tier from `change.docsPaths`, `change.riskyPaths`, `change.smallPaths`, `change.smallBelow` and the PR's `Door: one-way` line, and says why. Only Markdown and image files are docs; a risky path also forces review depth `full` (#2348).
- **The gate and train size their checks by tier.** With `test.docs` or `test.small` set, a docs-only or small change runs those in place of `test.full` and `test.e2e`; the train classifies its members' combined diff once, lines summed. `GATE-TIER` notes and `tier` and `skipped` in `--json` and the ledger show what ran. Under `test.fullWhere: ci` and on a `VERIFY-AGAIN` re-verify the full run stays (#2348).
- **`rota work start` and `rota ship finish`.** One call opens a `/rota-work` cycle (clean-tree guard, sibling sweep, branch, status entry, claim); one call closes a `/rota-ship` cycle (status removal, file-backend completion, learn, docs and release triggers, reported and never dispatched). Round workers and umbrella projects keep the step-by-step path (#2349).

### Changed

- A docs-only branch now gets review depth `none`, even under `ship.review: "full"`, and never counts as scope drift. A small change is capped at `light`. Labels, `Door: one-way` and `ship.review.paths` still raise it (#2348).

### Fixed

- GitLab issue reads now load all comment pages, so the worker gate sees claim, acceptance and proof notes beyond the oldest 20 notes (#2226).

### Upgrade notes

- **Skill reference precedence.** `rota skills get <skill> --reference <name>` now prefers a linked skill-local file when its bare name also matches a shared reference. For example, `rota skills get rota-review --reference umbrella-mode.md` now returns the local review steps; it previously returned the shared umbrella guide. Use `--reference references/umbrella-mode.md` to request that shared guide explicitly. `--references` lists shared files with the `references/` prefix; bare shared names remain aliases when no linked local file has the same name.

## v0.26.0 — 2026-10-26

Milestones get their own integration branches, reviews gain security, perf and UX lenses, and a shared knowledge base can follow you across projects.

## Upgrade notes

- **Named machine pins.** `machine:<name>` replaces `site:support`: main is named `main`, support uses `round.support`. On main, preview with `rota migrate labels`, then run `rota migrate labels --apply` to relabel open issues and retire `issues.labels.support` (including a custom label value). `config fill` keeps that key until the migration succeeds.
- **Visible claim labels.** After upgrading, run `rota round reconcile --apply` once to backfill `claimed:<agent>@<machine>` labels for in-flight comment claims. Comment claims stay authoritative. Reverting leaves the `claimed:*` labels on the tracker; remove them by hand.
- **Stale claims can be reclaimed.** Status, candidates and doctor mark inactive remote claims `stale-claim` (`round.claimStaleMinutes`, default 240; `round.claimStaleMinutesMajor`, default 480 for Major features; `0` disables). After approval, `rota round assign <ID> --reclaim-stale <claim-id>` transfers the claim, and the former holder's PR is refused `claim-lost` at the gate.
- **Fewer filed follow-ups.** `review.fileDeferred` now defaults to `major`: minor deferred findings stay in the verdict record. A PR whose issue is itself a deferred-findings item files none. Set `minor` for the old behaviour.
- **Stale and provenance-fail gates no longer count as bounces.** They go back to the worker, and a support machine's worker still gets the review-bounce comment on its PR, but neither counts toward `round.maxBounces` or parks the item.
- **An unresolved base refuses.** A `git.baseBranch` that is set but missing used to fall back to main. Round verbs, `round start` and `worker adopt` now refuse and name it, and `rota ship` passes `--base` to `gh pr create`.

## Milestone branches

Issues tagged to an active milestone merge into `milestone/<id>`, which reaches main only through a release PR.

- **Branch lifecycle.** Activating a milestone cuts and pushes `milestone/<id>` from origin's base. Archiving keeps it as `archive/milestone/<id>` or deletes it (`--branch`), and shipping deletes it.
- **Routing.** `rota round assign` branches the worker from the milestone, records it as the slot's base and names it in the brief; the PR, `rota git base` and `rota ship` follow. When an issue's milestone changes after assign, `rota round reconcile --apply` repairs the new `base-drift`: it retargets the PR and holds the slot until the worker merges the new base.
- **Trains sync first.** `rota worker train --base milestone/<id>` merges the project base into the milestone, gates base + milestone + members once and pushes only on green. A sync conflict ends the train `merge-failed` and pushes nothing.
- **Close on merge.** PRs merged into a milestone label their issues `on-milestone/<id>` and close them. `rota round candidates` and `assign` flag dependencies on another active milestone (`cross-milestone`; override with `--accept-cross-milestone`).
- **Release.** `/rota-release` on a milestone with a branch syncs the base, runs the full gate plus e2e, opens a PR to the base and merges it with a merge commit once CI is green. It then removes the labels, deletes the branch and marks the milestone shipped.

## New

- **Review lenses.** `review.lenses` maps `security`, `perf` and `ux` to path globs and labels. `rota review depth --json` lists the triggered lenses, `/rota-review` runs one focused reviewer per lens, and `rota worker gate` refuses `review-missing` until each lens has a record at head. Empty by default.
- **Gate refuses a blocking finding.** `rota worker gate` and `rota worker train` refuse a PR whose review record at the merged head carries a blocker or major finding, even under CONCERNS.
- **External knowledge base.** `knowledge.external` points at a cloned git repo of markdown topics shared across projects. `rota knowledge query|topics|add|amend --external` read and write it, and writes land by the repo's own push or PR policy. See [external knowledge](docs/usage/external-knowledge.md).
- **Surface-aware `/rota-qa`.** `first-run` offers a check menu per surface (CLI, web, API, library). Strategies can scope pillars with `pillar-globs`, and `ship.qa` runs only the pillars the change touches (`/rota-qa run --gate`).
- **Support pull.** A support machine fills free slots from its pinned issues, then unpinned issues in `round.scope`, through the shared claim.
- **Merge trains.** `rota worker train --plan` previews the conflict-free subset, and trains accept external PR targets.
- **Assign before landing.** Train nudges, `worker gate` and `worker train` name a ready assignment to run first when a slot is free (`--no-assign-check` skips it).
- **Worker pre-flight.** The worker contract and brief carry measured, numeric acceptance checks, and round workers post learnings on their issue before `worker done`.

## Fixed

- **herdr panes that move.** Reconcile follows a pane moved to another tab (`tab-moved` drift) and records the pane handle when the tab holds other panes. Kill checks the tab's pane count before it closes anything, so a shared tab is never closed.
- **Round watch.** Every exit carries the re-arm hint, and the watch wakes on gate release, support PR comments and pushes, and a second done for the same PR.
- **Assign races.** Two assigns racing on one slot: the later one is refused `slot busy` and rolls back only its own claim.
- **Transfers.** A transferred slot stays busy until its own worker reports done.
- **Superseded PRs.** Reconcile repairs a slot whose recorded PR was closed while another PR heads its branch (`pr-superseded`).
- **Merged PRs.** The gate judges the merged head, not the local branch tip, and a merged PR counts as closed for dependencies.
- **Builds.** Unstamped builds report their version as `unknown`.

## Stats
387 commits, 469 files changed, +22337 −3570 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.25.0...v0.26.0

## v0.25.0 — 2026-10-24

Config shrinks from 142 keys to 124, the round status screen is fast and grouped by issue, and worker slots can share dependency directories.

## Upgrade notes

- **Removed, merged and renamed config keys.** `rota migrate config --apply` (and `rota config fill`) moves the values: `models.orchestrator` to `orchestrator.model`, `round.operatorCommand` to `orchestrator.command`, `models.worker` to `round.tiers.claude.standard` (default `sonnet`; the explicit tier key wins over `round.profile`), `round.workerCommand` / `round.codexCommand` / `round.opencodeCommand` to `round.commands.claude` / `.codex` / `.opencode`, and `round.workerKind` to the first entry of `round.harnesses`. `issues.label` moves to `issues.labels.inProgress` when that is unset. The preview lists exactly what `--apply` writes, and an old key and its new key that disagree in one file stop the migration with exit 4 before anything is written. See [Upgrading from the old keys](docs/usage/configuration.md#upgrading-from-the-old-keys).
- **One account list.** `round.accounts` now holds every worker login as `{kind, name, dir}` objects (`kind` is `claude`, `codex` or `opencode`). `round.codexAccounts` and `round.opencodeAccounts` are gone, and `rota migrate config` folds them in. A `round.accounts` in `.rota/config.local.json` replaces the global list rather than merging with it.
- **Dropped keys.** `ship.secondOpinionRunner` (the second-opinion gate always runs the subagent) and `gate.smokeShards` (use `ROTA_SMOKE_SHARDS`).
- **Fixed constants.** These keys are no longer read: `orchestrator.stateMaxAgeSeconds` (120), `handoffMaxAgeSeconds` (900), `handoffMaxBlocks` (2), `keepaliveMaxRestarts` (10), `keepaliveBreaker` (3), `keepaliveBackoffSeconds` (5), `limits.resumeMarginSeconds` (60), `fallbackSleepSeconds` (1800), `maxResumes` (3), `issues.retryWaitSeconds` (60), `issues.bulkPaceMs` (1000).
- **Invalid tracker settings refuse.** An invalid `forge.provider` or `issues.source` used to fall back to the default. `rota tracker call`, `rota issues provider`, `rota issues migrate` and the gate's bounce and provenance checks now exit 70 and name the bad value.

## New

- **Round status screen.** `rota round status --ui` opens at once on the slot registry and loads the host, tracker and quota in the background, so keys keep working while a read is slow. Issues are grouped into Active, PR review, Support queue and Upcoming, and link to their issue and PR.
- **Shared dependency directories.** `round.sharedDirs` lists directories such as `node_modules` or `.venv` that rota symlinks from the main checkout into each slot worktree, so workers skip the install.
- **Support hand-back.** A support machine returns an offered issue with `rota round support return <ID> --reason-file <path>`. Relays travel as issue comments stamped with their machine, PR events post a pointer on the issue, and the watches on both machines wake for them.
- **Workers update docs.** `/rota-docs` is no longer manual-only: round workers run its after-work step in their own PR. Scaffold and restructure still follow `autonomy.level` and go to the maintainer in a round. A lint fails when a skill tells the agent to run a manual-only skill.
- **Moved base and ready patches.** Workers merge a moved base branch into theirs before the final proof and on every fix push. A review finding can carry a ready patch, which the orchestrator applies as its own commit instead of relaying it, and a deferred finding's patch goes into the filed follow-up item.

## Fixed

- The merge gate fails an offer citation it cannot verify because the issue read failed, and refuses relay comments written by a worker.
- `rota round review-relay` loads round settings once, and a bad key exits 3.
- Credential expiry and the status screen use the injected clock, and the gate's issue trackers use the run's context, so a cancelled run stops them.
- Round settings have one owner (`round.Env`), and the round tick takes `round.Candidate` directly (refactors from the architecture review).

## Stats
74 commits, 327 files changed, +7771 −2267 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.24.0...v0.25.0

## v0.24.0 — 2026-10-22

Config keys gain scopes, rounds get a test lock and a support role, and one rule decides the forge.

## Upgrade notes

- **Config keys now carry a scope.** Every key is project, machine or taste scope. `rota config set` on a machine key writes `.rota/config.local.json`, not the tracked file; pass `--project` to pin a key in the repo. `rota config show` prints the scope. `rota config check` validates the merged layers, warns about machine keys and default-pinned taste keys in the tracked file, and now fails on unknown keys and on account directories that are not absolute or `~`-relative. `rota migrate config` previews the scope move and `--apply` writes exactly that preview: read the preview before applying, because deleting a tracked key pinned at its default lets a different global value through.
- **Empty account lists inherit the global accounts.** A `round.accounts`, `round.codexAccounts` or `round.opencodeAccounts` set to `[]` in the project or local file no longer forces the ambient account when the global config lists accounts.
- **One forge rule.** `forge.provider` wins, then the origin. An origin that names no forge makes writers (`worker gate`, `worker train`, `ship pr`, `release host|push|publish`, issue writes) refuse with exit 4 `blockedBy: forge`; readers (doctor, `issues provider`, issue listing) assume GitHub and say so. Set `forge.provider` for aliased or enterprise hosts. `release host` now exits 4 on an unrecognised origin instead of printing `none`.
- **Round config errors have one exit class.** An invalid `round.*` key exits 3 from `round candidates`, `tick`, `transfer`, `adopt`, `review-relay` and `reap` (candidates was 2, the others 70); `start`, `assign`, `watch`, `wind-down`, `status` and `reconcile` keep exit 2, `bounce` keeps 70 on a bad `round.maxBounces`. `test.fast` and `test.full` must be lists of strings; a malformed list stops the gate instead of being ignored.
- **Cross-harness review on big PRs.** With `round.harnesses` set, PRs labelled `size:Major` or `risk:high` need a `review-cross` verdict at HEAD before the gate merges. Refresh the installed skills together with the binary, or exempt an issue with `review:none`.

## New

- **Test lock.** `rota test run`, `rota proof record` and the gate take a slot of a per-repo lock (`test.slots`, default 1, machine scope); a busy lock waits and says who holds it. Proofs run niced. `rota test lock -- <cmd>` runs any command under a slot. The gate sizes its smoke shards to the machine.
- **Support machines.** `rota setup` asks the machine role first; `--set round.role=support` takes the support path, which writes only `.rota/config.local.json`, refuses a clone whose main never enabled support, and ends with the doctor. `rota round support enable|disable <name>` on main manages the tracked key. `rota round assign` and `worker dispatch` refuse a slot account at its usage limit (`blockedBy: limited`) and fall back to the installed worker contract when the checkout has none.
- **Codex workers.** `round assign` to a Codex slot verifies the session took the brief and exits 5 `blockedBy: dispatch` with the leftover steps when it did not; `worker dispatch --task` rebuilds the same brief, branch and model; the commits-not-on-main check compares against `origin/<base>`.
- **Harness quota fallback.** A worker whose harness runs out of quota falls back to the next configured harness for the next assignment.
- **Setup signals.** `rota setup` suggests `git.baseBranch`, `issues.source`, `test.fast`, `test.full`, `round.workerKind`, `work.isolation` and `round.dispatch` from the project, with the evidence shown; a saved global value beats the signal.

## Fixed

- The autopilot and the orchestrator no longer race on one slot, bundle members keep their claims, and `rota config check` reads the local layer.
- The worker wait test no longer hangs under load; the proof-record nice test passes when the suite itself runs niced.
- `rota setup` from a subdirectory of a support clone no longer writes tracked files.
- Review-kind, lease-check and round-config-exit rules each have one owner (three refactor findings from the architecture review).
- `rota test run` passes the lock mark to its tier commands, so a tier that re-enters the lock (`bash test/gate.sh`) no longer fails at one slot.

## Stats
146 commits, 323 files changed, +10855 −2645 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.23.0...v0.24.0

## v0.23.0 — 2026-10-22

A second machine can build issues for the same repo while one machine keeps every merge, file-mode milestone files list their items, and the gate now checks what GitHub will close.

### New

- **Support orchestrator (#1598).** A second machine builds issues for the same repo and tracker while one machine keeps every merge; the tracker is the only shared state. `round.support` names the support machine, `round.role: support` goes in its `config.local.json`, and both need an issue tracker. Main offers issues with `rota round support offer <ID>...`, each side assigns only its own, and support slots and branches carry the machine name as a prefix. Main's `round reconcile --apply` adopts a support PR once its issue is `needs-review`, bounce counts live on the issue so both machines read one cap, and main's bounces reach the support worker through the PR. Learnings travel the same way: a support machine posts `learning` comments, `rota knowledge harvest [--mark <commentId>]` lists and marks them on main, and `/rota-learn` folds them. Only comments by authors with write access count; `round start` refuses `round.support` on a forge that cannot say who may write.
- **Milestone files list their items (#1586).** On the file backend a milestone file carries a generated `## Items` section: open items first, then completed ones with their closure reason, each linked to its detail file. Every verb that writes an item's milestone regenerates it, as does `rota milestone check` (`itemsRegenerated`). On the tracker backend a milestone's tracking issue lists its child issues the same way (#1585).
- **The gate reads closing references (#1616).** `rota worker gate` and `worker train` ask GitHub what merging a PR closes and refuse, with exit 4 and `blockedBy: closes`, a PR that would close any `partial-slice` issue, its own or another. `--final-slice` (repeatable on `train`) exempts the last slice. A forge that cannot answer, or errors, skips the check with one `CLOSING-REFS-UNKNOWN` note per member.
- `rota item comment add|list --kind learning|harvested`; `rota knowledge harvest` is classified in the support fence (listing allowed, `--mark` refused).

### Changed

- `rota knowledge harvest` without `--mark` is read-only, so a refusal exits 1 with `blockedBy: backend|forge`; `--mark` keeps exit 4. `rota item comment add --kind harvested` is refused on a support machine (#1631).
- Invalid-value config errors show strings quoted with their printable runes intact and numbers, lists and objects as compact JSON; the Python-repr emulation is gone (#1622, #1648). An invalid `round.scope` reports the schema's choices; `config set round.scopeOverlap` refuses a non-choice at set time (#1621, #1703).
- `rota milestone check` is a write verb in file mode and leaves the support machine's read list; its contract documents `itemsRegenerated` (#1623). A milestone sync that fails after an item write is a warning, not a failed verb, and one bad milestone file no longer stops the others (#1624, #1625).
- The stale-binary warning ignores `.go` files under `testdata/` (#1699). The train prints each gate note once per member rather than once per stage (#1668).

### Fixed

- `rota doctor` names the effective Codex tier models when `round.tiers.codex` is unset (#1602). `config save-global` reports `changed` (#1603). The doc lint's stamp fixtures no longer inherit `ROTA_DOC_STAMPS` (#1604).
- A gate step that reads the forge no longer breaks every gate when the forge cannot answer (#1616).

### Internal

- The threshold architecture review ran twice and its refactors landed: one owner each for the partial-or-failed outcome rule, the slot-state sets (with a source guard), verdict follow-up filing, label and retry defaults, footprint overlap matching and the worker-done finish rules; `round.scopeOverlap` and `round.scope` are typed at load; test seams left the shipped binary (`ROTA_TEST_*` reads, `fsio.SetTempNameForTest`), and ps, clock, home and cwd reads go through seams. Behaviour-neutral by review; old-vs-new tables are in the PRs.
- Bundles (`round assign --bundle`) carried most of this round's follow-ups. Contract docs restamped; knowledge from rounds 33 and 34.

## Stats
107 commits, 218 files changed, +6899 −1116 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.22.0...v0.23.0

## v0.22.0 — 2026-10-22

Bundles of small issues for one worker, one follow-up item per PR for deferred review findings, and milestones seeded from a concept doc.

### New

- **Bundles.** `rota round assign <lead> --bundle <id>,<id>` hands one slot a lead issue plus up to `round.bundleMax` (default 3) related issues. They ship in one branch and one PR. `worker done`, `review depth` and the gate's closes check cover every issue in the bundle, and a bounce counts once on the lead. `round status` shows the bundle as `1559 (+#1563, +#1564)`. A member leaves the bundle by transfer to the human or by closing (#1592).
- **One follow-up per PR.** `rota verdict add --file-deferred` now collects a PR's deferred findings in one item, "Review follow-ups from PR #N". Later verdicts on the same PR add to it, under a per-PR lock. The new `review.fileDeferred` key (`minor` by default, or `major` or `off`) sets which findings get filed (#1599).
- **Concept docs seed milestones.** `/rota-vision` finds a concept or brief document in the repo and splits it into milestones. Each seeded milestone carries a `Source: <path>#<heading>` line, so later runs know which parts are covered (#1587).
- Deferred follow-up items wait until their source PR merges or is closed, so they never reach a worker ahead of the code they review.

### Changed

- File-mode proof rows move to a gitignored `.rota/<kind>/<ID>.proof` sidecar, so `rota proof record` no longer dirties the worktree. Run `rota init` again to add the ignore rule (#1547).
- `rota item create --milestone` and `item field set --name milestone` refuse an unknown milestone with exit 3 on the file backend too. This used to be a silent write (#1588).
- `rota worker done` refuses a dirty or unpushed branch and reports done only after the PR exists.
- The train nudge leaves out merged PRs, bounced PRs and PRs with blocking findings. `review depth` reports when the depth rose after the last review, and `verdict add` says when that leaves a verdict missing.
- `verdict add` JSON: `skipped` is gone, and `filed`, `appended` and `filedWhy` describe the follow-up item.

### Fixed

- A gate verdict's request receipt is settled, so a same-id retry replays the verdict instead of hanging pending. Retry hints no longer suggest a retry that would be refused.
- `config set` (and the TUI config screen) report an autonomy rewrite even when the set after it fails.
- Contradiction timestamps, design, spike, plan and knowledge-hit stamps all come from one clock.

### Internal

- Config is read through injected seams in round, escalation, gate, knowledge, agents and postgate. The pane classifier moved out of `worker/poll.go`. Contributor contract docs were re-verified against the code and restamped.
- A new smoke section covers bundles end to end.

## Stats
98 commits, 163 files changed, +6123 −2293 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.21.0...v0.22.0

## v0.21.0 — 2026-10-21

Three autonomy levels replace the old on/off switch, rota records its own mistakes and offers to file them upstream, and rounds stop switching worktrees under a running gate.

### Changed

- `autonomy.level` takes three values, `off`, `roundtrip` and `auto`, for solo skills and rounds alike (#1101). `roundtrip` runs one item from brainstorm to ship without process questions. `auto` continues with the next ready item and turns on the round autopilot. Manual gates, `ship.mergeApproval`, `/rota-decide` and the human-only calls (product behavior, public names, breaking changes, scope cuts) stop every level.
- `round.autopilot` is retired (#1101). `rota round tick` and `rota round watch --autopilot` exit 4 unless `autonomy.level` is `auto`. `rota config fill` deletes the key, and `rota config check` names it under REMOVED in `config.json` or `config.local.json` (#1520).
- One-time migration: `rota config fill` (also run by `rota init` and `rota update`) rewrites an `auto` in a config stamped older than 0.21.0 to `roundtrip`, because the old `auto` meant one hop. A global `auto` gets the same rewrite, guarded by a `config.version` stamp file beside the global config. Setting `autonomy.level` on any layer stamps that layer, so an `auto` set after upgrading stays. `config set`, `config save-global` and `rota setup` report or follow the rewrite too (#1511, #1512). To keep running until the queue is empty, run `rota config set autonomy.level auto` once after upgrading.
- `rota round assign` and `rota round transfer` refuse with `gate-running` while a gate or train holds the land lock (#1480).
- Round assign skips accounts with no usable login and names the login problem when none is left.
- `rota verdict add --sha` binds a verdict to the commit the review package diffed, not the local branch ref.

### New

- `/rota-bugreport` and `rota bugreport` (#1175): a verb that fails with exit 70 records the mistake in `.rota/bugreports.jsonl`, agents can add one by hand, and the skill drafts a redacted report, checks for a duplicate and files it on the rota repo only after you say yes.
- `rota knowledge rm` deletes a knowledge bullet and its tier entry.
- `rota item section set` replaces one section of an issue body.
- `rota migrate milestone-files` moves milestone files left from file mode into the archive, and doctor warns while they remain.

### Fixed

- Knowledge hits are buffered in a gitignored file and folded by `rota knowledge tier fold`, so recording a hit no longer dirties the tree during a gate.
- GitHub issue edits go over REST and are verified by reading them back.
- A receipt rerun points at the pending call it duplicates. The smoke runner refuses foreign sections and runs without `.git`.

Refactors with no intended behaviour change: worktree containment, the Claude settings layout, machine secrets and the projects config dir each have one owner, and the CLI's git and pane-host reads go through injected dependencies.

## Stats
281 commits, 347 files changed, +10129 −1479 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.20.0...v0.21.0

## v0.20.0 — 2026-10-21

It's a Plan becomes an issue source, the global config becomes a real runtime layer with its own XDG dirs, and pane detection stops misreading quoted text as a limit or logout.

### New

- It's a Plan as an issue source (#1100): connection and doctor check, read and write verbs, claims, assign and close on merge, and `rota migrate` from a file backlog.
- The global config is a runtime layer under the project config (#1179), no longer only a seed for new projects. `rota config show/set/edit --global` and an inherit toggle in the config screen (#1180). `rota setup` offers to save its answers as global defaults (#1181). `ROTA_CONFIG_DIR` overrides the global config dir (#1186).
- Decision items: research findings, grilling refusals and a decision log, taught to vision, brainstorm and spike (#967).
- `/rota-docs` takes over docs maintenance from `/rota-ship --docs`, which is now a deprecated alias (#1098). `rota round accept` completes an architecture review that opens no PR (#1091).
- Bare `rota` run in HOME is a launcher, and `init`/`setup` refuse to run there (#1183). Stub skill installs are the default (#1099).

### Changed

- XDG layout: the project registry moves to the state dir (#1184) and the secrets fallback file to the data dir, forced to 0600 (#1185, #1221). A symlinked legacy file is copied, and a non-file one is left alone (#1220, #1253, #1254). Doctor reports both dirs.
- Round-only config keys move from `work.*` to `round.*`; `rota migrate config --apply` moves them, and `round start` uses exactly the configured slot count (#1097).
- Worker slots with no `round.accounts` entry inherit the orchestrator's `CLAUDE_CONFIG_DIR`, and doctor warns on a mismatch (#1171). The account check reads macOS Keychain credentials when the credentials file is missing or expired (#1176).
- A corrupt global config refuses every write with exit 70 and skips the save offer (#1180, #1223).
- The overlap check compares an open PR's changed files and names directory pointers as the cause (#1094, #1170).
- Refactors with no intended behaviour change: one body-file reader for the CLI (#1106), typed gate refusals (#1108), and single owners for merge-approval policy and escalation (#1105, #1263), review kinds and depth (#1230), worker env and config reads (#1225, #1228, #1229), the PASS-at-HEAD proof rule (#1149), the keepalive marker (#1150) and the stale-binary state (#1109).

### Fixed

- Pane classification: limit and logged-out phrases count only inside the harness dialog region, so a phrase quoted in a reply, diff or tool listing no longer marks a slot limited (#1212, #1246). Only "Login expired" and the bare "Not logged in" status line count as logged out (#1209, #1255). A footer with running shells or monitors reads as busy (#1156), and a relay clears an answered ROTA-BLOCKED (#1096).
- Gate and round: the bounce cap holds under concurrent writes (#1226). A second gate on one PR is refused with the real cause (#1095), and a gate marker whose pid was reused is replaced (#1126). The gate waits for the forge PR head before failing on a SHA mismatch (#1168). A retried assign resumes under its existing claim id (#1172), assign adopts the open PR of a done slot (#1090), and transfer and reconcile free a blocked slot whose PR merged (#1093).
- Process ancestry falls back to `ps` where `/proc` is missing (#1167). Orphaned `.extract-*` dirs older than an hour are reaped (#1120). `Depends on` is read from the issue body only (#1139). `--file-deferred` no longer copies the finding title into AC-1 (#1092).
- Smoke: a shard that dies without a summary is reported with its exit code and last output, and section 148 no longer dies silently (#1242). Worker wait tests no longer depend on wall-clock timing (#1266).
- Knowledge: lessons from round 29.

## Stats
132 commits, 476 files changed, +14746 −3442 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.19.0...v0.20.0

## v0.19.0 — 2026-10-20

OpenCode joins Claude and Codex as a worker kind, the gate runs an issue's Try it steps, and the merge train becomes the default when several reviewed PRs wait.

### New

- OpenCode as a third worker kind (#584). Pane classification covers the boot footer, busy, limits and bad-model states; briefs are pasted raw; the slot's account env passes through; `rota doctor` checks the install. Default Codex and OpenCode tier models ship for `round.tiers.*` (#1009); the OpenCode defaults need the built-in Zen provider, otherwise override all three tiers.
- Try it steps run in the merge gate after verify (#913), and again for each train member before landing (#1012). They run only for collaborators' edits, with an empty HOME and a scrubbed environment; untrusted steps are withheld from the worker brief. New `behaviour` verdict kind and `rota verdict add --transcript`.
- Typed worker outcomes (#1007). `rota worker done --outcome done|partial|failed --summary-file <f>` records three summary lines; the gate refuses a `partial` or `failed` slot until a relay or transfer. Stale completions are fenced with an attempt id (#982), and workers get a durable inbox that `worker done` must drain (#1013).
- Round pacing and cost controls: `round.batch` caps open assignments (#1016); `round.profile` fills the tiers from a named model profile (#973); `round.freshAt` transfers to a fresh slot instead of relaying again (#981); `plan.criticHarness` runs the level-4 plan critic on another harness (#1001).
- Merge train as the default (#1048). `round wait` and `round watch` print a train nudge naming the PRs when two or more reviewed PRs wait, after every autopilot tick (#1064), and a nudge to assign a done slot before gating (#1075).
- Review gets sharper. A review verdict finding carries `blocking`, only blocking findings count as a bounce, and `rota verdict add --file-deferred` files the rest as items (#999, #1020). Review depth lifts on a one-way door, scope drift or a risky path (#909). `light` depth now runs the Spec reviewer (#916).
- New skills and modes: `/rota-answer` puts pending decisions to the maintainer one by one (#995); `/rota-capture --triage` handles issues filed by others (#994); `/rota-init` suggests config values from the project (#1034); `/rota-qa uat` and `ship.uat` add human acceptance (#991); `/rota-refactor --map` warns when the map is stale (#1008); `/rota-pause --report` writes a session summary (#970).
- Session guards: `work.contextGuard` warns or pauses a `/rota-work` session before its context fills (#988); `research.packageCheck` screens new dependencies against the registry (#990); `brainstorm.edgeProbe` adds an edge and prohibition probe (#985); `rota plan check` warns on oversized plans (#987) and checks that tasks honor the item's decision comments (#998).
- `rota receipt show` answers whether a lost write applied (#984). `rota milestone status --to shipped` exits 4 while the milestone has open items or unticked criteria, unless `--force` (#972).

### Changed

- Defaults that move: `work.herdrGroupSlots` is on (#920), the round tier keys for Codex and OpenCode have values (#1009), a bad `round.*` key exits 2 on status, reconcile, assign, start, architecture, wind-down and watch (#980), and `round escalate send` requires options and a recommendation (#1000).
- Gate and review rules tightened: a FAIL verdict blocks, a merged PR drops out of review whatever the verdict (#1042), needs-info issues are not ready in `round candidates` (#1043), and a PR carrying a superseded attempt's commits is gated without misfiring during a transfer (#997).
- Autopilot tick policy moved from `cli` into `roundtick`, and the tier walk, issue-branch name, recorded-review lookup, registry slot decode and round config load each have one owner (#1059, #1074, #1049, #1047, #1003, #980). No behaviour change intended.
- Knowledge: lessons from rounds 22 to 28; entries store a commit sha beside the date (#971).

### Fixed

- Watch and relay: `round watch` no longer reports stale or placeholder done lines (#1025); a ROTA-DONE that predates the last relay is ignored (#874); an unseen relay gets a fallback window when stall detection is off (#1035); herdr dispatch waits out `agent_pane_busy` before failing (#1033); the gate counts a done by event seq, not a stamp (#1056).
- Limit detection skips echoed orchestrator blocks (#887), reads phrases per slot kind (#882), and the limits feed no longer resubscribes after a stop or times out before the first pass (#996).
- `install.sh` installs its cleanup traps before `mktemp`, so no temp dir leaks (#1024); `KNOWLEDGE.md` edits are locked (#896); `round bounce --slot` refuses names outside the pool (#886).

### Documentation

- Round 28 train default, nudges and the idle table; the plain-orchestrator comparison re-judged and published in the user docs (#1021); OpenCode workers; triage, deferred findings and Try it runs; the `KNOWLEDGE.md` lock; the unknown-slot bounce exit 4; limit detection and the `release milestone-check` line.

## Stats

339 commits, 462 files changed, +19496 −2321 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.18.0...v0.19.0

## v0.18.0 — 2026-10-18

Milestone breakdowns get a shape and a check, workers report through typed events with an unverifiable state, and the round verbs carry request ids and receipts.

### New

- Milestone breakdown shape (#853). A milestone lists its `## Capabilities` and checkbox `## Acceptance` criteria; a child issue declares `## Change` (`ADDED|MODIFIED|REMOVED|RENAMED <capability>`, `Serves: M08 AC-2`, Reason and Migration on REMOVED) and copies the capability names into `## Touches`, so siblings on one capability clash in `round candidates`. `rota milestone check <MNN> [--strict]` names every gap; `rota migrate milestones` converts old bodies. `skills/references/breakdown.md` owns the shape for `/rota-plan`, `/rota-vision` and `/rota-capture`.
- Typed worker events (#819) and an unverifiable slot state (#820). Workers push done, blocked, question and heartbeat events to a durable record that the orchestrator reads before the pane; a newer event outranks a stale pane. Contact loss is `unverifiable`, distinct from `dead`, with a bounded herdr wait, a forced reclaim and a loud outage path.
- Request ids and receipts on the state-writing round verbs (#822). A retried `assign` or `transfer` after a flaky forge call replays its receipt instead of acting twice; inputs are fingerprinted by content, a corrupt receipts file is refused, and the store is capped.
- `rota skills get` and `list`, with an opt-in stub install (#821), so installed skill copies stop drifting from the binary after `rota update`.
- `rota item create --batch-file` files a JSON array in order and reports the ids already filed when a record fails part-way; placeholder titles are refused on every create path (#838).
- herdr slots open as linked worktree workspaces behind `work.herdrGroupSlots`, and a Claude Code dialog on the prompt line is read as a dialog, not a draft.

### Changed

- Kind switches moved behind the `Harness` interface (#584) and the autopilot tick mappings into `roundtick`; tracker close reasons, worker event kinds, the registry timestamp and the Linear read-versus-write split each have one owner.
- Knowledge: lessons from rounds 19 to 21 and from #853 (gate hygiene, stale verdicts, sidecar briefs); the orchestration and Smoke testing topics are split into facets.

### Documentation

- Worker events, `skills get`, the stub install, unverifiable slots, batch item create, dialog-aware dispatch, the breakdown shape and the two new milestone verbs; the `--force` caveat and the hedged orca read.

## Stats

87 commits, 209 files changed, +7807 −1056 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.17.0...v0.18.0

## v0.17.0 — 2026-10-15

Jira and Linear as issue sources, machine-wide tracker connections, and the issue source split from the forge

### New

- **`rota connect`**: tracker connections are set up once per machine, not per project. Secrets go to the OS keychain and never pass through argv, `.rota/`, logs or URLs. `rota connect add|list|test|remove`.
- **Jira as an issue source** (`issues.source: jira`), over the REST API, for both Cloud and Data Center. A connection has to say which one it is (`--deployment cloud|datacenter`); `*.atlassian.net` sites are assumed to be Cloud. Claims are `Claimed by <id>` comments, ordered by the time the server recorded them. Proof and handoff state live in issue properties. The gate closes the issue after the merge. If that close fails, the claim stays and the gate warns.
- **Linear as an issue source** (`issues.source: linear`), over the GraphQL API. Rota's hidden state is kept in issue attachments, which Linear shows as "rota state" links.
- **Tracker keys as issue IDs**: `PROJ-123` works anywhere a number did: `Depends on`, escalations, approvals, `rota issues` verbs and round assignment.
- **`rota ship strategy`** reports how a branch lands: `direct`, `pr` or unset. A local forge always lands direct.

### Changed

- **`issues.source` and `forge.provider` replace `backlog.backend` and `issues.provider`.** The issue source (`file|github|gitlab|jira|linear|forge`) is now separate from where PRs go (`auto|github|gitlab|local`), so issues can live in Jira while PRs go to GitHub. `issues.source: forge` covers umbrellas whose sub-repos are split across GitHub and GitLab. A project that hasn't migrated keeps working: the legacy keys still decide. `rota migrate source --apply` rewrites them.
- **Gate:** it can now merge the second PR of a split issue, following the slot's registered branch. An issue labelled `partial-slice` stays open when its first slice merges. Gate steps that read the forge are skipped when there is no `origin` remote.
- **Tracker REST layer:** a POST that gets a 5xx back is never sent again, because the mutation may already have landed. Read-only GraphQL goes through a path that retries but refuses to run mutations.
- **`rota doctor`** fails when a Jira source has no project or connection configured.

## Stats

41 commits, 272 files changed, +14952 −1253 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.16.1...v0.17.0

## v0.16.1 — 2026-10-14

One owner per rule across round, gate and doctor; tests own their clocks

### Changed

- **Internal refactors from the round-17 architecture review (#772–#783).** Each scattered rule now has a single owner: item-ID comparisons go through `worker.NormID`; git changed-paths and remote-base reads go through `git.ChangedPaths`; candidate scope and roster slot selection live in `round`; review-loop and limit-reading policy moved out of `cli`; worktree-ownership rules moved into `ship`. The unused `land.Policy` table is gone.
- **Gate targets:** a gate target's issue is resolved once and returned on the result. It stays correct when the gate rewrites an external PR's branch or adopts an existing PR.
- **Idle rule:** a busy slot or an adopted (external) slot is no longer idle. Implicit assign, best-of and the limit watcher all skip them, and quota counts an adopted slot as held.
- **`rota doctor` accounts check:** it uses the worker's credential rule, so a credentials file with no access token now fails the check.
- **Clocks:** ledger, audit and status clocks go through the caller's `Env`, so tests can pin timestamps end to end.
- **Forge CLI:** a missing forge CLI is reported as a tracker error kind, not just message text.
- **Status TUI:** the round status TUI builds its first frame from the report.

## Stats

22 commits, 113 files changed, +1722 −994 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.16.0...v0.16.1

## v0.16.0 — 2026-10-11

A git guardrail hook for workers, a Codex plugin built at release, and a sturdier merge gate.

### New

- **`rota hook guard`**: a PreToolUse hook that stops a round worker's agent from running git commands outside its own worktree and branch. Three bypasses are closed.
- **Codex plugin**: release now builds a symlink-free Codex plugin and marketplace and publishes it to the `codex` branch, but only after the binary release succeeds.
- **Skills**:
  - `/rota-decide --supersede` and `--retire`; readers skip retired decisions.
  - `/rota-learn --retro <session-id|path>` audits how a past session found information and was steered.
  - `/rota-capture` checks for duplicates, shipped work and decisions before filing.
  - `/rota-debug` and `/rota-pause` redact secrets in evidence and handoffs.
  - Manual-only skills are now enforced on both Claude Code and Codex.
- `SCOPE.md` and issue templates for bugs and ideas.

### Changed

- **Claude Code plugin**: hooks moved from `plugin/hooks/` to `hooks/` at the plugin root, and `plugin.json` drops its `hooks` field. This clears the plugin directory's checklist warning; the SessionStart hook still fires.
- **Corrupt worker registry fails closed.** If `.rota/workers.json` doesn't parse, verbs that write it refuse instead of treating it as an empty pool.
- **`round transfer` runs the same preflight as `round assign`.** It now honours `model:` labels and refuses on a missing tier model, exhausted quota or an out-of-scope item.
- **PR URLs** are parsed in one place. A self-hosted GitLab merge request URL without `/-/` now resolves to GitLab. Suffixes like `/files` and `?query` are accepted.

### Fixed

- `round reconcile --apply` parks a slot whose PR merged even when its tab is dead, instead of leaving it as drift that needed `round reclaim`.
- `round watch` and `worker poll` no longer report a freshly dispatched slot as dead.
- The merge train no longer reports a failed e2e tier as skipped.
- Gate runs no longer grow `GOCACHE` without bound; `rota doctor` warns when its disk is low (`go-cache-disk`).
- The gate pins the invoking worktree's HEAD across pass, fail and interrupt.

### Internal

Two architecture reviews' worth of refactors, with no behaviour change: one pre-merge sequence and one verify-tier runner shared by the gate and the train, `round.Env` built from one constructor with explicit account picking, one upward root walk, clock and exec calls behind seams, host kinds and capabilities owned by `internal/host`, shell quoting through `shlex`.

### Docs

README section on the Claude Code plugin; prep guides for the Anthropic plugin directory and awesome-claude-code listings.

## Stats
78 commits (129 with merges), 298 files changed, +7736 −1969 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.15.0...v0.16.0

## v0.15.0 — 2026-10-09

rota now installs as a Claude Code plugin, rounds keep a ledger you can summarise, and review depth and state writes are stricter.

### New

- **Claude Code plugin.** `/plugin marketplace add l4ci/rota`, then `/plugin install rota@rota`. The plugin serves this release's skills and adds `/rota:rota-install`, which installs the matching binary (Homebrew, else the install script) and runs `rota doctor`. A session-start line points at it when the binary is missing or the wrong version. `rota doctor` and `rota skills status` count the plugin cache as a skill root. (#602)
- **Round ledger.** Every assign, done, bounce, gate and merge goes to `.rota/ledger.jsonl`; `rota round summary` (also printed by `wind-down`) shows wall time, bounces, gate outcome and quota share per issue, slot and account. (#574, #613)
- **Review depth policy.** `ship.review` takes `full`, `light`, `none` or a policy by diff size and labels; `rota review depth` shows the result. `rota worker gate` refuses a branch without the verdicts its depth needs, recorded at the current head. (#581, #642, #662)
- **More round tooling:**
  - worker-side PR review loop: `rota round review-relay` (#577, #611)
  - `rota worker adopt` for worktrees another tool started (#580, #617)
  - scope overlap on declared `## Touches`, not only files (#575)
  - conflict-minimising merge order in trains (#583)
  - quota-aware slot cap and Codex limit detection (#578)
  - per-slot port ranges and a doctor `ports` check (#576)
  - the orchestrator's handoff note surfaces on `round start` (#621)
- Partial topic matching and topic listing for `rota knowledge` and `rota decisions`. (#582)

### Fixes

- **State writes fail loud.** Registry writes are re-read and verified. A corrupt `workers.json` is refused instead of reset. `rota reap` refuses when the registry cannot be read, and `reconcile --apply` skips repairs whose host or forge read failed. `assign`, `transfer` and `report` exit non-zero when the ledger row is not written. (#579)
- `install.sh` no longer stops when `minisign` is missing: it verifies the sha256 and warns; `ROTA_STRICT=1` keeps the old fail-closed behaviour, with tighter parsing. (#599, #612)
- `rota worker gate <PR>` gates the PR's own branch after the slot has moved on. (#648)
- Process liveness handles zombies, and the herdr pane id is resolved in one place. (#593, #594)
- The no-verify refusal (empty `test.full` and `test.e2e`) uses one rule in the gate, the train and doctor. (#590)

### Docs

- The README and install page lead with the single-agent path and Homebrew. (#600)
- rota skills are listed for Codex, skills.sh, the Hermes hub and `llms.txt`. (#605)
- Round 11 and 12 behaviour is documented; contract docs re-stamped. (#671)

### Internal

- Env and Deps seams for the gate, train, accounts and CLI env reads (#591, #652, #653, #654). One owner each for the park branch name and the first-line helpers (#651, #596). Terminal escape stripping was rewritten (#592).
- The merge gate now runs `gofmt`, and a test that only passed with a developer's Claude config was fixed. (#672)

## Stats
196 commits, 465 files changed, +16776 −1839 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.14.0...v0.15.0

## v0.14.0 — 2026-10-08

Interactive terminal screens behind `--ui`, a faster `round status`, and a merge gate that checks the merged code before it merges.

### New

- **Terminal screens (`--ui`).** A new global flag opens a command's screen instead of printing its result. Plain and `--json` output are unchanged, and `--ui` is refused off a terminal or with `--json`.
  - `rota config` (also `config edit`): keys grouped by section with a description, type and choices for each; `Enter` edits, `l` writes to `config.local.json`, `r` resets.
  - `rota projects`: status of every registered project; `c` cleans up, `d` removes, `n` runs `init` in a new directory.
  - `rota round status`: live slots, review queue and blocked candidates, refreshed every 5 seconds.
  - Read-only views for `doctor`, `worker account list`, `backlog list`, `knowledge stats` and `decisions stats`.
- **The palette is a hub.** Entries with a screen open it in place, and `q` returns to the list. Split and tab view are one View toggle, shown only in a herdr round.
- **`rota projects remove <dir>`** drops one registry entry and leaves the directory alone.
- **`rota decisions stats`** lists the decision topics, like `knowledge stats`.
- **Config key metadata.** `config show --json` gives every key its type, group, description and choices, and `docs/reference/config-options.md` is now generated from the schema.
- **herdr sidebar labels** show each worker's slot, task and state.

### Changed

- **The merge gate checks the merged code first.** It asks the forge whether a PR is mergeable, then runs your checks on a scratch merge, and merges only if both pass.
- **`round status` is about three times faster.** Identical forge reads are made once per command (45 calls down to about 16 on this repo). `round watch` and the autopilot start every poll from fresh data.
- **Rounds hold up better on herdr.** `round wait` survives a dropped event stream, reads a finished turn from herdr's completion counter, and explains states it does not know.
- `rota doctor` warns early when `test.full` is empty, and `release.versionFile` is now a config key.
- The `config edit` prompt loop is replaced by the config screen. On a dumb terminal, use `rota config set`.

### Fixed

- Assign and transfer no longer report false overlaps: closed issues are skipped, and an issue's comments are no longer read into its `## Files` list.
- `/dev/null` is no longer taken for a terminal, so `--ui`, the palette and `setup` refuse it.
- Removed the unread `issues.filterMineOnly` and `issues.providers.*` keys. `config check` lists them as removed and `config fill` deletes them.

### Docs

The README now leads with what rota is and shows a round in action, and the onboarding, usage and reference pages were updated for these changes. The verb contract moved to `docs/contributing/contract/`.

## Stats
65 commits, 287 files changed, +12080 −2800 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.13.0...v0.14.0

## v0.13.0 — 2026-10-07

Stricter merge gate, best-of-2 rounds, generated subagent definitions, and test tiers you can configure.

## Breaking

- `rota worker gate` and `rota worker train` refuse to merge when `test.full` and `test.e2e` are both empty. Pass `--no-verify` to merge without verification. (#474)
- The gate refuses a round PR whose body has no closing keyword for the slot's issue. Add `Closes #N`, or label a partial slice `partial-slice`. (#477)
- The gate and the train refuse a PR with a recorded FAIL verdict. (#449)

## New

- **Best-of-2 rounds.** An issue labelled `best-of:2` goes to two workers at once, by default one Claude and one Codex. The orchestrator picks the better PR with `rota round pick`, which closes the other. The gate refuses either attempt until the pick is made. (#489)
- **Generated subagent definitions.** `rota agents write` writes `.claude/agents/rota-{explorer,implementer,reasoner}.md` from new `roles.*` config, plus `.codex/agents/*.toml` when Codex is configured. `rota init` runs it, and `rota doctor` reports missing or out-of-date files. (#487)
- **Round setup.** `round.workerKind` sets the project's default worker harness. `rota round assign` reserves smoke section numbers. `work.itemTimeoutMinutes` caps how long one item may run. New slot worktrees run `work.envSetup`. (#472, #475, #439, #450)
- **Gate and train.**
  - `rota worker gate <PR>` gates any open PR, not only round PRs.
  - A stale branch merges when `git merge` is clean, even if both sides changed a file.
  - Gate and train share one land lock per repo.
  - With `test.fullWhere ci` they wait for CI checks.
  - `test.e2e` runs once on a train's merged tree.
  - The train caches passing verdicts.
  - An exclusion ledger lists tests known to be red. (#479, #480, #445, #411, #408, #451, #452)
- **Test tiers and proof.**
  - Test tiers are declared in config.
  - Every tier runs in an isolated environment.
  - `rota proof record` runs a check and records its result.
  - Acceptance criteria get AC ids that only proof can mark as met.
  - `rota worker done` refuses a finished slot that has no `test.fast` proof.
  - `work.tdd` can be turned off. (#379, #441, #420, #442, #440, #407)
- **Planning.** `rota plan check` checks that every criterion maps to a task and every task has a Verify step. Level-4 items get a critic step. A planning-dial rubric says when an item needs more planning, and plans cite the knowledge they rely on. (#458, #457, #453, #455)
- **Doctor.** Warns when the installed `rota` is older than its source checkout. (#473)

## Fixed

- `rota worker gate` names the real reason local main cannot fast-forward, and says when it skipped checking the merged tree. (#483)
- A no-break space after Claude Code's prompt marker no longer breaks parsing of the prompt line, and `rota` refuses to send into a pane that holds a human's draft. (#438, #429)
- `{files}` expansion includes untracked files and diffs against a remote base that is ahead. (#418, #422)
- `rota worker done` runs from a slot worktree. (#456)
- CI: git housekeeping no longer races fixture copies in the scenario tests, and the nightly smoke job installs minisign. (#486)

## Internal

- One mapping from domain errors to exit codes, and one owner for the Claude config folder and skill folders. (#482, #478)
- Assign and transfer share one worker-delivery module, and the item verbs moved into `backlog`. (#425, #430)
- Contract docs carry a verified sha, and doclint guards them against drift. (#447)

## Stats

192 commits, 295 files changed, +14,739 −1,349 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.12.0...v0.13.0

## v0.12.0 — 2026-10-06

Codex workers on your own account, per-issue harness and model labels, leaner skills, and a fix for slot worktrees vanishing mid-round.

### New

- **Pick a worker's harness and model per issue.** Label an issue `harness:claude` or `harness:codex`, and optionally `model:<id>` (file backend: `Harness:` / `Model:` fields). `rota round assign` picks them up; `--kind` and the new `--model` override them. `candidates` and `status` show the choice. `/rota-capture` adds the labels when you name a harness or model.
- **Codex workers use your default Codex account.** No per-slot login. Optional `work.codexAccounts` spreads slots across several Codex homes, like `work.accounts` does for Claude.
- **No Codex version pin.** Preflight checks that `codex --help` lists the flags the launch line uses. `--accept-codex-version` is now a no-op.
- **Config:** `rota config edit` (an interactive editor, also reachable from the bare `rota` palette), a global config that seeds new projects, and `rota projects cleanup` to prune stale project entries.
- **Rounds:**
  - Split layout names the tab `rota` and the pane `orchestrator`, keeps the CLI on top, and is remembered per round.
  - `rota round bounce` caps review bounces.
  - `transfer --tier`.
  - PR bodies gain `## Rulings`, proof evidence and a door/blast-radius line.
  - Briefs carry the item's Out of scope section.
- **Skills:**
  - `/rota-review` runs separate Spec and Standards reviewers.
  - `/rota-learn --retro` turns mistakes into guardrails.
  - `/rota-debug` builds a feedback loop before guessing, and ranks hypotheses.
  - `/rota-work` resumes from `Task:` trailers.
  - `item create --depends-on` orders items.
  - Behavioural evals cover skill triggers and the core skills.

### Changed

- **Skills are shorter and easier to follow.**
  - Each SKILL.md keeps the happy path inline and moves rare cases into per-skill files.
  - Each workflow opens with a copyable step checklist.
  - Duplicated rules across `skills/references/` now have one owner file (-10% words).
- `rota config show` and the editor show the value rota actually uses, including defaults behind a local `null`.
- The `blockedBy` for a Codex launch problem is now `codex flags` (was `codex version`).

### Fixed

- `rota ship pr` deleted the worktree it ran in, so a round slot could vanish mid-round. Ship verbs now never remove slots, the current directory, or a worktree with changes.
- Model ids from labels, fields and `--model` are validated before they reach the shell launch line.
- **Gate:**
  - The lock stays exclusive during stale-lock takeover.
  - The smoke leak guard no longer overwrites concurrent edits.
  - The gate and runner scrub HOME, XDG, SSH and host variables.
- **Rounds:**
  - `worker poll` lets the last sentinel decide a slot's state.
  - `reconcile --apply` parks slots whose PR merged, so `watch` no longer loops on them.
- **Merges:** merge-abort failures are reported with recovery steps instead of claiming a clean abort.
- **Items:**
  - Debug items get one canonical identity for the Iron Law count.
  - Item plans load without a milestone.
  - Removing the last backlog bullet works without a trailing newline.
  - `item rm` recognizes rota-written flat archives.
  - Archive, reopen and remove keep items across failed or concurrent transfers.
- **Other:**
  - GitLab changed-file lists paginate correctly.
  - Skill evals fail on failed model calls.

### Internal

Large refactors with no behaviour change:
- one merge module for branches and PRs;
- typed worker-registry rows;
- a single host-factory seam and clock on Deps;
- config typing centralised;
- one fake for round tests.

## Stats
107 commits, 440 files changed, +16005 −5435 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.11.0...v0.12.0

## v0.11.0 — 2026-10-05

Split and tab layouts for herdr rounds, an interactive palette on bare `rota`, and leaner CI.

### New

- **`rota layout split|tabs`.** Arranges a round's herdr panes: the orchestrator full height on the left, workers in columns two high to its right, or one tab per worker. It only moves live panes, so nothing restarts. Bare `rota layout` shows each project's current arrangement.
- **Palette.** Bare `rota` in a terminal opens a menu with the banner, version, project and round state. Orchestrate is preselected, so `rota` then Enter works as before. Pipes, `--json` and arguments skip it.
- **`rota repo add|rm`** edits the umbrella registry without re-running `rota init umbrella`. (#182)
- **Skills for every account.** `rota skills install|update|status` cover each `work.accounts` config dir as well as the current one; `--current-account` limits a run to the current dir. `rota doctor` flags an account whose skills lag the binary. (#179)
- `/rota-work` runs `/rota-qa run` after a cycle when `qa.afterWork` is on.

### Removed

- `debug.competingHypotheses`: no code ever read it.

### Fixed

- A test flake where git's background housekeeping wrote into a test repo during cleanup. (#184)
- The `/rota-ship --undo` preview no longer calls plan files gitignored.
- Two mermaid diagrams in the docs failed to render.

### Internal

- CI is one cached workflow that runs on main and on ready PRs, cancels superseded runs and times out after 15 minutes. (#183)
- The bracketed item-ID regexes come from the central ID grammar. (#176)
- An audit corrected the user docs against the code and skills, covering both backlog backends.

### Stats
18 commits, 96 files changed, +3925 −457 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.10.1...v0.11.0

## v0.10.1 — 2026-10-05

The orchestrator now starts under a configured account; skills moved under skills/.

### Fixed

- `rota orchestrate` (and bare `rota`) started Claude under the default `~/.claude` and ignored `work.accounts`. It now starts under your `CLAUDE_CONFIG_DIR` if set, else the `work.accounts` entry with the most headroom, else the first one listed. `rota keepalive run` takes `--config-dir`, and `rota orchestrate --dry-run` names the account. (#178)

### Docs

- The first-round guide covers tmux next to herdr, and its permission example allows `glab` as well as `gh`.

### Internal

- Skill folders and `references/` moved under `skills/`. The installed skill layout is unchanged. (#177)
- `.rota/gate-audit.jsonl` is gitignored in this repo.

### Stats
6 commits, 81 files changed, +255 −97 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.10.0...v0.10.1

## v0.10.0 — 2026-10-05

Continuous rounds with a sharded merge gate, an easier start, and a large internal cleanup.

### Breaking

- `autonomy.level: loop` is gone. Use `auto`.
- `rota issues list` and `/rota-capture --from-github`/`--from-gitlab` are removed. With `backlog.backend: issues`, the tracker already is the backlog.
- `rota-learn` no longer verifies by default. Pass `--strict` to opt in.

### New

- **Getting started.** Bare `rota` runs `rota setup` (an interactive config walkthrough) in a directory without `.rota/`. Otherwise it launches the orchestrator, in a herdr session when you are outside a multiplexer. `rota projects` lists every rota project on the machine.
- **Continuous rounds.** A slot frees as soon as its PR opens, so workers get the next issue without waiting for the merge. New verbs: `rota round watch` (it wakes the orchestrator on any slot, PR or escalation change), `rota round tick` and `--autopilot` for mechanical assign and gate, `rota worker train` (verify several PRs in one gate), and an `open` round scope.
- **Automatic architecture review.** After `round.architectureEvery` non-refactor issues (default 20), or when the queue runs dry with a slot idle, the round mints a review item and assigns it. Its findings become issues. A review finishes with `ROTA-DONE <slot> issues:#a,#b` instead of a PR. `/rota-refactor` is now this findings-first review.
- **Orchestrator harnesses.** Claude Code, Codex, Hermes and opencode can run the orchestrator.
- **Faster gate.** `test/gate.sh` runs validate, doclint, vet, `go test -race` and four smoke shards at once. It takes about 150 s instead of about 590 s, and only one gate runs per machine. Workers run targeted checks only. The full gate runs once, at merge.
- **Safer merges.** The gate merges the exact SHA it verified, through the tracker adapter (gh and glab). Releases require a `.minisig` for every asset, and `install.sh` verifies minisign signatures.
- **Doctor** warns on low disk. The gate fails when tests leak temp files.

### Fixed

- Dispatch submits a brief left unsent on the prompt line, and only when the agent is idle.
- `round candidates` and `round assign` skip issues that already have an open PR.
- The tmux host detects a booted Claude Code 2.1.289 pane.
- Slots stay usable after `rota migrate issues` runs mid-round.
- Flaky tests are fixed: the fsio concurrent-writers lock budget, the smoke 108 busy pane and the smoke 110 prompt marker.

### Internal

Three architecture reviews ran in this cycle, and every finding is merged. A domain module now owns each of these:
- the item ID grammar
- git and subprocess runners (`internal/git`, `internal/proc`)
- state paths (`rotastate`)
- backlog backend selection
- tracker construction
- the typed worker registry
- the round host resolver
- the ship flow (`internal/ship`)
- migration (`internal/migrate`)

Other changes:
- Verb files and frozen suites are named by domain instead of by port phase.
- Every golden can be regenerated with `-update-golden`.
- The CLI keeps its dependencies on `Ctx` instead of in package globals.
- Skills are leaner: no banners or task-list ceremony, issue-first IDs, a single review pass and one merge owner.

### Stats
155 commits, 634 files changed, +30286 −18950 lines

**Full changelog:** https://github.com/l4ci/rota/compare/v0.9.0...v0.10.0

## v0.9.0 — 2026-10-04

rota was hv-skills. The CLI moved to a new repo with a fresh history, and what would have been hv-skills 5.0 is rota 0.9.0. Older history stays in hv-skills.

rota moves the mechanics into a Go CLI and adds autonomous rounds: an orchestrator drives parallel workers, each in its own worktree, from GitHub issues.

### Upgrade
Everything is renamed: binary `rota`, skills `/rota-*`, state folder `.rota/`, env vars `ROTA_*`. Install with `curl -fsSL https://raw.githubusercontent.com/l4ci/rota/main/install.sh | sh` or `brew install l4ci/tap/rota`, then run `rota skills install` to put the skills in place for Claude Code and Codex. `rota init` sets up a project. Projects that still have `.hv/` move over with `rota migrate`. There is no plugin and no `npx` install. Binaries are checked against `checksums.txt` (sha256). That is an integrity check, not proof of who built them; signatures are planned.

### New
- **Autonomous rounds.** `/rota-orchestrate` and `rota round` (start, candidates, assign, wait, status, reconcile, escalate, wind-down) run Claude or Codex workers under herdr or tmux, or as subagents in solo mode, with per-worker model tiers and merge policy.
- **Rules enforced in code.** Manual-gate registry, typed review and QA verdicts, the debug Iron Law, and a verified merge gate (`rota worker gate`).
- **Keepalive.** Orchestrator handoff on a full context, restart in the same pane, and usage-limit handling (sleep to reset or switch account). With `orchestrator.switchOnUsage` on (off by default), the orchestrator moves to another account before it hits the limit.
- **Codex.** Codex workers with a per-slot `CODEX_HOME` (each slot logs in separately), a version check in `rota doctor`, and no tier map required. Skills follow the Agent Skills spec so Codex discovers them.
- **Install.** `install.sh` downloads the release binary, checks it against `checksums.txt` and refuses a mismatch. A Homebrew formula is pushed to `l4ci/homebrew-tap` on each release. The skills ship inside the binary.
- **Release pipeline.** goreleaser builds `rota` for linux and macOS (amd64, arm64) from a version tag into one draft release; `rota release publish` finishes it, and the version bump reaches the branch last. The release workflow refuses a tag that does not match `VERSION`.
- **Helpers are verbs.** Every helper is a `rota` verb with `--json` output and stable exit codes.
- **Skills trimmed.** Capture hands off to work, `/rota-work` with no argument suggests the next item, and init, config, update and migrate are `rota` verbs. `/rota-ship`, `/rota-capture`, `/rota-release` and `/rota-pause` keep only the judgment calls.
- **`rota update` and `rota doctor`.** `update` reports how the binary was installed and prints the matching upgrade command; `doctor` and `rota reap` cover preflight and cleanup for rounds.
