# Running rounds on rota

This is the brief for rounds on this repo: the gate, the repo rules and the roster. It is not the
user guide. How a round works for any project is in [Parallel rounds](../usage/parallel-rounds.md).

The orchestrator reads this file and `rota-orchestrate` before it runs or joins a round. A worker reads
[`skills/references/worker-contract.md`](../../skills/references/worker-contract.md); `rota round assign` points it there.
Set `round.brief` to this file's path to make the assignment pointer name it as well.

## The gate

The full gate runs once, at merge: `rota worker gate` runs `test.full` on the merged
tree through `bash test/gate.sh`: the doc lints (`bash test/doclint.sh`: validate-skills, prose pins, the
`.worktrees/` decoy check, that every `rota` verb the docs name exists, and the contract-doc stamps below), the grep gate (`bash test/grep-gate.sh`), the gofmt check (`bash test/gofmt.sh`, the same `gofmt -l` CI runs), `go vet ./...`, `go test -race -timeout 30m ./...`
and the smoke suite in shards (`ROTA_SMOKE_SHARDS`, default one per two cores, 1 to 4), all at once.
The Go tests start `internal/worker`, `internal/round` and `internal/cli` in separate processes alongside the remaining packages, so the largest packages do not wait for a package slot.
The measured gate median is about 10 minutes; use `rota test-audit` for current timings.
The gate takes a machine-wide lock, so two gates never overlap, and
keeps one log per check. After all initial checks finish, an eligible failed Go package or smoke shard
runs once more, alone, on the same clean tree. More than three failed Go packages skip all
package retries. Go retries bypass the test cache; smoke retries use the original shard's
section list and require an assertion failure plus the runner's failure summary after its
guards complete. Infrastructure failures stay red, and `--smoke-only` never retries.
Both retry helpers read `internal/flakeledger/infrastructure-markers.txt`; smoke
also reads its runner-only phrases from `test/gate-smoke-markers.txt`.
A passing retry prints `FLAKY` and feeds the verifier's
flake ledger; a second failure keeps the gate red. Validation, gofmt, vet, doclint and
grep-gate failures are never retried by this wrapper. Initial and retry logs stay separate;
Go logs remain human-readable with JSON in a side file. Failed runs retain their logs;
green runs remove automatic log directories (`ROTA_GATE_LOGS` explicitly retains logs).
Every check makes its temp files under one gate-owned root, and the gate fails if
any entry is left in it afterwards, so a run that leaks shows up as a red gate, not as a full `/tmp`.
The gate, fast tier, doclint, Python harness, smoke runner and video drift check export
`PYTHONDONTWRITEBYTECODE=1`, including when run standalone. Python imports leave no
`__pycache__` files in the checkout that would hold a later worktree reap.
The gate builds with `-trimpath` (it adds it to `GOFLAGS`), so each fresh scratch worktree reuses the Go build cache instead of adding a copy per path (#709).
Workers do not run it. The same goes for `test.e2e`: the gate and the merge train run it on the merged tree after `test.full`, and round PRs skip per-branch ship-time QA. Here `test.e2e` is the scripted stub-worker scenarios; see [E2E scenarios](e2e-scenarios.md).

An item may carry a `## Try it` section: `- <command>` bullets, each optionally followed by `expect: <substring>` lines. After
`test.full` and `test.e2e` pass, the gate runs the commands on the merged scratch tree, in order. Each runs with a scrubbed
environment: `PATH`, an empty temp `HOME` (with the XDG and `GH_CONFIG_DIR` dirs inside it, removed when the run ends),
the gate host's `GOCACHE`, `GOMODCACHE`, `GOPATH` and `GOENV` (non-empty environment values first, then `go env` for missing values), the slot's `ROTA_PORT_BASE`, `ROTA_PORT_BLOCK` and `ROTA_DB_SUFFIX`,
and git hardening: `GIT_SSH_COMMAND` set to an ssh that offers no identity, `GIT_CONFIG_NOSYSTEM=1`, `GIT_TERMINAL_PROMPT=0`,
and no `SSH_AUTH_SOCK`. No variable of the gate's own environment is passed on. This is not a sandbox, and the collaborator trust check below is the boundary. Two known gaps: ssh resolves `~` through passwd, not `$HOME`, so the gate user's `~/.ssh` stays readable; and `/proc/$PPID/environ` exposes the gate's own environment, tokens included. A step still runs as the gate's OS user, so any file that user can read is readable by its absolute path. Output is capped at 4 MiB;
a step that times out keeps the output it wrote, ending in a `[timed out: ...]` line. The commands come from an issue
body, so on a forge tracker they run only when the issue's author and its last editor are collaborators with write access
or higher, judged on the same body that is then run; otherwise the gate says why in a `BEHAVIOUR-SKIP` note and goes on (a skip is not a failure). GitHub is the only
tracker that can answer that; GitLab, Jira and Linear issues skip. A gate with no PR reads no origin refs and so no forge: a
forge item skips there too. A file-mode item body is read from the base checkout, so a
commit someone with push access landed put it there, and it runs unchecked. `round assign` makes the same decision for the worker's
brief: trusted steps are quoted in it, and when they would be skipped the brief says they are withheld and why, and not to run them. A non-zero exit or a missing substring bounces the slot; the transcript is
posted on the PR and saved under `.rota/qa-runs/behaviour/`. Commands run as written, so a repo that tests its own binary
writes `go run ./cmd/<x> ...`. No section, no run.

GitHub CI (`.github/workflows/ci.yml`: gofmt, `go vet`, `go test`, doclint with validate-skills) is a backstop, not
the merge gate. It runs on pushes to `main`, on PRs once they are ready for review (opened non-draft,
reopened, or marked ready; drafts are skipped) and on manual dispatch, not on every push to an open PR. A
newer run on the same ref cancels the older one. The local gate above decides whether a PR merges.

To reproduce CI's `go test` locally, run it with no developer state reachable. A test that only passes
with a real `HOME` or `CLAUDE_CONFIG_DIR` (for example by finding the installed rota skills) fails on CI:

```sh
env -i PATH="$(dirname "$(command -v go)"):/usr/bin:/bin" HOME=/nonexistent \
  GOCACHE="$(go env GOCACHE)" GOPATH="$(go env GOPATH)" go test ./... -count=1
```

A fixture that assigns a worker must carry its own `skills/references/worker-contract.md`; see `newScopeFx`.
Round fixtures use `round.Env.WithWorkerEnv` to wire worker operations and the round's
clock, environment, home and config reads from the same `worker.Env`. Tests that only
need a few worker operations can supply `Env.Worker` and the machine functions directly.

Before a PR, a worker runs targeted checks only, as the [worker contract](../../skills/references/worker-contract.md)
says: `rota test run fast`. In this repo that runs `test/fast.sh`, which maps the changed files to
`bash test/doclint.sh` (validate-skills included; skill, doc or markdown changes), `go vet` and `go test` for the
packages it touched, and the grep gate for Go changes (including tests, deleted files and module files).
Smoke selection includes added or changed sections and the focused mappings in `FAST_PATH_MAP`.
`test/fast-cli-sections.txt` classifies each CLI source file by the command-family sections that test it,
or records an explicit reason when no dedicated smoke scenario exists. These rows join `FAST_PATH_MAP`;
a new CLI source file without a classification stops selection before Go discovery. Package mappings
also cover plan stores, hooks and knowledge, including external knowledge and umbrella operations.
Test-only Go files and `testdata` keep their package and grep checks and select no mapped smoke sections.
Sections run once per invocation through `test/runner.sh` in a sandbox (sections are never executable
alone). `FAST_DRY_RUN=1 bash test/fast.sh <files...>` prints the complete selected checks.
`FAST_PRINT_PATH_CHECKS=1` is a read-only table probe: it prints path/check pairs for a batch of paths,
without loading the Go graph or executing checks. Section 120 uses it to check every mapping row and
independent command-family examples; normal and dry-run dependency discovery still fail closed.
Command exemptions name their command in the reason. The inventory rejects an exemption when a section
contains a literal invocation, including calls through wrappers and quoted command substitutions.
This check is conservative rather than a shell interpreter: commands assembled from variables and
indirect Go helper calls still need review; helper-only exemptions have an explicit allowlist.
Several workers running full suites at once
starve the CPU and turn time-budgeted tests into false reds. A stale branch does not need a re-run
either: the merge gate verifies the merged tree.

For source changes, fast-tier selection requires a complete Go dependency graph, including test
imports. A discovery failure stops both normal and `FAST_DRY_RUN=1` invocations with a diagnostic
before they report a plan or execute checks; partial graph output cannot produce green proof.

Every fast-tier run also executes the repository source guards, even for docs, unmapped paths
or an empty change. The runner discovers the tests to run from the test sources, validates
`test/treescan/registry.json` and runs them with the Go test cache disabled, so every invocation
executes the scans afresh. This step runs before the selected package checks.
`FAST_DRY_RUN=1` includes `plan: tree-scans` without executing the guards.

A source guard uses `internal/sourceguard.Walk(root, predicate)`. The shared walker visits
regular files once per invocation and supplies their on-disk and slash-separated relative
paths. It skips `.git`, `.worktrees`, `vendor`, `node_modules`, `testdata`, `dist`, the project
temp root, symlinks and nested checkouts (including `.claude/worktrees/` clones or linked
worktrees). Guards own their file selection, owner exclusions and violation predicate.
Walks are not cached, so a fixture changed between calls is scanned again.

A test using the walker joins the tier automatically: discovery follows its local helpers
across files in the same Go package. Tests that inspect fixed source files, docs or scripts
declare their scan with a `// rota:tree-scan` line in the test or helper's doc comment.
Discovery reads these declarations; disk reads and command names do not imply a scan.
The registry holds only `fixtures`: a declared scan that only inspects isolated fixtures
carries an explicit reason there and stays out of the tier. A fixture entry for a test that
no longer exists, has no declaration, or lacks a reason fails validation. Tests of tooling
behavior against mutated fixture trees run with their package rather than on every fast run.
Run `go run ./test/treescan --check` to validate the registry without executing its tests.

The source guards also check config environment isolation. Each `_test.go` file
that spells `ROTA_CONFIG_DIR` or `XDG_CONFIG_HOME` must import `internal/testiso`
or set `HOME` or `XDG_CONFIG_HOME` with `t.Setenv`. Tests in `internal/testiso`
are exempt because they run the isolation init themselves. This is a file-level
check; it does not prove every test path is isolated. Host-session scrubbing uses
`internal/hostenv` in Go and its generated `test/lib/host-env-prefixes` list in
shell. The exact names both sides drop are `hostenv.IsolationVars`, generated into
`test/lib/isolation-env-names`. `CLAUDE_CONFIG_DIR` (in `hostenv.ConfigVars`) is Go-only:
`test/runner.sh` pins its own config dir. After changing either list, regenerate its file
from the repo root with `go run ./internal/hostenv/gen > test/lib/host-env-prefixes` or
`go run ./internal/hostenv/gen names > test/lib/isolation-env-names`.
The shell harness resolves each missing `GOCACHE`, `GOMODCACHE`, `GOPATH` and
`GOENV` value before moving HOME/XDG, matching `rota test run` isolation. Supplied
non-empty values, including `GOENV=off`, take precedence; missing or unsuccessful
Go discovery adds no paths.
Git configuration isolation shares `internal/gitiso` between Go process setup and
fixture Git. It disables inherited global/system files and drops `GIT_CONFIG_COUNT`,
`GIT_CONFIG_KEY_*`, `GIT_CONFIG_VALUE_*` and `GIT_CONFIG_PARAMETERS`; shell
`isolate_env` follows the same policy. Tests can install scratch config after setup.
A non-nil `gittest.Runner.Env` is a complete caller-owned environment and keeps its
entries, including deliberate `QuietEnv` configuration.
The fast-tier wiring test runs for scanner or shared walker changes and with the Python
harness checks at the merge gate.

Round 50 measured `go run ./test/treescan` on base `9c89bab1` and the scan changes
at `a711d110` on the shared round machine:

| Scan-step cost | Base | After the scan changes |
| --- | --- | --- |
| Warm, two runs after warmup | 13.345s, 15.517s | 9.991s, 8.064s |
| Cold Go build cache, one run | 177.740s | 80.236s |

Cold runs used separate, initially empty `GOCACHE` directories and retained the module
cache. CPU contention differed between runs; these are observed samples rather than timing
guarantees. The round-50 orchestrator accepted the remaining 8–10s warm scan cost under
AC-2 of #2733 (orchestrator relay round 50). The two removed fixture-behavior checks still
run in the normal package suite.

If the merge gate fails, the orchestrator first runs it on `origin/main` in a throwaway worktree
(`.rota/KNOWLEDGE.md`, "Build & Tooling: Smoke testing: Gate & frozen records", entry "Pre-existing smoke failures: check main before
triaging your branch"). A failure that main shares pre-exists the PR and is captured as its own bug; otherwise the
orchestrator bounces the PR with the failing check.
New smoke sections take the number your dispatch assigns; do not pick one yourself, siblings are
numbering theirs at the same time. Start from `test/section-template.sh`.
Sections run under `set -euo pipefail`, so a bare `OUT=$(rota ...)` aborts the section silently when the
verb exits non-zero. Follow every capture of a rota call, including calls through section-local
wrappers, with `|| vfail` (defined in `test/lib.sh`), which
names the verb and its exit code. `python3 test/lint-sections.py test/sections` lists the bare captures,
quoted and multi-line ones included; `--fix` appends the handler.

Most of `cmd/rota`'s test time is the `TestFrozen*` scenario suites: each scenario runs the Go
binary and compares what it did with its record in `cmd/rota/testdata/frozen/`. A deliberate
behaviour change updates the record with
`go test ./cmd/rota -run '^TestFrozen<Suite>$' -update-frozen`; say why in the PR, since the jsonl
diff is the review. The 30m timeout is for a loaded box (#120).

The package goldens in `internal/*/testdata/golden/` (`internal/golden`) work the same way for
tests that call `golden.Check`: `go test ./internal/<pkg> -run '^TestX$' -update-golden`
rewrites the changed outputs if the rest of the test passes, and the JSON diff is the review.

Gate and train steps share `runLandingStage` for stopping and error propagation.
Their run functions wire named outputs into each step's explicit arguments. Gate
steps and helpers use one `gateRun` type; each step gets its own answer and scratch
fields, so mutable helper state stays inside that step. The gate source is split
into target resolution, record checks, freshness, verification, merge and
bookkeeping stages. Test a step with supplied inputs before adding a
whole gate or train fixture, and check that it leaves the caller's answer unchanged.

Gate and train runs share `Env`'s `git` and `isAncestor` helpers through an
embedded copy bound to their invocation context. Other helpers retain the original
environment and their existing context lifetimes. A git process that cannot start or
read a ref remains an error; only exit 1 means "not an ancestor". Normal train
git reads, merges and ancestry checks use this context, including planning,
diagnosis and integration assembly. Tests can give
`Env.Ctx` a different value or cancellation state without changing those calls.
Recovery, scratch cleanup and a member landing already started keep their explicit
cancellation shields; ledger lookups use the train context at the bookkeeping
boundary. Tracker factories still capture their context during CLI environment
construction, before the train starts.

There are no servers and no ports in this repo.

The gate and smoke worktree guard ignores concurrent train/CI scratch trees and
worker scratch worktrees under the project temp root's `slots/<slot>/` directories.
Other added or removed worktrees still fail the guard. Workers inspecting the base
during a round use `git show` or `git archive` instead of `git worktree add`.

## Contract doc stamps

Every `docs/contributing/contract/*.md` opens with frontmatter naming the repo paths it describes:

```
---
refs:
  - internal/gate
  - internal/cli/gate.go
---
```

The commit each doc was last verified against lives in one sidecar, `docs/contributing/contract/STAMPS`, one
`<doc>.md <sha>` line per doc. It is not in the doc, so two PRs editing one doc never conflict on a stamp line.
**A PR never edits `STAMPS`** (a new contract doc is the one exception: add its line).

`test/doclint.sh` runs `test/check-doc-stamps.py`. It fails a doc whose stamp is missing or malformed, whose sha is
not a known commit, or whose `refs:` path does not exist: those are mistakes in the stamp itself. Drift (a ref changed
between the stamped sha and `HEAD`, `git diff <sha> HEAD -- <ref>`) only prints a `WARN` naming the doc and the changed
paths and exits 0, so an unrelated PR is never blocked by it. `ROTA_DOC_STAMPS=strict bash test/doclint.sh` (or
`python3 test/check-doc-stamps.py --strict`) fails on drift too; run it before `/rota-docs` and the re-stamp
below. Other docs under `docs/` need no stamp.

To re-stamp (on `main`, as bookkeeping after merges; the strict run lists what to fix): `git diff <sha> HEAD -- <ref>`
for each flagged path, read the doc against that diff and fix what drifted, then
push the reviewed commit and fetch `origin main`.
`python3 test/check-doc-stamps.py --restamp <doc>.md…` sets those stamps to `git rev-parse HEAD` only when
HEAD is reachable from `origin/main`. Use `--base <branch>` to check `origin/<branch>` instead.
A missing base or unpublished HEAD fails without writing `STAMPS`; the check uses the local remote-tracking
ref and does not fetch. Add a path to `refs:` when the doc starts describing new code.

**At wind-down** the orchestrator restamps as bookkeeping: run `ROTA_DOC_STAMPS=strict bash test/doclint.sh`, fix each drifted doc, run the `--restamp` above and commit `docs/contributing/contract/STAMPS` direct to `main` (drift only WARNs, so stamps go stale silently otherwise). Other round-close bookkeeping (learn bullets, the hit sidecar, after-work doc lines) also goes straight to `main` with `bash test/doclint.sh` when docs changed; a protected base takes a PR merged without review.

## Review, merge and completion

When a reviewed landing is due and the land lock is free, pull main and start its
gate or train in the background before reconciling, reading status or assigning.
Fill free slots from `rota round candidates` while it runs. Finish needed
`round transfer` calls and file-backend assignments before starting: they still
refuse while any landing holds the lock. An assign to a gated slot that cannot
move its PR to the review list (such as resuming the same issue) must also happen
first. A lock with an empty or unreadable holder refuses all assignments.

The train nudge names the landing first and then `assign while it runs`; file
backends keep an `assign first` step. `worker gate` and `worker train` give the
same advice on stderr and in JSON `warnings` at startup. The warning never
changes the verdict. `--no-assign-check` suppresses the check for scripted runs;
`gate --check-only` and `train --plan` skip it.

- **One merge owner: the orchestrator.** Workers open PRs and stop. The orchestrator merges each
  through `rota worker gate`, which reviews the merged tree. `/rota-ship` never merges in issue mode
  and `/rota-review --queue` is for a session outside a round, not for round PRs.
- **Completion follows the merge.** On the issue backend the merge closes the issue. In file mode the
  orchestrator completes the PR's items at merge time; a worker skips `/rota-ship` Step 8.
- **Workers never review.** A worker runs no `/rota-review` and dispatches no reviewer subagent on
  its own branch; `/rota-ship` skips Step 3 for a round worker's PR. Review is the orchestrator's
  seat.
- **No second opinion on round PRs.** `ship.secondOpinion` is skipped for a round worker's PR even
  when set: the merge gate is the check, and a further model pass per PR costs more than it
  catches.
- **`work.mergeStrategy: direct` is ignored in issue mode.** `/rota-ship` always opens a PR there and
  says so; a round never direct-merges.

## Dependency directories across slot worktrees

Every slot is its own worktree, so a node, python or rust repo would install or build once per slot. rota decides this at slot creation (`worker pool init`) and on a task dispatch into a parked slot (`round assign`), never the worker:

- **Go**: nothing. `GOMODCACHE` and `GOCACHE` are per user, so every worktree shares one download and one compile cache.
- **node (`node_modules`), python (`.venv`)**: `round.sharedDirs` symlinks the directory from the main checkout. A link points at main's install, so it is only right while the slot's lockfile equals main's. The guard: when any lockfile differs or cannot be read (except for an absent optional file), a directory is missing in main or the slot holds its own, rota links nothing, removes the links it made and runs `round.envSetup` for the slot. Without `sharedDirs`, `envSetup` installs per slot as before.
- **rust (`target/`)**: no link. Set `CARGO_TARGET_DIR` (for example to a directory under `.worktrees/`) in the environment the workers start in; cargo locks the directory itself. `rota setup` suggests nothing for `Cargo.toml`.
- **pnpm, uv**: a content-addressed store hard-links per worktree already; prefer `envSetup` (`pnpm install --frozen-lockfile`, `uv sync`) over a link.

`rota setup` proposes `round.envSetup` and `round.sharedDirs` from `package.json` (and its lockfile) and `pyproject.toml`, with the manifest as evidence.

## Repo rules that bind workers

- Edit canonical sources only: `cmd/`, `internal/`, `skills/` (`rota-*/SKILL.md`, `references/`), `docs/`, `test/`.
- Never hand-edit tracked `.rota/` content. This repo uses the issue backend ([issue backend](../usage/issue-backend.md)), so the merge closes your issue and there is no backlog row to update.
- Before touching a verb, pull the matching `.rota/KNOWLEDGE.md` topics with
  `rota knowledge query "<heading text>"`; a partial name returns every heading containing it, an exact name returns that topic alone (`rota knowledge topics` lists them). The topics that bite most: *Architecture: Helper
  conventions & invariants*, *Architecture: Module extraction & migration safety*, *Build &
  Tooling: Smoke testing*.
- A new verb needs a contract entry and a smoke section. The entry goes in the group file under `docs/contributing/contract/`
  that holds its siblings (`docs/contributing/contract/README.md` maps groups to files); add the verb to the README index too.
- Config keys are documented in three places at once: the schema row in `internal/config/keys.go`
  (name, default, `Type`, `Desc`, `Choices`), the generated `docs/reference/config-options.md`
  (run `go generate ./internal/config`; `bash test/doclint.sh` fails on drift) and the prose in
  `docs/usage/configuration.md`. Touch only the lines about your key; a sibling may be adding
  another key in the same files.
- Never edit `docs/contributing/contract/STAMPS` or run `check-doc-stamps.py --restamp` in a PR: the orchestrator restamps on `main` (*Contract doc stamps*). A new contract doc is the one exception: add its line.
- Stage explicit paths. Commit messages: imperative subject under 72 chars, body says why,
  no `Co-Authored-By` trailer.
- The PR body carries an `## Approvals` section citing the channel of every decision you
  acted on (cite the brief's settled answers as `settled in brief: <what>`; `None` if you
  acted only on the brief's own text and issue, with no settled answers; the brief is not a
  relay). A `## Rulings` section lists your own calls as `<what> — <why> — <cost if wrong>`.
  An `## Assumptions` section lists each question the
  issue left open that you answered from the code, as `<question> — <answer> — <where in the code>`
  (`None` if there were none); it is not a Ruling. Reference the issue so it closes on
  merge, unless the PR is a partial slice.

## Tracker CLI gotchas

On this repo `gh issue view <N> --comments` and `gh pr edit` fail with a Projects-classic
GraphQL deprecation error. Read an issue with `gh issue view <N> --json title,body,comments`
(the brief says `--comments`; use this instead), and edit a PR body through the REST API:

```sh
gh api -X PATCH repos/<owner>/<repo>/pulls/<N> -F body=@body.md
```

## Roster

Slots are provisioned once and reused: `.worktrees/<agent>`, parked on `park/<agent>`, working
on `<agent>/<issue>-<slug>`. `round.roster` sets the names. `rota init` seeds a new project with
8 random names from a pool of 40; the static default `ben`, `dana`, `nia`, `kit` applies only when
the key is unset. A longer round adds names with `rota config set round.roster '[...]'`.

Each slot's account (`CLAUDE_CONFIG_DIR`) comes from the `claude` entries of `round.accounts` (`{kind, name, dir}`). Those are paths on one
machine, so they live in the developer's gitignored `.rota/config.local.json`, not in tracked files.
`rota worker account list` shows what each slot would use.

Model per dispatch is the orchestrator's call, through `--tier` (`light`, `standard`, `heavy`; see
[tiers](../usage/configuration.md#round-keys)). Default `standard`; `heavy` for multi-helper features.

### Grouping a slot under the project in herdr

herdr groups a slot under the project only when its workspace is a **linked worktree
workspace** of the project's primary workspace. A workspace made with plain
`herdr workspace create`, or a worktree moved with `git worktree move`, is not linked and
shows up as a separate project. `rota round start` makes the worktree with git and calls no
herdr, and `rota worker dispatch` opens its tabs in the orchestrator's own workspace, so
neither is affected while `round.herdrGroupSlots` is off: with it on (the default) dispatch
opens each slot as a linked workspace itself (see below). The manual recipe matters for a standing agent you
run in its own herdr workspace.

`--path` must be **absolute**. A relative path fails with `worktree_not_found` (checked on
herdr 0.9.5), probably because herdr resolves it against the server's directory.

Provision such a slot from the primary workspace:

```sh
herdr worktree create --workspace "$HERDR_WORKSPACE_ID" --path "$PWD/.worktrees/<agent>" \
  --branch park/<agent> --base main --label <agent> --no-focus
```

To link an existing unlinked slot in place, leaving the agent running:

```sh
herdr worktree open --workspace <primary id> --path "$PWD/.worktrees/<agent>"
herdr workspace rename <id> <agent>
```

With `round.herdrGroupSlots` on (the default), `rota worker dispatch` does this for every
slot, and `rota layout tabs` returns a split's panes to their workspaces (`rota layout split`
moves them into the orchestrator's tab, so they leave until then):
[`herdr-dispatch.md`](../../skills/rota-orchestrate/references/herdr-dispatch.md#linked-workspaces-per-slot)
has the call sequence and what changes for the orchestrator.

The maintainer checked both in the herdr sidebar (round 4, #79). Workspace ids are re-derived from
`herdr workspace list` at the start of each round; the label is the handle.

Tools that walk the tree without reading `.gitignore` see a second copy of every file
under `.worktrees/`; none of this repo's verbs or tests do (smoke section 70 pins it).

## Support role

A second machine can build issues pinned `machine:<round.support>` beside main with no connection between the
two: GitHub is the only shared state. `round.support` (tracked) names the machine and its
roster prefix; `round.role` (local only, `.rota/config.local.json`) turns a machine into the
support side. Main is named `main`; support takes its name from `round.support`.
With support enabled, `machine:<name>` pins an issue to that machine; candidates on other
machines show it as blocked. Unpinned issues are available to both machines. Support prefers
issues pinned to it, then pulls unpinned issues within its configured `round.scope`. The shared
tracker claim decides which machine takes an issue; neither machine reserves its slate against
the other. After winning a claim, support pins the issue so main can track it through the queue,
watch and provenance checks; a pre-dispatch failure removes only that assignment's new pin.
Use `machine:main` to keep an issue on main. A support machine never merges and
never writes tracked `.rota/` content; those verbs exit 4 `blockedBy: role`. Each verb declares its class in the
`Fence` field of its `Command`; a verb with no class is refused on support.

Setting one up takes two steps and no hand edits:

1. On main, `rota round support enable <name>` writes `round.support` to the tracked
   `.rota/config.json`. Commit and push it. `rota round support disable` removes it.
2. On the second machine, clone or pull the repo and run `rota setup`. Answer `support` to the
   first question (or pass `--set round.role=support`). Setup checks that the tracked config names
   a support machine and a tracker, asks only the machine-local questions (dispatch, autonomy,
   worker and orchestrator harness), writes them with `round.role: support` to
   `.rota/config.local.json` and ends with the doctor's first failing check, or `doctor: pass`.
   Run it again to change an answer; it starts from the values already there.

Knowledge travels through the tracker. Every round worker, main or support, posts each learning
as a `learning` comment on the issue it came from (`rota item comment add <ID> --kind learning
--body-file <f>`) before `worker done`, never into `KNOWLEDGE.md`, and puts `Learnings: none` or
`Learnings: <n> posted` in the PR body. A support worker also does not restamp the contract docs.
A learning with no issue is filed upstream with `/rota-bugreport` or `/rota-capture`. Main's
`/rota-learn` runs `rota knowledge harvest` (learning comments on issues merged in the round, not
yet marked) and the orchestrator decides per comment: fold it in with `rota knowledge add`, or
reject it. Either way it runs `rota knowledge harvest --mark <commentId>` (several ids, or `--mark-all`, in one call: one tracker comment per issue). `--mark` is refused on a
support machine; listing is allowed. Only comments by authors with write access count, so a
stranger's `learning` comment never reaches `KNOWLEDGE.md`; a forge that cannot say who may write
(GitLab) is refused with `blockedBy: forge`, and so is `round start` with `round.support` set.
Knowledge hits from support machines are not harvested.

Set `round.support` between rounds: flipping it mid-round switches the bounce store and bounce
counts are not carried over. At the bounce cap the bounce is refused and no review-bounce
is posted.

### The round trip between the machines

- **Hand back by default.** When an offered issue cannot be worked (not ready, wrong premise,
  collides with main's work, the maintainer holds it), the support machine runs
  `rota round support return <ID> --reason-file <f>` at once and never idles on it. The reason
  goes on the issue as a signed comment. The support claims are released and the
  `machine:<round.support>` pin comes off, so main's next `round candidates` can list the issue
  again within its scope. It is refused on main (`blockedBy: role`) and while a
  support slot holds the issue (`blockedBy: claimed`).
- **The issue thread is the index.** Every note one orchestrator posts for the other is an issue
  comment: `--kind feedback` for a plain note, `--kind relay` for a relayed instruction
  (`rota item comment add <ID> --kind feedback|relay`; there is no `note` kind). Bounce, pick and the review relay
  also leave a one-line `rota:pr-pointer` comment on the issue linking the PR post. Comments, relays included, carry
  a `rota:from <role>` stamp; only comments by authors with write access count.
- **What each watch wakes on.** Main's `round watch` exits on a changed PR head for an offered or
  adopted issue, a PR opened for an issue pinned `machine:<round.support>`, and a new comment from the support
  machine on an offered or held issue. The support machine's watch exits on a new comment from
  main on the issues its slots hold. Anything not yet reported wakes the watch once, so a PR that
  was already open when the watch started is not swallowed. Only the offered-or-held set is read,
  once per forge poll.
- **How approvals travel.** A relay the support orchestrator sends is also posted on the issue
  as a `rota:relay round=<n>` comment (`worker dispatch --relay` does it on a support machine).
  Main's gate accepts a support PR's `## Approvals` citing that relay without a local relay log
  entry, and the `round support offer` comment counts as the assignment approval. A cited relay no
  trusted comment holds still fails PROVENANCE-FAIL. A worker cannot post `--kind relay`.

## Maintainer answers typed into a pane

Prefix a direct answer with `m:` to make it citable without a confirmation round-trip. The
prefix is imitable, so a prefixed line that contradicts the last signed orchestrator
message still gets one confirmation.
