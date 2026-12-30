# Doctor and reap

Two verbs bracket a [round](parallel-rounds.md). `rota doctor` checks the machine before it starts.
`rota reap` clears what the round left behind after it ends.

## rota doctor

```sh
rota doctor            # one line per check: status, name, detail
rota doctor --json     # {"ok": true, "data": {"ok": bool, "checks": [...]}}
```

It is read-only. It never writes, never calls a usage endpoint (so it spends no quota) and runs
without `.rota/`, falling back to default config. Each line is `pass`, `fail`, `skip` or `warn`. Every `fail`
carries a hint: the one command or edit that fixes it.

**One status rule.** A check that could not observe its subject (tracker unreachable, no process table, host down) reports `warn` with a hint to retry. `skip` is only for a subject out of scope. A state that was read and found corrupt, such as the registry, may `fail`.

**Exit codes.** `0` when every check passes, skips or warns. `1` when any check fails; `--json` still prints
the full result, so a caller reads `data.ok`. A missing tool is a failed check, not an error, so doctor
never exits 5. These also fail the run: a config value that does not parse (`config`) and a `.rota/workers.json` that exists but
cannot be read or parsed (`registry`): both fail the run instead of passing on state other verbs refuse.

In a linked worktree, doctor reads the shared registry from the main checkout when that checkout
has `.rota/`. Recorded host and solo state, reserved port blocks, session checks and cleanup use
that shared state. Project config, hook settings and installed project skills use the caller's checkout.

| Check | Looks at | Skips when |
|---|---|---|
| `git` | git on `PATH`, and `.worktrees/` gitignored | never |
| `jq` | `jq` on `PATH`; the skills read fields from `rota … --json` output with it | never |
| `host` | the host a round would run on: `round.dispatch` as named, or with it unset or `subagent`, herdr inside a herdr pane, else tmux inside tmux. herdr on `PATH` and 0.9.x, or tmux on `PATH` | no host is detected (solo needs none) |
| `tracker` | the forge and the issue source together. The line reads `forge github (from origin), issues file`, naming the resolved forge (`forge.provider`, else `origin`; no remote is `local`) and `issues.source`. Fails when `issues.source` is `github` or `gitlab` but the forge is something else. Otherwise `gh` or `glab` on `PATH` and authenticated for the forge | forge is `local` (no pull requests), or `origin` names neither GitHub nor GitLab and `forge.provider` is not set |
| `accounts` | every account in `round.accounts` has an existing `dir` whose credentials file holds an access token (on macOS the login Keychain entry is read when the file is missing, unusable or expired) | no accounts configured. Warns when the orchestrator's `CLAUDE_CONFIG_DIR` is not one of them and every account is healthy; a broken account still fails, and the line names both |
| `hook` | herdr's agent integration for each account (`herdr integration status`) | the host is not herdr, or no account is configured |
| `statusline` | the effective statusline runs `rota statusline dump` | hooks not installed (opt-in) |
| `stop-hook` | a `Stop` and a `SessionStart` entry marked `# rota-hook`, and the command resolves | hooks not installed (opt-in) |
| `guard-hook` | a `PreToolUse` entry marked `# rota-hook` in project (`.claude/settings.json`) or user scope, and the command resolves; warns when a Codex worker kind is in use (the `codex` binary on PATH, a Codex account or a tier map; Codex workers are not guarded) | hooks not installed (opt-in) |
| `switch` | with `orchestrator.switchOnUsage` on: the Stop hook and two accounts with a `dir` | the key is off |
| `skills` | every installed skills root (user and project, Claude and Codex) matches the binary's skill set, and has no missing, edited or unmanaged files | no root has a `.rota-manifest.json` (run `rota skills install`) |
| `config dir` | the global config dir in use and where it came from (`ROTA_CONFIG_DIR` override, `XDG_CONFIG_HOME` or the default). Warns when a relative `ROTA_CONFIG_DIR` was ignored | never |
| `state dir` | the state dir that holds the project registry (`projects.json`) | never |
| `external knowledge` | the path in `knowledge.external` is a git clone with a remote and a `rota-knowledge.json`. Fails when the path is missing, not a git repository or has no remote; warns when the policy file is missing (writes then default to push). See [External knowledge](external-knowledge.md) | nothing to report: the line appears only when `knowledge.external` is set |
| `labels` | tracker label definitions against the [label registry](../reference/labels.md), including configured names and project extras. Warns about missing or undescribed labels; hint `rota labels sync` previews changes | no issue backend; a name-only tracker (Jira, It's a Plan) or one that cannot list labels reports `skip` with its reason. An unreachable tracker reports `warn` with a retry hint. Shares a five-second limit with the stale-claim scan |
| `config` | every config value read while gathering doctor's input parses; the line names each key that did not. Fails with the hint `run: rota config show`, then `rota config set <key> <value>` with a valid value | nothing to report: the line appears only on failure, like `ports` and `disk` |
| `temp-root` | the main checkout temp root and its self-ignore marker, checked without scanning entries or creating anything. Warns when ownership proof is unsafe or the marker has unexpected content. The latter names the repair below. Independent of the disk threshold | no temp root exists, or its ownership proof is healthy |
| `registry` | `.rota/workers.json`, when it exists, reads and parses. An unreadable registry reads as an empty pool, so `rota reap` refuses it; the hint says to repair or remove the file | nothing to report: the line appears only on failure, like `ports` and `disk` |
| `codex` | `codex` runs, the default Codex home (or each `codex` account in `round.accounts`) logged in, herdr integration per home when the resolved round host is herdr. Also fails when herdr is not on `PATH` on a herdr host and a `codex` account is configured: the integration cannot be checked, so the line says so and hints to install herdr. The default home only gets a note | `codex` is not on `PATH` and no `codex` account is in `round.accounts` |

The `skills` check fails when an installed root's manifest cannot be read or is corrupt, even if another root is healthy. It reports the root and read cause with the repair hint `run: rota skills install`. Diagnosis leaves the manifest and installed files unchanged. Problems reading plugin state remain warnings on their own.

The `codex` integration check uses the same resolved host as worker preflight: a recorded round host takes precedence over `round.dispatch`, and automatic detection applies when dispatch is unset or `subagent`. A configured account's missing login or required integration fails the check; the default home's readiness problems remain advisory.

`verify` also appears only when something is wrong: it warns when `test.full` and `test.e2e` are both empty under a local verify (`test.fullWhere` is `local`), because the merge gate refuses to merge then (`blockedBy: no-verify`). The hint is `run: rota config set test.full '[...]'`. It never fails the run. `rota init` and `rota round start` print the same warning.

`agents` also appears only when something is wrong: it warns when a generated subagent file (`.claude/agents/rota-*.md`, and `.codex/agents/rota-*.toml` when Codex is configured) is missing or no longer matches the `roles.*` config. The hint is `run: rota agents write`. It never fails the run. See [`roles` keys](configuration.md#roles-keys-and-rota-agents-write).

`gitignore` also appears only when managed ignore entries are missing, after `agents` when that warning is present. A complete managed `.gitignore` adds no row. A missing entry (including `.rota/flakes.jsonl`) reports `warn`, hints `run: rota init`, and leaves the exit status at 0 when no other check fails.

`milestones` also appears only when something is wrong: it warns when milestones live on the tracker but `.rota/milestones/` still holds files from file mode, because no verb reads them. The hint is `run: rota migrate milestone-files --apply`. It never fails the run.

`binary` also appears only when something is wrong. Run from a checkout of rota's own source (go.mod module `github.com/l4ci/rota`), doctor warns when the installed binary's commit is not the checkout's HEAD and HEAD changed non-test Go files under `cmd/` or `internal/` since it. The hint prints a rebuild command that keeps `Version` equal to `VERSION`, so the `skills` check still passes. `rota round start` prints the same warning, and `rota round watch` repeats it once per round. Elsewhere the check does not appear.

`ports` also appears only when something is wrong. For each live slot that holds a port block (see [`round.portBase`](configuration.md#roundportbase-and-roundportblock-a-port-range-per-worker-slot)), doctor lists the machine's TCP listeners with `ss -ltnp`, else `lsof`, and prints `warn ports` when one inside the block belongs to a process whose working directory is outside that slot's worktree, or whose owner cannot be read. It never fails the run; the hint names the config key that moves the range. Where `/proc` is absent (macOS) the process directory comes from `lsof`. When neither tool is installed or both fail, doctor prints `warn ports` saying the blocks were not checked.

`agent sessions` warns about a live agent left in a slot worktree after its round ended,
outside the current roster, or under a different session handle than the registry records.
Each warning names the slot, the session's age and the host terminal to open and exit or close.
Doctor never ends a session. A parked worker between issues stays quiet while its round is
running, it is in that round's roster and its live session matches the recorded handle.
This check reads the main checkout's registry even from a linked worktree. It matches host
agents to worktrees by working directory, using the same rule as reap. Doctor and reap
recognize sessions by the command basename or an element of the executable or launch
path, so native Claude sessions named after their version are recognized too. Ordinary
open-file paths do not identify a session. Related session processes in the same
worktree count as one session: a wrapper and its native child use the topmost
session ancestor's age. Unrelated sessions remain ambiguous and report `warn`.
An unnamed process in a slot worktree makes
the check report `warn`, even if the host lists no agent there.

Ages come from the start times in the shared process table used by reap. Linux converts
clock ticks since boot using uptime and `getconf CLK_TCK`; macOS uses the table's `ps`
start timestamps. If the host, process table or age time base is unavailable, or a session's process and age
cannot be associated unambiguously, it reports `warn` with a retry hint. A bad `round.*` value does not hide this scan: without settings every registered slot counts as part of the round. It adds no line for healthy sessions.
On macOS this uses reap's full `lsof` scan, so checking sessions may take longer than `ps` alone.

`disk` also appears only when something is wrong. When the free share of the volume holding the project (else the working directory) is under `doctor.minFreeDiskPercent` (default 10; `0` turns it off), doctor prints `warn disk`, which never fails the run, and its hint names what rota left behind that would give space back: temp dirs a smoke, gate or review run leaked (`rota-smoke.*`, `rota-gate-tmp.*`, `rota-review-<digits>` in the system temp dir, named only when that dir is on the same volume as the low one; preview with `rota reap --kind systmp`, `--apply` to remove), entries older than 1h under the project temp root (`.rota/tmp/`; preview with `rota reap --kind tmp`, `--apply` to remove) and scratch worktrees whose directory is gone (preview with `rota reap --kind worktree --prunable`, `--apply` to remove only those checkouts). It also counts processes left running in rota-owned paths after their parent died, by the `process` kind's rule (preview with `rota reap --kind process`). Doctor suggests `rota reap --apply --kind process` only when process cleanup is available; without `/proc` (such as on macOS), it reports the count as listed only because reap cannot safely end those processes. Outside a rota project or Git repository, doctor still counts leaked system temp dirs on that volume but asks you to inspect them manually; it gives no reap command that would refuse there. An invalid registry or round config also suppresses cleanup commands until repaired. `rota reap` lists the rest of the stale scratch worktrees. `go-cache-disk` is the same warning for the volume holding the Go build cache (`go env GOCACHE`), under the same threshold; a full cache volume fails a gate with `no space left on device`. Its hint is `go clean -cache`. See [`doctor.minFreeDiskPercent`](configuration.md#doctorminfreediskpercent).

If the leftover scan cannot check a root, its diagnostic appears alongside the disk advice. When no reclaimable entries are found, the hint keeps the advice to free space before a round and names `doctor.minFreeDiskPercent`. For example, a project temp root without rota's ownership `.gitignore` produces a warning without being labeled reclaimable space.

`repo config` also appears only when something is wrong. Linked worktrees share one `.git/config`, so a worker, a test or a tool such as husky that writes repo config changes it for the orchestrator, the gate and every slot. `rota round start` records a baseline of `git config --local --list` (a digest per key, no values) under `<git-common-dir>/rota/`; with no baseline yet, doctor lists the program-running and identity keys already set, such as `core.hooksPath`, `core.fsmonitor`, `diff.external` and `user.name`. Doctor never writes the baseline. Once a baseline exists, doctor and `rota round status` warn when keys were added, changed or removed since, naming the keys, and `round start` warns before it re-records. A refused `round start` records nothing, so the drift stays reported. Rota does not pin program-running keys such as `core.hooksPath` in its own git calls; it only reports the drift.

The hooks are opt-in, so `statusline`, `stop-hook` and `guard-hook` skip until `rota hook install` has written
something, and fail only on a partial or broken install. `skills` is opt-in the same way: it skips until `rota skills install` has written a manifest. `switch` cannot tell whether the orchestrator
runs under `rota keepalive run`. See [unattended rounds](unattended-rounds.md). For `codex`, see
[Codex workers](codex-workers.md).

Run it before `rota round start`, and again after changing accounts, hooks or the host.

## Cleanup after a round PR lands

When a gate or train lands a PR during a round, rota checks that item's
local branch and temporary files. This applies to manual landings and to
round ticks. A cancelled train can still have a landed prefix. Only members
that landed qualify for cleanup.

Rota removes the local branch only if its tip has stayed put, the merge
covers every commit on it, and the merge is on the target base. It leaves
checked-out and active branches alone. Slot worktrees stay in place.

Each worker assignment gets its own scratch directory under the slot.
Rota also checks review exports and private gate files that carry an ownership
record for that assignment. These directories qualify immediately after a
confirmed merge. The ordinary one-hour hold still applies to general reap.
Rota keeps older directories without ownership records,
custom log locations and shared train files still needed by another member.
Live processes, unreadable process data and nested worktrees prevent cleanup.

If you maintain a custom gate, leave its files unmarked to keep them out of
automatic cleanup. To opt in, use a fresh, private directory (mode `0700`)
directly under `rota git tmp-dir` with a `rota-gate-bin-` or `rota-gate-logs-`
prefix. When rota supplies `ROTA_SCRATCH_OWNERS`, copy that JSON array into
the `owners` field of a new `.rota-scratch.json` file (mode `0600`). Set
`version` to `1`, `kind` to `"gate"` and `path` to the directory's absolute,
resolved path. Never mark an existing directory or a user-supplied path.
For a train, keep the full array. Every owner must have landed before rota
can remove the directory.

The tick output and the `landed-cleanup` gate audit entry list removals and byte counts. Cleanup
warnings leave the landing result intact. Use `rota reap` to preview
anything left behind.

## rota reap

Rounds leave behind merged branches, worktrees no slot owns, tabs with no agent in them, a
lease whose orchestrator died, and processes (test runners, headless browsers, dev servers) that
outlived the worker or gate run that started them. `rota reap` finds them.

In a linked worktree, `rota reap` and doctor's leftover hints act on the same project in the main
checkout when it is there (its `.rota/` may lie in a subfolder of the repository): its slot registry, round config, worktree list and temp root. The result is the same as from
the main checkout. So `rota reap --kind worktree --apply`, run from inside a clean worktree that no
slot owns, removes that worktree, which is your shell's current directory.

```sh
rota reap                          # preview: list candidates, delete nothing
rota reap --apply                  # remove unheld candidates; only list processes
rota reap --apply --kind process   # explicitly end unheld orphaned processes
rota reap --kind worktree --prunable # preview only missing scratch checkouts
rota reap --kind branch,lease      # only these kinds
```

Sizing large temp trees and reading the process table can take a while, so reap names each of those
steps on stderr before it starts (`rota reap: walking the project temp root`). The process table is
read once per preview. `--apply` reads it again after the listing and shares that read across removals for up to 30
seconds, re-reading for any entry written since; every 100 removals it prints `rota reap: removed <n> of <total> candidates`.

The default is a preview (`warning: preview only; pass --apply`). A bare `rota reap --apply`
still only lists process candidates and prints `rota reap --apply --kind process` as the step
that ends them. Processes end only when `process` is explicitly named in `--kind` (alone or
in a comma-separated list). `--apply` needs no `--confirm`,
because everything it deletes is proven unowned and merged, and anything holding work is skipped.
A bare `rota reap --apply` (no `--kind`) also deletes in the system temp dir: the `systmp` kind removes
your own leaked smoke, gate and review dirs there. Pass `--kind` to leave it out.

`--kind` runs discovery only for the requested kinds, so unrelated discovery errors and warnings
do not affect the result. Without it, reap discovers all kinds in the order below. Every request
still reads the registry, round status and worktree list to establish ownership before discovery.

After successful process or worktree removals, Apply discovers the selected dependent kinds
again: `tmp` and `systmp` after processes, plus `branch` after worktrees. A single
`rota reap --apply --kind process,systmp,worktree,branch` can therefore end an orphan,
remove its old temp dir, remove an idle worktree and delete its merged branch.
Holds are checked again against fresh discovery; a live process outside the orphan set
still keeps its dir. The `candidates` list describes the initial preview; `reaped` also
includes candidates freed and discovered during Apply. Failed removals are not retried.

| Kind | A candidate is | Deletable when |
|---|---|---|
| `process` | a process of yours whose parent is gone (its parent is pid 1 or your `systemd --user` manager; a herdr, herdr-core or tmux server parent counts as alive; under the manager, the process's cgroup decides: the unit is the first `.service` or `.scope` below `user@<uid>.service`; a `.scope` unit or the terminal host's own unit (`herdr-core.service`, or the unit a tmux or herdr server runs in) marks an orphan, any other unit or a cgroup that cannot be read is held as a possible user service, and a held service counts as a live process using its root) and that uses a path in a rota-owned root: a `.worktrees/<name>` checkout, an entry of the project temp root, or a `systmp` run dir. Ownership comes from the process table and those paths, never from a process name: a name only ever protects. A process with a Claude, Codex or OpenCode session or a terminal host server as itself, an ancestor or a descendant is never listed (a session counts by its command name or by an executable path or `argv[0]` that names the harness, so a Claude session renamed after its version still protects its line; so does any process whose name cannot be read), nor is the running `rota` or any of its ancestors. Listed with its pid, start time and how many descendants go with it | held while a host agent works in its root, its root is a checkout the `worktree` kind keeps (locked, on a park or base branch, or held by a registered slot), another live process (outside the orphan trees of that root) uses the root, or the root is a temp entry under an hour old. Only `--apply` with `process` explicitly named in `--kind` checks it again and sends SIGTERM to it and each descendant by pid, waits up to 5 seconds, and sends SIGKILL only to a survivor that is still the same process (pid and start time, read again; one whose start time cannot be read gets no signal) and still a candidate. When the process table, the parents or the host cannot be read, the kind lists nothing and says why. On macOS it lists but never ends a process: `ps` start times are too coarse to tell a reused pid. When explicitly selected for apply, processes run first; selected temp kinds are discovered again after they end |
| `worktree` | a `.worktrees/<name>` checkout with no live owner, or one git marks prunable | it holds no work |
| `branch` | a local `<agent>/<issue>-slug` branch checked out nowhere and owned by no registered slot | it is reachable from the base or `origin/<base>`, proven from git alone |
| `tab` | a herdr tab inside `.worktrees/` whose panes run only plain shells | always (tmux has no agent state, so it yields none) |
| `lease` | the round lease, when its holder is gone | the staleness is proven again under the lease lock |
| `skillcache` | an extracted skill tree (`rota/skills/<version>-<digest>/` in the user cache) that neither the running binary nor an installed `rota` on `PATH` uses | held while this repository has a live or foreign round lease, or the lease cannot be read; or the version of a `rota` on `PATH` cannot be read; the trees in use and a tree being written are never listed |
| `tmp` | an entry directly under the project temp root (`.rota/tmp/` of the main checkout), listed with its size and how long ago anything in it was written | held while its newest file is under an hour old, a git checkout or host agent lies under it, or any process of the current user has its cwd, executable, an open or memory-mapped file, or `HOME`/`TMPDIR` at or under it. Where `/proc` is absent (macOS) the process table comes from `lsof -w -u <uid> -Fpn` instead, which sees cwd, executable, open and memory-mapped files but not a process's `HOME`/`TMPDIR` environ. When the table cannot be fully read (no `/proc` and `lsof` missing, failing or listing nothing, or a `/proc` read that fails for a reason other than permission) every entry is held; remove entries by hand once no run is active. Reap cannot see three kinds of process: other users' processes, the user's own non-dumpable ones (`ssh-agent`, `gpg-agent`, an sshd session), whose `/proc` entries show as root's, and the user's own capability-holding ones (such as `systemd --user`), whose entries deny the read. It skips all three; a process it could only partly read still holds the entries its readable paths reach. Apply reads the process table once and shares that read across removals, except where `/proc` exists: there it reads afresh before each removal, so a process that opens an old entry read-only (which leaves its mtime unchanged) holds it. On macOS (`lsof`) the shared read stands for 30 seconds, so a process that opens an old entry inside that window can still lose it; that race is accepted to keep `--apply` fast (#4559, #4594). That gap is accepted (maintainer decisions on #2499 and #3306) because the root is `0700` and the user's own, so no other user can work in it; an entry must sit an hour without a write; and `rota reap` only previews until you pass `--apply`. A root that is a symlink, or lacks the root's own `.gitignore`, lists nothing |
| `systmp` | a `rota-smoke.*`, `rota-gate-tmp.*` or `rota-review-<digits>` directory directly in the system temp dir that the current user owns (never a symlink), listed with its size and how long ago anything in it was written | the same rules as `tmp`: held while its newest nested file is under an hour old, a git checkout or host agent lies under it, any process of the current user uses a path at or under it, or any part of its tree is unreadable. Doctor's leaked-temp count is this kind's unheld candidates |

Before removing a worktree, reap checks ownership and work retention again. A checkout that
contains ignored files, such as `.env` or build output, is held with the first path and the
number of additional files: `held: ignored files (".env", +2 more)`. Rota's own runtime paths
under `.rota/`, as listed in the ignore block written by `rota init`, do not hold a worktree.
Move or remove the named files, then run reap again.
This check also runs before removal, so files added since the preview are protected.
A checkout that gained unmerged commits since discovery stays, including a detached checkout. If Git cannot
prove its current HEAD is reachable from the base or `origin/<base>`, removal fails and the
checkout stays. A prunable checkout has no directory left to inspect. On a branch it stays
removable, because the branch keeps the commits. Detached, the HEAD Git still lists for it
must be proven reachable the same way, or the checkout is held. Dirty and locked checkouts
remain protected.

Before closing a tab, reap refreshes the live set and checks that the host is still readable.
If the refreshed report is missing or the host is unavailable, the tab stays open even when
the host can still list tabs.

The binary that runs reap may not be the installed one (a `go build` of a checkout reports
`dev`). Reap therefore runs `rota version` on every `rota` in an absolute `PATH` entry and
keeps all trees of those versions. When no `rota` is on `PATH`, or one does not answer,
reap holds every tree but the running one. It checks again before each removal. A binary
installed outside `PATH` is not seen.

An old skill version may still supply absolute paths in a running round's briefs or loaded
skills after a binary upgrade. Reap holds all old version trees while this repository's
round lease may be live, and checks the lease again before removal. Stale `.extract-*`
directories keep their existing age rule. The cache is shared across repositories; reap
checks only the current repository's lease, so finish rounds in other repositories using
the same cache before removing old skill trees.

`--prunable` requires `--kind worktree` and limits both preview and apply to checkouts Git marks prunable. The same ownership and hold rules still apply.

**What reap never removes.**

- A running agent. A tab with a live agent under it is not listed.
- Work. A candidate with ignored files outside rota's managed runtime paths, uncommitted changes,
  commits not on the base, or a branch not reachable from
  the base is listed with `held: <why>` and never deleted. There is no flag to override that.
- A worktree the main checkout's `node_modules` points into (an npm or pnpm link, or a pnpm virtual
  store). It is listed with `held:` and the repair to run in the main checkout; reap it again after.
  When the links cannot be read, the worktree is held rather than assumed clean.
- A `stalled` slot. Reap reclaims `dead` slots only: a worker in a long test run makes no commits and
  looks stalled, and reaping it would kill it. Reclaiming a stalled slot is an explicit
  [`rota round reclaim`](parallel-rounds.md#moving-an-issue-that-is-assigned).
- An `unverifiable` slot. The host could not be asked (herdr unreachable, stale tab handle, pane
  not capturable), so nothing proves the agent is gone. Reap skips it; inspect the tab, then wait or
  `rota round reclaim <slot> --force`, which still refuses while the host cannot be asked at all.
- A parked slot. A `park/<agent>` worktree, clean or not, and any `park/*` branch are never candidates.
- A live or foreign lease. Only a stale one, whose holder is gone on this host.

**Merged branches of adopted work.** A slot adopted with
[`rota worker adopt`](parallel-rounds.md#adopting-work-another-tool-started) is released after its PR
merges, and rota keeps the worktree and branch because another tool made them. When that branch is
merged but still checked out in a worktree outside `.worktrees/`, reap lists it as a `branch` with
`held: checked out at <path>; remove that worktree first`. Remove the worktree yourself (or let the
other tool do it), then `rota reap --apply` deletes the branch. `rota worker gate --prune` and
`rota round wind-down --prune` do both at release time.

**An unreadable registry.** `rota reap` and `rota worker pool reap` read `.rota/workers.json` to learn which
worktrees a slot owns. If the file exists but is not a JSON object, they refuse with `reap refused: ...
fix or remove it` and exit `5`, before listing or deleting anything. Reading it as an empty pool would
treat every slot worktree as unowned. `pool reap` also keeps a slot registered when git cannot remove its
worktree, and names the failure.

**Exit codes.** `0` after a preview or a clean apply. `1` under `--apply` when a deletion failed (the
rest were still removed; the failures are in the output). `2` for an unknown `--kind`. `3` with no
project root. `5` when git fails or `workers.json` is unreadable.

Reap and [`rota round reconcile`](parallel-rounds.md#moving-an-issue-that-is-assigned) split the work:
reconcile reports drift between the registry, host, git and forge and repairs only the safe kinds;
reap deletes. After [`rota round wind-down`](parallel-rounds.md#winding-down), which deletes no branch,
run `rota reap`. It is not the verb for a registered slot: `rota worker pool reap` deregisters a named
slot, and removes its worktree and branch whether or not it holds work.

### Repairing the temp-root marker

A real temp root owned by you must hold a regular `.gitignore` owned by you
with exactly `*` and a trailing newline. Extracting a repository export directly
into `.rota/tmp` can replace this marker. Doctor reports `warn temp-root` even
with ample disk space. Reap says the ignore file has unexpected content and
skips all tmp candidates. Both checks are read-only, and `rota git tmp-dir`
leaves an existing marker alone.

From the main checkout, move the named regular `.gitignore` into a new backup
directory outside the repository, then recreate the marker

```sh
test "$(rota git tmp-dir)" = "$(cd .rota/tmp && pwd -P)" &&
  backup=$(mktemp -d "$HOME/rota-ignore-backup.XXXXXXXX") &&
  mv -n .rota/tmp/.gitignore "$backup/gitignore" &&
  rota git tmp-dir
```

If the paths differ, stop before moving anything. A checkout inside another
project’s temp root uses that enclosing root for scratch. Move the checkout
outside the enclosing temp root before using this procedure.

The unique backup directory and `mv -n` preserve existing files. This recreates only the missing
self-ignore marker. Keep the backup until you have inspected its contents.
Use this step only for the unexpected-content warning on a real, user-owned
root and regular, user-owned marker. Do not replace symlinked or foreign-owned
paths. Inspect those manually.

Preview with `rota reap --kind tmp` afterward. Entries are listed again with
the usual age, checkout, agent and process holds. The repair removes none of
the files an export left behind. Extracted source is still temp-root data,
so inspect the preview before applying cleanup.
