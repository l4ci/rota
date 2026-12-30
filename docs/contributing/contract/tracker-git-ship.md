---
refs:
  - internal/tracker
  - internal/ship
  - internal/land/forgeconfirm
  - internal/config
  - internal/cli/git.go
  - internal/cli/review_span.go
---

## A8: tracker, git, review, ship, release

### rota tracker call
rota tracker call [--provider auto|github|gitlab] -- <cli-arg>...
repo: scoped
data: {"provider": string, "exitCode": number, "stdout": string, "stderr": string}
exit: 1 when the forge CLI ran and exited non-zero (`data.exitCode` carries its code); 2 when no CLI args follow `--`; tracker (5 also when no provider resolves)
old: hv-tracker-call [--provider <p>] -- <cli-arg>...  (flags map 1:1; `--` is required in both)
shim: runs the old helper from the repo's directory (`-C`, `--repo`), captures stdout and stderr and its exit code. Old exit 1 with a usage message becomes 2; old exit 0 and CLI-own non-zero exits (old passes them through) become 0 and 1; old exit 3 becomes 5; old exit 4 becomes 6. `provider` is the resolved one (the `--provider` value, else `forge.provider` when it names github or gitlab, else the old detection).
note: debug passthrough; stdin is replayed only when a CLI arg is `-`, `@-` or `=-`, as before. Text mode writes the CLI's stdout to stdout and its stderr to stderr unchanged (exception to rule 8). No `changed`: the verb cannot know whether the call mutated the forge.
note: a non-zero CLI exit becomes exit 1 with the code in `data.exitCode`, because passing arbitrary codes through would break the exit table.
note: the tracker adapters of one rota process share an in-memory read cache (never persisted). A repeated read (`issue`/`pr`/`mr` `list`, `ls` or `view`, `label list`, `release view`, or a plain `api` GET) is served from it, only a zero exit is cached, and any other call except `auth` drops the whole cache before and after it, so a process never reads data older than its own last write. Long-running loops in one process (`round watch` forge polls, autopilot ticks) drop the cache at the start of each pass (`Deps.freshReads`), so a watch never serves old reads. A whole open `list` (no label or milestone filter) is also held as a complete list, and a later open `list` narrowed by labels alone (all labels must be present, names compared case-insensitively) is answered from it without a forge call; closed and milestone lists are not. A single `tracker call` is one process, so it always reaches the forge. A tracker verb (and the issues provider) whose config holds an invalid `forge.provider` or `issues.source` fails as an internal tracker error (exit 70) instead of defaulting; `issues.retryWaitSeconds` is gone, the retry pause is a fixed 60 s. Adapters state read intent for their GraphQL queries (`ClosingRefs`, `IssueAuthorship`), label listing and release lookup; these reads keep the cache and share the timeout retry. Calls without stated intent use the argv fallback: unknown commands and GraphQL documents (including mutations) remain writes. A read that times out, or that exits non-zero on the CLI's own `context canceled` or `deadline exceeded` error, runs once more; a second failure is the unavailable exit, 5 (`<cli> failed twice`). A write is never retried, since it may have landed. A call cut short by the caller's own cancellation (SIGINT or SIGTERM) exits 130 (`interrupted`), not 70 (#3159). A key-based tracker whose connection lock stays held past its timeout exits 6 (`retry`) (#4837). Checks that trust a comment by its `Author` (worker markers, decision marks, verdict reports) ask a `PushTrust`, and only GitHub is one; a tracker that is not trusts no author, so a display name that two accounts share cannot pass (#4845).

### rota tracker suggest-upstream
rota tracker suggest-upstream --title <text> --body-file <path|-> [--upstream-repo <owner/repo>] --confirm --confirm-note <answer>
repo: none
data: {"url": string, "number": number, "upstreamRepo": string, "changed": bool}
exit: 2 when --title or --body-file is missing, or a confirmation flag is given without the other; 4 when the `public-filing` gate is not cleared (B1; checked after the arguments, before `gh` runs); 5 when `gh` is missing or not authenticated (the hint carries the manual `https://github.com/<repo>/issues/new` URL)
old: hv-issue-suggest --title <text> [--upstream-repo <owner/repo>] < <body-file>
shim: `--body-file` is fed to the old helper's stdin. Old stdout JSON `{"url","number"}` becomes `data`; `upstreamRepo` is the flag, else `ROTA_UPSTREAM_REPO`, else `l4ci/hv-skills`. Old exit 1 with the `gh not available` fallback block becomes 5, and the shim keeps only the `https://github.com/<repo>/issues/new` URL as the hint.
note: the old stdout fallback (title and body echo) is dropped because the caller holds both, and old exit 1 becomes 5.

### rota git base
rota git base
repo: scoped
data: {"base": string}
exit: 2 at an umbrella root without --repo; 3 when no base branch resolves, or when `git.baseBranch` is set and does not resolve
old: hv-base-branch
shim: runs in the repo's directory; `base` is the stdout line. Old exit 1 with `umbrella` in stderr becomes 2; other old exit 1 becomes 3.
note: `git.baseBranch` if set, then main, master, trunk, origin/HEAD when it is empty. A set `git.baseBranch` that does not exist is an error (exit 3), never replaced by a conventional name.
note: in a worker slot (`ROTA_SLOT`) the round routed to a milestone branch, `git base`, the branch-scoped verbs and `ship pr` use that branch as the base. `ship pr` passes it to `gh pr create --base` on GitHub, as it already did for GitLab (`PRNeedsBase` is true for both forges).

### rota git guard clean
rota git guard clean [--context <text>]
repo: scoped
data: {"clean": bool, "greenfield": bool, "dirtyRepos": []string}
exit: 1 when the tree is dirty (`clean: false`); 3 when the directory is not a git repo, or an umbrella root has no `repos.json`
old: hv-guard-clean [<context>]  (`--context <text>` is the old free-text positional)
shim: `clean` is true on old exit 0. `greenfield` is true when stderr carries the `fresh repo (no commits yet)` variant. `dirtyRepos` is the sub-repo list from the umbrella variant, else empty. Old exit 2 becomes 3.
note: `--context` only changes the stderr message (default `this command`). At an umbrella root the verb walks the registered sub-repos; `--repo` limits it to one.
note: the repository's registered linked worktrees (`git worktree list`) are not a change while they are untracked, so a cycle's open worktree in a project whose `.gitignore` lacks `.claude/worktrees/` does not refuse. A worktree in the index is a change, and so is any other file beside the worktrees. `work start` and `ship undo` read the tree by the same rule.

### rota git guard feature-branch
rota git guard feature-branch [<branch>]
repo: scoped
data: {"feature": bool, "branch"?: string, "base"?: string, "reason"?: string}
exit: 1 when the branch is the base branch or HEAD is detached (`feature: false`, `reason` is `base` or `detached`); 2 at an umbrella root without --repo
old: hv-guard-feature-branch [<branch>]
shim: `feature` is true on exit 0. `branch` defaults to the current branch (absent when detached). `base` comes from `hv-base-branch`. `reason` is derived from the stderr text (`refusing to operate` is `base`, `detached HEAD` is `detached`). Old exit 1 with `umbrella` in stderr becomes 2.
note: in a milestone-routed worker slot, `base` is the slot base reported by `git base`. The guard refuses both that branch and the project base; a bad project base configuration still exits 3.

### rota git branch
rota git branch <name> --repos <a,b,...>
repo: none
data: {"branch": string, "repos": []string, "changed": bool}
exit: 2 when --repos is empty; 3 when a named repo is unknown; 4 when the branch already exists in any listed repo (nothing is created anywhere); 5 when creating the branch fails in a repo
old: hv-multi-branch-create --branch <name> --repos "<a, b, ...>"
shim: `<name>` is `--branch`. `--repos` is passed as one string to the old `--repos`. Old exit 1 is split by message (`already exists in:` becomes 4 with the names in the message, `failed to create` becomes 5). Old pass-through exit from `hv-resolve-repos` becomes 3. `repos` is the resolved list. The branch is created without switching HEAD.
note: `--repos` is a list flag, not the global `--repo`. Spaces after commas, which the old helper accepted, are rejected.

### rota git worktree-path
rota git worktree-path <branch>
repo: scoped
data: {"path": string}
exit: 2 when --repo is missing; 3 when the umbrella or repo cannot be resolved
old: hv-worktree-path --repo <repo> <branch>  (global `--repo` becomes the old first-arg flag)
shim: `path` is the stdout line, `<umbrella>/.claude/worktrees/<repo>/<branch>`. Old exit 1 with a usage message becomes 2; other old exit 1 becomes 3.

### rota git tmp-dir
rota git tmp-dir
repo: scoped
data: {"path": string, "project": bool}
exit: 2 at an umbrella root without --repo; 5 when the root cannot be created
note: `path` is the project temp root, `.rota/tmp` of the project in the main checkout (its folder there when it lies below the repository top), the same from the main checkout and every linked worktree; it is created (0700, with a `.gitignore` of `*`) on first use. Outside a rota project (no `.rota/` in the main checkout, a bare repository, or not a repository) `path` is the system temp dir and `project` is false. A `.rota` or `.rota/tmp` that is a symlink is not used. New verb (#2499), no old helper.

### rota review scope
rota review scope [<branch>]
repo: scoped
data: {"branch": string, "base": string, "commitCount": number, "commits": [{"hash": string, "subject": string}], "touchedFiles": []string, "referencedIds": []string, "intents": [{"id": string, "type": "B"|"F"|"T"|null, "title": string, "entry": string}]}
issue mode: when `issues.source` is a tracker, `referencedIds` are issue refs (`"#12"`): the branch's leading issue (`<agent>/<issue>[-<slug>]`, where the issue is a number or a tracker key such as `PROJ-12`, which is listed without a `#`) plus the `#N` after a closing keyword (Closes/Fixes/Resolves and -s/-d/-ed, any case, comma lists) in commit messages. Each resolves through the backend's get into an intent; a ref that does not resolve (offline, unknown) stays in `referencedIds` with no intent. File mode is unchanged (bracketed IDs, BACKLOG/ARCHIVE corpus).
exit: 2 at an umbrella root without --repo; 3 when the branch does not exist; 1 when the branch is the base branch; 5 when git fails Exit 1 carries no `data`: there is no answer to give.
old: hv-review-scope [--repo <repo>] [<branch>]
shim: the old JSON is passed through as `data` (already camelCase). Old exit 1 is split by message (`umbrella` becomes 2, unknown branch becomes 3, branch equals base becomes 1, other git errors become 5). `branch` defaults to the current branch.

note: Branch arguments for `review scope`, `brief`, `depth`, `scaffolding` and `package` accept a bare name that exists only as `refs/remotes/<remote>/<branch>` (`<remote>` is `git.remote`, default `origin`), resolving it as `<remote>/<branch>`. A local branch wins. Base-branch refusals compare the bare branch name.

note: (#4317) scope, brief, scaffolding, package, depth and change classification share the review span: an explicit `--base` wins where accepted, else the same-repository open PR's resolvable base, else the calling slot's base or the project default. The range starts at `<remote>/<base>` when the PR is open and that ref exists, as at the gate; without a PR, only when that ref is strictly ahead of the local base. So a local base that lags adds no commits of other PRs. An explicit `--base` is measured as given, and the reported base stays the branch name. An open integration branch narrows the span to its fix commits using the same `ReviewSince` boundary as the gate; the reported base remains the target branch. When the forge exists but the open PR cannot be read, the span falls back to the project base with a warning; a local forge or a missing CLI is silent. An unreadable slot registry is an error, not the project base. `review package` counts only files that differ across the span. Package's explicit `--since` overrides that boundary.

### rota review brief
rota review brief [<branch>]
repo: scoped
data: {"branch": string, "base": string, "commitCount": number, "brief": string}
exit: 2 at an umbrella root without --repo; 3 when the branch does not exist; 1 when the branch is the base branch or has no commits beyond it; 5 when git fails Exit 1 carries no `data`: there is no answer to give.
old: hv-second-opinion-brief [--repo <repo>] <branch>
shim: `brief` is the old stdout markdown; `branch` defaults to the current branch (the shim resolves it); `base` and `commitCount` come from a `hv-review-scope` call. Old exit 1 is split by message as in `rota review scope`; old exit 2 (no commits beyond base) becomes 1.
note: text mode prints the brief verbatim, as for `show` verbs, so `> "$BRIEF"` still works.
note: the triage tree's `brief --fresh` drops the flag, because the verb has no other mode.
note: `<branch>` is optional (default current branch) to match `scope`, where the old helper required it.

### rota change classify
rota change classify [<branch>] [--base <ref>] [--json]
repo: scoped
data: {"branch": string, "base": string, "tier": "docs"|"small"|"full", "reason": string, "files": [string], "changedLines": number}
exit: 2 at an umbrella root without --repo; 3 when the branch does not exist; 1 when the branch is the base (classifying the base against itself is refused); 0 otherwise. A diff, line count, PR body or `change.*` config that cannot be read is not an error: the tier is `full` and `reason` says why.
old: none (added with change tiers, #2348).
note: changed paths are repository-relative and include the whole repository, even when called from a subdirectory with `diff.relative` enabled.
note: text is `TIER <branch> — <tier> (<reason>)`. Rules, first match wins: a `Door: one-way` line in the branch's PR body is `full`; a changed file matching `change.riskyPaths` is `full`; no changed files is `full`; every file a Markdown or image file (`.md`, `.png`, `.jpg`, `.jpeg`, `.gif`, `.svg`, `.webp`) matching `change.docsPaths` is `docs`; `change.smallBelow` above 0 with fewer changed lines (added plus deleted) than it, no binary file (its lines cannot be counted) and every code file matching `change.smallPaths` is `small`; else `full`. A rename lists both paths. `files` are the deciding files. Globs: `*` within a segment, `**` a whole segment, a pattern with no slash matches the root only, no braces, no leading slash. Read-only. `rota worker gate`, `rota worker train` and `rota review depth` read the tier through the same function; a `change.riskyPaths` match also makes the review depth `full`.

### rota review depth
rota review depth [<branch>] [--labels <a,b>]
repo: scoped
note: reads the issue behind a `<agent>/<issue>-<slug>` branch from the tracker when the `ship.review` policy can use it (a `labels` map to match, or scope drift on a policy that can come out below `full`); `--labels` adds to its labels. The base depth comes from a matching label (the strictest wins, `none` is final), then `lightBelow` against the changed lines, then `default`. A one-way door (a `Door: one-way` line in the branch's open PR body), a diff touching files the issue never named (scope drift; docs, frozen records, golden files and smoke sections are ignored unless `supportPaths` replaces them), a changed file matching a `paths` glob or one matching `change.riskyPaths` (signal `risky`) raises the depth, never lowers it.
data: {"branch": string, "base": string, "baseSource": "pr"|"default", "depth": "full"|"light"|"none", "signal": "label"|"door"|"scope-drift"|"path"|"risky"|"size"|"tier"|"default", "why": string, "changedLines": number, "tier": "docs"|"small"|"full", "labels": [string], "bundle"?: [string], "previousDepth"?: string, "depthNote"?: string, "cross"?: string, "crossWhy"?: string, "lenses": [{"name": "security"|"perf"|"ux", "why": string}], "coverage": {"depth": "full"|"light", "head": string, "covered": bool, "blocking": bool, "reuse": bool, "core": [string], "cross": bool, "lenses": [string]}}
exit: 2 at an umbrella root without --repo; 3 when the branch does not exist; 1 when ship.review, review.crossLabels, review.lenses, or round.harnesses is malformed, the issue's labels cannot be read, or the forge cannot be reached to read the PR body (a local forge or a missing forge CLI has no PR to read, and `why` then notes that no Door line was read)
note: `signal` names the rule that decided; `tier` is the change tier (see `rota change classify`) and the signal when it decided: a `docs` tier resolves `none` (`why` `docs-only change (tier docs)`), even under `ship.review` `full`, and a docs diff never counts as scope drift; a `small` tier caps the base depth and scope drift at `light` (`small change (tier small)`). A label-decided depth still wins; a Door line and `paths` globs still raise it. `bundle` lists the member issues when the branch is a bundled slot's (or queued PR's): each bundled issue is read like the lead, its depth decided on its own labels, and the highest wins, with every issue's declared files counting for scope drift. `previousDepth` and `depthNote` appear when the depth rose since the branch's newest recorded review set (`review depth <old> -> <new> (<why>): record the missing review verdict before gating`); the text prints the note on a second line.
note: (#4242) `base` is the base branch of the branch's open PR in this project (a milestone branch, say) when that PR exists and its base resolves here, so a PR into a milestone branch is measured against it and not against the default; `baseSource` is then `pr`, else `default`. The text prints `REVIEW-BASE <branch> — <base> (open PR #<n>)` or `(default base)` on its own line. The raised-depth note a verdict record carries (`depthNote`) uses the same base.
note: (#1612) `cross` is the cross-harness review requirement, present only when `round.harnesses` is set, `review.crossLabels` is non-empty and the issue carries a label in `review.crossLabels` or a `review:<harness>`/`review:none` label; the issue is then read even when `ship.review` has no use for it. It is the harness that must record a `review-cross` verdict, or `none`: `review:none` (which beats `review:<harness>`), a `review:<harness>` label without a trigger label, or no reviewer harness in `round.harnesses` other than the author's. A `review:<harness>` label (`claude` or `codex`) picks the reviewer; otherwise it is the first `claude` or `codex` entry of `round.harnesses` that is not the author's harness: the kind of the slot holding the branch, else the issue's `harness:<kind>` label, else the first of `round.harnesses`, else `claude`. A `review:<x>` naming neither is not a routing label. In a bundle each issue resolves on its own labels and a harness beats `none`. `crossWhy` names the labels and setting that decided; the text prints `REVIEW-CROSS <branch> — <cross> (<crossWhy>)` on its own line.
note: (#3315) with `review.accounts` set, `cross` is also active without `round.harnesses`, and an account decides the reviewer. A label `review:<harness>` still fixes the harness and `review:none` still skips; otherwise the reviewer is the `review.accounts` entry with the most headroom (`placement` scale, see `round assign`) whose harness is a reviewer (`claude` or `codex`) other than the author's. When every eligible entry is cooling, limited or has no usable login, the `round.accounts` entry with the most headroom of such a harness takes over (a harness with no entry counts as its ambient login, a review-only harness is left out); `crossWhy` says `fell back to round.accounts <name>` and names each skipped review account with its reason. When no account of any other harness is usable, `cross` is `none` and `crossWhy` contains `; unavailable:`: never a same-harness review. The chosen account is `data.crossAccount` `{kind, name, dir, headroom?, fellBack}` (absent with `review.accounts` empty) and the text line `REVIEW-ACCOUNT <branch> — <kind> account <name> dir <dir> [(fallback to round.accounts)]`; `rota review depth` reads the meters (Claude's usage meter, Codex's `app-server` quota, the limit log), the gate does not: its `cross` is the first eligible harness by configuration, and a `review-cross` verdict from any eligible non-author harness satisfies it, since headroom moves between the review and the gate. A `review:<harness>` label keeps the exact-harness requirement.
note: (#2064) `lenses` is always present: the review lenses the branch triggers, in `security`, `perf`, `ux` order, each `why` being `path <file>` (the first changed file, renames counting both paths, matching a `review.lenses.<lens>.paths` glob) or `label <name>` (a label of the lead or any bundled issue in `review.lenses.<lens>.labels`). A lens with no match is absent, depth `none` lists none, and an empty `review.lenses` lists none. The issue is read when a lens has labels, even when `ship.review` has no use for it. The text prints `REVIEW-LENS <branch> — <lens> (<why>)` on its own line per lens.
note: (#5362) `coverage` says whether the review records at the head already meet the depth (`none` is measured as `full`): `core`, `cross` and `lenses` are what is still missing, `reuse` is `covered` and not `blocking`.

### rota review scaffolding
rota review scaffolding [<branch>] [--base <branch>]
repo: scoped
data: {"findings": [{"file": string, "line": number, "text": string}]}
exit: 2 at an umbrella root without --repo; 3 when a named branch or base does not exist, or when no base resolves and `--base` is not given (hint: pass `--base <ref>`); 5 when git fails
old: hv-review-scaffolding [--repo <repo>] <base> <branch>
shim: passes `--base`, else `hv-base-branch` (no `main` fallback), and `<branch>`, else the current branch, as the old two positionals. Each stdout line `<file>:<line>:<text>` becomes one finding; empty output gives `{"findings": []}`.
note: findings are added diff lines matching `Task N`, `in flight`, `placeholder`, `added later` or `not yet wired`. Finding nothing is exit 0, as before.

### rota review package
rota review package [<branch>] [--base <ref>] [--since <sha>]
repo: scoped
data: {"path": string, "files": number, "bytes": number, "head": string}
exit: 2 at an umbrella root without --repo; 3 when the branch, base or `--since` commit does not exist, when the range is empty, when `--since` is not an ancestor of the branch, when the branch and base share no history, or when a local `<branch>` head differs from `<remote>/<branch>` (`<remote>` is `git.remote`, default `origin`; push, or fetch if the remote is ahead; a branch with no copy on the remote passes); 1 when the branch is the resolved base; 5 when git fails
old: none (new verb)
note: writes `<project root>/.rota/review/<branch>.md` (gitignored; `/` in the branch becomes `-`) with the commits, `git diff --stat` and `git diff -U10`, and prints the absolute path. The file is rewritten on every call. `data.head` is the branch sha resolved once and diffed; pass it to `rota verdict add --sha`.
note: packaging the resolved slot/project base branch exits 1 with or without `--base` or `--since`; overrides do not bypass that refusal. For other branches, a range made empty by `--base` or `--since` exits 3; an earlier `--since` may select a nonempty range even when the explicit base equals the feature branch.
note: the base need not be an ancestor of the branch tip: the diff is `base...branch`, so a base that moved on since the fork is fine. Only unrelated histories fail. `--since` is a point on the branch and must be an ancestor; the range is then `since..branch`. (#4014) When `since..branch` holds merges and every one only brings in the base (its other parents are reachable from the base or `<remote>/<base>`), the file packages the branch's own commits only: `git log --first-parent` with each commit's patch after its `commit <sha> <subject>` line, a merge showing only its conflict resolution, and `files` counting those paths. Any other merge keeps the plain `since..branch` diff.

note: (#3096) with no `--since`, the branch of an open (not landed) integration record in `workers.json` is packaged on its fix commits only: `--since` defaults to the parent of the oldest fix commit, or the assembled tip when there is none. The other review verbs and change classification use the same boundary. Any other branch, or an unreadable registry, keeps the whole-branch range. A failure resolving that parent exits 3.

### rota review prepare
rota review prepare <commit> [--branch <branch>]
repo: scoped
data: {"changed": bool, "path": string, "head": string}
exit: 2 at an umbrella root without --repo; 3 when the commit cannot be resolved; 4 when the branch (`--branch`, else `<commit>`) has a round PR and its local tip is not the prepared commit; 5 when archive creation, extraction, setup or the scratch ownership record fails
old: none (new verb)
note: (#5950) when `--branch` (default: `<commit>`) is the PR branch of a round slot or queued PR, the ledger records a `review` row with the head: the review start that `round summary` measures from.
note: a bare remote-only branch name also resolves through `<remote>/<branch>` (`git.remote`, default `origin`), as for the other branch-reading review verbs.
note: (#4014) a `<commit>` that names a local branch is refused (exit 3) when its head differs from `<remote>/<branch>`, as for `review package`. Resolves the requested commit once, archives that SHA, and extracts into a fresh private temporary directory without registering a git worktree. The directory sits under the project temp root (`rota git tmp-dir`: `.rota/tmp` of the main checkout, the same from every worktree), or under the system temp dir outside a rota project. Its parent also holds an empty git repository, so git run inside the tree stops there and never reaches the enclosing checkout. `path` is the absolute extracted tree, `head` the resolved SHA; `.review/` is created for caller inputs. A tracked `.review` refuses setup. Archive creation and extraction are checked separately, and setup failures return no launchable result and attempt removal of only the new temporary directory. A failed removal is reported with its path. No live-checkout fallback exists. The caller copies its inputs before launching and uses `path` as the reviewer cwd. This cwd is disposable, not an OS sandbox: absolute-path access and ambient user configuration remain reachable.

### rota review cleanup
rota review cleanup <workspace>
repo: none
data: {"changed": bool, "path": string, "head": string}
exit: 4 when the path is not an owned prepared workspace; 5 when removal fails
old: none (new verb)
note: accepts only the absolute `path` returned by preparation whose private parent sits directly in one of the temp roots: the system temp dir, or the existing project temp root of the working directory's repository (an exact parent, never a deeper path or another directory of the project; a symlinked `.rota` or `.rota/tmp` is no root). Either is reached directly or through a symlinked ancestor such as macOS `/var` -> `/private/var`, resolved before comparison and reported canonical. It needs a matching ownership record outside the extracted tree. Removes that workspace's private temporary parent and no other workspace; symlinks inside it are removed without following their targets. Missing, malformed or symlinked ownership records and a symlinked workspace directory or `tree` refuse. A cleanup failure is surfaced, never retried against a broader path. Call after reviewer success, failure or cancellation, from the repository preparation ran in (or a worktree of it), with the same temporary-directory environment.

### rota review probe
rota review probe -- <command> [<arg>...]
repo: none
data: {"changed": bool, "exitCode": number, "stdout": string, "stderr": string}
exit: 2 without a command after `--`; 1 when the command exits nonzero (its exit code is in `data.exitCode`); 4 on a support machine (arbitrary-command fence); 5 when temporary setup, process launch or cleanup fails
old: none (new verb)
note: runs the command as an argument vector in the current directory, with empty stdin. Uses a fresh private temporary root (under the project temp root, else the system temp dir) for `HOME`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `ROTA_CONFIG_DIR`, `GH_CONFIG_DIR`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR` and `OPENCODE_CONFIG_DIR`, replacing inherited values. Each directory is created before launch; setup failure never launches the command. Other environment variables are inherited. The subprocess is bounded by the normal process timeout and runs in its own process group for cancellation. Output is captured in the result; text mode prints stdout and stderr. Removes the temporary root after success, nonzero exit, launch failure or cancellation, and reports a cleanup failure with its path. Use one shell command for multi-step probes that need the same temporary config state. The managed reviewer briefs require this operation for binary probes, using the caller's installed binary; harness launch and authentication are unchanged.
note: this is environment isolation, not an OS sandbox. Unsandboxed commands can still access arbitrary absolute paths, expand tildes through passwd, and inspect process environments. A command that explicitly overrides the temporary config roots defeats that isolation.

### rota review queue
rota review queue
repo: scoped
data: {"items": [{"id": string, "type": "B"|"F"|"T", "number": number, "title": string, "repo"?: string, "prs": [{"number": number, "title": string, "branch": string, "url": string, "body": string}]}]}
exit: backend (issue-only); tracker
old: hv-review-queue
shim: wraps the old array as `items` (lowest issue number first). The old file backend printed `[]` with a stderr note and exit 0; the shim turns that into `backend`. Old exit 1 for usage becomes 2, other old exit 1 and old exit 3 become 5, old exit 4 becomes 6. With --repo, the shim filters `items` on `repo`.
note: at an umbrella root without --repo the verb covers every sub-repo and IDs are qualified (`ghrepo:12`); `--repo` narrows it to one sub-repo, which the old helper could not do.
note: issues come from `issues.source`, PRs from the forge. On `github` and `gitlab` both are one adapter; on `jira`, `linear` and `itsaplan` the PRs are read from `forge.provider` and linked by the key in the branch or title, `id` is the key and `number` is absent. An origin naming no forge fails with `blockedBy: "forge"` (exit 1, read-only verb); a local forge is exit 5.
note: the file backend was an empty success and is now `backend` (4), per the shared rule.

### rota ship body
rota ship body [<branch>]
repo: scoped
data: {"branch": string, "body": string}
exit: 2 at an umbrella root without --repo; 3 when the branch does not exist; 1 when the branch is the base branch or has no commits beyond it; 5 when git fails Exit 1 carries no `data`: there is no answer to give.
old: hv-ship-body <branch>
shim: runs in the repo's directory (`hv-resolve-repo-path`, since the old helper had no --repo), `branch` defaulting to the current one. `body` is the old stdout (`## Summary`, `## Items resolved`, `Closes #N` lines). Old exit 1 is split by message as in `rota review scope` (branch equals base or no commits beyond it becomes 1).
note: text mode prints the body verbatim. The caller appends `## Test plan` and pipes the result to `rota ship pr --body-file -`.
note: `<branch>` is optional (default current branch), as for `rota review brief`.

### rota ship pr
rota ship pr <branch> --title <text> --body-file <path|-> [--items <ID>[,<ID>…]]
repo: scoped
note: PR creation never removes a worktree; it can run inside a round slot or cycle worktree, including one with uncommitted files.
data: {"branch": string, "url": string, "provider": string, "number"?: number, "items": []string, "existing"?: true, "reports"?: [{"kind": string, "sha": string, "report": "posted"|"pending", "reportReason"?: string}], "report"?: "posted"|"pending", "reportReason"?: string, "changed": bool}; failure data on exit 4 is the verdict-refusal shape (B3)
exit: 2 when --title or --body-file is missing or the body is empty, or at an umbrella root without --repo; 3 when an --items item is unknown, the branch does not exist, or no base branch resolves; 4 when a FAIL verdict blocks the branch (B3; checked after the --items lookup and before the push); 4 when the origin names no forge and `forge.provider` names none (`blockedBy: forge`); 4 when `git.remote` is not a valid remote name (checked before the push); 5 when the push fails; tracker
old: hv-pr [--repo <repo>] [--closes <ID,ID>] <branch> <title> < <body-file>    (`--items` is the old `--closes`)
shim: `--body-file` goes to the old stdin; `--title` is the second positional. `url` is the last stdout line, `number` the trailing digits of the URL, `provider` from the URL host. Old exit 1 is split by message (missing body becomes 2, unknown item becomes 3, CLI error becomes 5); old exit 3 becomes 5; old exit 4 becomes 6.
note: in issue mode `--items` appends `Closes #<n>` lines to the PR body; in file mode it is accepted and ignored. An item of a key-based tracker (Jira, Linear, Itsaplan) gets no line, since the tracker links a PR by its own key convention; for each such item the PR will not close, the verb warns and names `rota item complete <ID> --commit <sha>`. An unknown item fails before the push, and `data.items` echoes the IDs as given. A line of the body that starts with `Refs #<n>` (a list marker, a colon, any case and a list such as `Refs #4, #5` are accepted) keeps `--items` from adding `Closes #<n>` for each number it names, so a partial-slice PR leaves its issue open.
note: after opening or reusing the PR, retries the latest local verdict reports against that PR, including reviews recorded before it existed. When records exist, `reports` lists their delivery and `report` summarizes it. Posting failures leave the PR open and the verb successful, with `report: pending`, `reportReason` and a warning naming `rota verdict post <branch>` for retry. With no verdict records, no report fields or report tracker calls are added.
note: a branch that already has an open PR in the project's own repository keeps it, whatever its base: the verb pushes the branch and returns that PR with `existing: true`, and `changed` says whether the push moved the branch. The PR's title and body stay as they are, `Closes` lines included, and a warning says so. A fork's PR from the same branch name does not count. The lookup runs before the push, so a failed one pushes nothing.
note: the branch is pushed to `git.remote` (default `origin`).
note: old `--closes` is renamed `--items`, the one item-ID list flag (rule 11).
note: the provider is the forge rule's, as an actor: an origin that names neither github nor gitlab is refused, where the old helper fell back to `github`. `forge.provider: local` (or `auto` with no origin remote) means direct merge: there is no PR to open.
note: no resolvable base branch is exit 3 (`resolution`, conventions); the shim maps the old helper's failure there to 5.
note: in umbrella issue mode `--items` resolves inside the sub-repo the PR opens in (`--repo`, else the one the working directory is in); an item of another sub-repo is unknown there (3), and with neither the verb exits 2.

### rota ship merge
rota ship merge <branch> --body-file <path|-> [--confirm --confirm-note <answer>]
repo: scoped
note: the branch is resolved to a commit before the gates run. Verdict recovery and checking, the merge-approval changed-path diff and the local merge use that pinned commit even if the branch ref moves. Verdict records remain keyed by branch, and locally recorded stale FAILs keep blocking as before.
note: the merge-approval gate counts both names of a rename, so moving a file out of a `ship.mergeApprovalPaths` path needs approval (#4372). The gate and train use the same rule.
note: commits added after the pin are not gated or merged by this operation and need their own review and merge. After a successful merge, if the branch tip differs from the pin, the branch is kept and exit 4 reports that the pin landed and names the current tip. This also keeps a branch that moved backwards to an already merged commit.
note: scripts treat exit 4 with `blockedBy: "branch moved"` and `changed: true` as landed with the branch kept, never retry the merge, and use `sha` for post-merge bookkeeping (`rota ship finish <branch> --commit <sha>`). Text stdout prints the merge sha as its last line, as on success. The report names the base and merge sha. A later Git failure is exit 5 with a message that the pin landed and the merge sha when readable; if both hash reads fail, the message explicitly says it could not read the sha rather than implying nothing landed.
note: worktree cleanup requires a matching `(branch, repo, worktree)` entry in `status.json`, as recorded by `/rota-work`. Cleanup refuses with exit 4 and `blockedBy: "worktree"` before merging when the worktree belongs to a registered round slot, contains the current directory (including nested or symlink paths), lacks that ownership record, or has modified, staged, untracked or ignored files. Only rota's ignored lock sidecars (`*.lock` under a `.rota/`) and the `.rota/debug/.gitignore` that `rota debug session put` writes (content exactly `*`) do not count, since they hold no content; every other ignored file does, rota's own debug sessions, handoff notes, proof and verdicts included. Run from outside the cycle worktree. Cleanup never uses `--force` or guesses ownership from a path or branch name.
data: {"branch": string, "base": string, "sha": string, "changed": bool}; failure data on the B3 refusal is the verdict-refusal shape; after landing a pin whose branch moved: {"branch": string, "base": string, "sha": string, "changed": true, "blockedBy": "branch moved", "pinned": string, "tip": string, "branchKept": true}, where sha is the short merge hash and pinned/tip are full commit IDs
exit: 2 when --body-file is missing or empty, at an umbrella root without --repo, a confirmation flag is given without the other, or `ship.mergeApproval` is not `none`, `all` or `paths`; 4 when a FAIL verdict blocks the branch (B3; checked after the base resolves, before the merge-approval gate and before any change); 4 when `ship.mergeApproval` covers this merge and the `merge-approval` gate is not cleared (B1; checked after the base resolves and before the worktree is cleared, so a refusal changes nothing); 3 when the branch does not exist or no base branch resolves; 4 when the merge conflicts (the merge is aborted, so the tree is left as it was and `changed` is false) or the branch is the base branch; 4 when an uncommitted change in rota's own backlog files (`backlog.OwnsPath`) blocks the checkout of the base (`blockedBy: "dirty tree"`; checked before the verdict, so nothing changed); 4 after a successful merge when the branch tip differs from the pin (`changed: true`, branch kept); 5 when git fails otherwise
old: hv-merge [--repo <repo>] <branch> < <body-file>
shim: `--body-file` goes to the old stdin. `sha` is the last stdout line (`git log -1 --format=%h`). `base` is `hv-base-branch`. The shim removes the branch's worktree first (the old `hv-worktree-clear` pre-step, which runs inside the old helper), then merges, deletes the branch. Old exit 1 is split by message. The Go verb keeps the branch when its tip moved after the pin, as described above.
note: the merge message is the body; its subject must start `merge: ` for `rota ship undo` to recognise the cycle. The old helper did not check it, and the contract does not either. Mutation is `git checkout <base>`, `git merge --no-ff`, `git branch -d`.

note: the dirty-tree refusal is only for backlog files that differ between `HEAD` and the base, since git carries every other change over the checkout. The message names those files and the hint gives the `git add` and `git commit` command for all uncommitted backlog files. The verb does not commit them itself, as that would move the head the verdict covers. A user's own file that blocks the checkout stays exit 5.

note: (#5949) An explicit CONCERNS hold refuses `ship merge` and `ship pr-merge` with exit 4, `blockedBy: "verdict"`, the held SHA, staleness and the scoped release command. Opening the PR with `ship pr` remains allowed.

### rota ship finish
rota ship finish [<branch>] [--commit <sha>]
repo: scoped
data: {"branch": string, "base": string, "commit": string, "status": {"removed": number, "handoffRemoved": bool}, "items": {"referenced": []string, "completed": []string, "alreadyDone": []string, "leftOpen": []string, "unproven": []string, "unknown": []string, "skipped": string|null}, "signals": {"items": number, "files": number, "debugCycles": number}, "learn": {"action": "fire"|"skip", "reason": string, "nudge": string}, "docs": {"action": "fire"|"skip", "reason": string}, "release": {"action": "fire"|"skip", "reason": string, "message": string}, "autonomy": "off"|"roundtrip"|"auto", "changed": bool}
exit: 2 when more than one branch is given, or at an umbrella root without --repo; 3 when an explicit `--commit` is not a merge commit, when the branch is gone and `HEAD` is not a merge commit, or no base branch resolves; 4 when `ROTA_SLOT` is set (`blockedBy: "round worker"`) or the project is an umbrella (`blockedBy: "umbrella"`), before any change; 4 when a referenced item has no proof row (`blockedBy: "proof missing"`), after everything else ran, with the same data and the IDs in `items.unproven`; 5 when git fails
note: the bookkeeping tail of `/rota-ship` (Steps 7 to 9.5) in one call. It removes the branch's `status.json` entry and handoff note, completes still-open referenced items at `commit` on the file backend (except as the next note says; `items.skipped` is `"issue backend"` on a tracker, where the PR merge closes them), and evaluates the post-cycle trigger gate (`skills/references/post-cycle-trigger-gate.md`, *The condition*): `learn` fires on 2+ referenced items, 5+ touched files or 2+ debug cycles for a referenced bug (`signals.debugCycles`: the most `debug-fix` FAIL records in the verdict store for any one referenced item, `debug-reset` or not); `docs` is `skip` unless `docs.afterWork` is on, then the same gate; `release` fires when `rota release pending` has `shouldNudge` and a `lastTag`, and `message` is its message. It never dispatches a skill: the caller acts on `fire`.
note: before the landing (the branch exists and no `--commit`), an item whose done line is committed at the branch tip is `alreadyDone`: the landing brings that line, and a second one on the base would conflict with it. Any other open item with proof is `leftOpen` while the branch has an open PR, or when the forge cannot be read; the text output names it. It is closed with `rota item complete <ID> --commit <merge sha>` after the landing. This holds for branch isolation too, where the checkout is the PR branch. With no open PR, or no forge to ask, the item is completed at the branch tip.
note: an explicit `--commit M` always reads the merge cycle as `M^1..M^2`, and `commit` is `M`, including when the branch was kept at a later tip. Without the flag, the cycle is the branch's commits against the base while the branch exists (PR path; an open PR is measured from `<remote>/<base>` when that ref exists), with `commit` at the branch tip; after `rota ship merge` deleted it, the merge commit `HEAD` as `HEAD^1..HEAD^2`.
note: idempotent. A run that removes no status entry and completes no item reports `changed: false` and every gate `skip` with reason `already finished`.

### rota ship pr-merge
rota ship pr-merge <pr> [--items <ID>[,<ID>…]] [--confirm --confirm-note <answer> | --approval <escalation> | --escalate]
repo: scoped
data: {"pr": number, "sha": string, "closed": []string, "changed": bool}; failure data on exit 4: {"pr": number, "merged": bool, "unproven": []string, "changesRequested": []string, "changed": bool}, or the manual-gate shape (B1)
exit: 2 when <pr> is not all digits, at an umbrella root without --repo, a confirmation flag is given without the other, or `ship.mergeApproval` is invalid; 4 when `git.remote` is not a valid remote name (checked before the PR is read); 4 when a FAIL verdict blocks the PR's head branch (B3; checked once the PR and its items resolve, before the merge-approval gate and the proof check, so a refusal records no `changes-requested`; failure data is the verdict-refusal shape plus `pr`); 4 also when `ship.mergeApproval` covers this PR and the `merge-approval` gate is not cleared (B1; checked before the proof check, so a refusal records no `changes-requested`); 4 also when an open linked item with explicit `AC-n` criteria has one unmet (`blockedBy: "unmet acceptance"`; checked after the merge-approval gate and before the proof check, so the item is not set to `changes-requested`; an already closed item is skipped); 3 when the PR or an item is unknown, or the PR is not open (closed or already merged); 4 when the merge fails or an item has no proof (the item is set to changes-requested); backend (issue-only); tracker; with `--approval`, 2, 3 or 4 as "C5: merge policy and approval requests" lists, and two of `--approval`, `--escalate`, `--confirm` together is 2
old: hv-pr-merge <pr> [--items <ID,ID>] [--repo <repo>]
shim: `sha` and `closed` come from `merged <pr> as <sha7>` and the `closed <ID>` lines. Old exit 1 is split by message (non-digit PR becomes 2, unknown PR or item becomes 3, tracker failure becomes 5); old exit 5 (unproven) becomes 4; otherwise the old backend rc mapping applies.
note: unproven items still move to `changes-requested` on exit 4; the failure `data` lists them in `unproven` and `changesRequested` with `changed: true` (conventions).
note: when the PR merged but a linked item did not close, the verb exits 1 with `merged: true`, `sha`, `closed`, `failed` (the item IDs) and `changed: true` in the failure data; every item is tried, and the hint says to close the listed items with `rota item complete`.
note: on `jira`, `linear` and `itsaplan` the PR is read and merged on the forge, and without `--items` its linked items are the keys in its branch and title (a forge number such as `Closes #12` names nothing there). The acceptance and proof checks cover them. The merge leaves an open item open and keeps its claim: it is in neither `closed` nor `failed`, and a warning names it with `rota item complete <id> --commit <sha>`. An origin naming no forge is exit 4 with `blockedBy: "forge"`.
note: when the PR's base is `milestone/<id>`, the verb follows the worker gate's rule: each linked item gets `on-milestone/<id>` (created if needed) before it closes, also when it is already closed, and an open item labelled `partial-slice` stays open, is in neither `closed` nor `failed`, and is named in a warning. To close it with the final slice, remove `partial-slice` before the merge. A label that cannot be added leaves the item open and lists it in `failed`; on this base the hint names `rota issues label <id> --add on-milestone/<id>` before `rota item complete`. Other bases get no label.
note: the merge approver receives the resolved open PR and the head pinned for landing. Verdict recovery uses that PR's number and `SameRepository` metadata, never a second branch-to-PR lookup or a replacement head read. Recovered reports and verdict staleness are checked against the pinned head, including when the local branch is absent. A newer head's PASS cannot clear the pin's FAIL; the forge refuses a merge when the head has moved past the pin.
note: once a linked item is closed, the verb releases the claim held under the merged head branch (the ID `work start` claims with), so a reopened item can be claimed again. Claims under any other ID, a fork PR's branch, an item that stays open and an item whose close failed keep their claims. A release that fails is a warning; the merge result stands. `rota item reopen` releases no claim: it cannot tell a finished one from a live worker's.
note: each open linked item's proof and acceptance checks share one trusted-note snapshot before the merge. Post-merge closing refreshes the issue state and labels but does not re-read notes or repeat a gate that already passed. An item closed before the gate and reopened during landing still needs its first completion gate.
note: ship and the worker gate share the merge confirmation rule in `internal/land/forgeconfirm`: read the forge up to five times, two seconds apart, requiring `MERGED` and waiting for the merge SHA to appear. Adapter confirmation reads bypass the invocation cache; the CLI worker forge is constructed with uncached reads. The gate keeps its `ROTA_GATE_SHA_WAIT` override and falls back to the verified head when the merged PR has no merge SHA; ship retains GitLab's fast-forward ancestry check, against `<git.remote>/<base>` (default `origin`), and reports an unconfirmed GitHub merge if its SHA stays empty. A GitLab fast-forward with no merge SHA takes all five reads and four waits (normally eight seconds) before the ancestry check. Ship deletes the source branch; the gate retains it.
note: `merged: false` is reported only when the forge refused the merge request or left the PR unmerged (including scheduled auto-merge). When the request was accepted and the confirmation then failed (reading the PR back, or the GitLab fast-forward ancestry check), the verb fails with the tracker exit code of that failure (usually 5), carries no `merged` or `changed` data, closes no item, and `error.message` starts `merge of PR <n> [at <sha>] requested but not confirmed`. Check the PR on the forge before merging again; the merge request itself is never retried.
note: on GitHub the merge-approval gate reads the PR files API and counts both names of a rename (#4383). A PR whose list reaches the API's 3000-file cap fails closed as a tracker error (exit 5), since part of a PR must not be judged.
note: an unproven item was old exit 5 and is now 4, the table's "proof is missing".
note: in umbrella issue mode the verb acts on scope S (`--repo`, else the sub-repo the working directory is in; the umbrella root without `--repo` is exit 2), and an `--items` reference that belongs to another sub-repo is exit 2 (`usage`); the shim maps the old message to 5.

### rota ship strategy
rota ship strategy
repo: scoped
data: {"strategy": "direct"|"pr"|"unset", "forge": string, "reason": string}; failure data on exit 3: {"strategy": "", "forge": string, "changed": false}
exit: 2 when an argument is given; 3 when issues live on a tracker (`issues.source` is not `file`) but the forge is local, so no PR can close them (set `forge.provider` or an origin remote); 70 when `issues.source` or `forge.provider` holds an invalid value
note: how a finished branch lands. `/rota-ship` and `/rota-work` read it instead of `work.mergeStrategy` alone. Issues on a tracker give `pr`; a local forge (`forge.provider: local`, or `auto` with no origin remote) gives `direct` whatever `work.mergeStrategy` says; otherwise `work.mergeStrategy`, or `unset` when it is not set.
note: an origin that names no known forge leaves `forge` as `unknown` and the configured strategy stands.

### rota ship undo
rota ship undo [--cycle <hash>] [--allow-post-merge] [--apply]
repo: scoped
data: {"applied": bool, "cycle": string, "subject": string, "base": string, "items": []string, "restoredTo"?: string, "restored"?: []string, "changed": bool}
exit: 3 when there is no cycle to undo; 4 when not on the base branch, the tree has an uncommitted change outside rota's own backlog files (`blockedBy: "dirty tree"`, the paths in the message; an untracked linked worktree is not one, see `rota git guard clean`), the `--cycle` commit is not a merge, is not on the first-parent history of the base or has a subject not starting `merge: `, the base holds no `merge: ` merge and HEAD is not a merge or is a foreign one, there are commits after the cycle merge without --allow-post-merge, or the merge is PR-mode with a remote ref; 5 when a kept backlog file cannot be read before the reset, or when writing one back or restoring an item fails after it (then `error.message` says the reset already happened, since exit 5 carries no failure data)
old: hv-undo [--cycle <hash>] [--force] [--allow-post-merge]  (`--apply` is the old `--force`)
shim: without --apply, `applied: false`: the `Undo plan for last cycle:` block gives `cycle`, `subject`, `base` and `items`. With --apply, `applied: true`, `restoredTo` and `restored` come from `Undone cycle <sha7>. Reset <base> to <sha7>. Restored: <ids|none>.` `changed` is true only when applied. Old exit 1 is split by message (no cycle becomes 3, the rest become 4); old exit 2 (dirty tree, not a merge, bad HEAD shape) becomes 4; old exit 1 for invalid args becomes 2.
note: text mode prints the plan block or the final `Undone cycle` line.
note: on the file backend an uncommitted change in rota's own backlog files (`backlog.OwnsPath`, listed under `rota work start`) does not refuse. `ship finish` and `item complete` write those files and commit nothing. When one is dirty, or the cycle's own commits brought an item that the commit before the merge does not have (a capture committed on the cycle branch), every backlog file that is dirty or differs from the commit before the merge keeps its working content over the reset (the plan block names them on a `Backlog:` line), and the items reopen in that content, uncommitted. Otherwise the backlog files are reset like the rest of the tree, and an item captured in a later commit that --allow-post-merge discards goes with that commit.
note: `items` holds each item whose done line names one of the cycle's own commits or the merge. It also holds an item that those commits name (the rule of `ship finish`) when a rebase replaced the commit in its done line: the clone still has that commit, and one of the cycle's commits has its author, author date and subject. An item that these commits only name stays closed, and so does one whose commit was squashed or reworded after the close. When the backlog survives the reset (it is kept as above, git does not track it, or it is at an umbrella root, outside the sub-repo that is reset), it also holds the items of later cycles that --allow-post-merge discards.

### rota release version
rota release version [--level patch|minor|major | --to <X.Y.Z>]
repo: scoped
data: {"file": string, "version": string, "kind": string, "next"?: string}
exit: 3 when no version file is found or it cannot be parsed; 1 when --to is not greater than the current version
old: hv-release-detect-version  |  hv-release-bump-version --dry-run <file> <kind> <level|X.Y.Z>
shim: `file`, `version` and `kind` come from the old JSON. With --level or --to, the shim calls `hv-release-bump-version --dry-run <file> <kind> <bump>` and sets `next` to its stdout. Old exit 1 is split by message (`not found`, `parse` become 3; `must be greater` becomes 1; bad level becomes 2).
note: `kind` is one of `plugin-json`, `package-json`, `pyproject`, `cargo`, `plain`. `release.versionFile` overrides auto-detection; its file name must be a known manifest name (a bare `VERSION` is plain), else detect exits 3. The key is read from the project's config, in an umbrella the umbrella root's. A configured file is relative to the project root, or to the top of the sub-repo being released, whatever directory the verb runs in, and `file` is that path; a sub-repo without it is exit 3. Without the key, detection looks only in the working directory (or the `--repo` checkout), so a monorepo package is released from its own directory, and `file` is relative to that directory.
note: `--level` and `--to` compute `next` read-only, because the release skill needs the new version before it writes anything.

### rota release bump
rota release bump (--level patch|minor|major | --to <X.Y.Z>) [--file <path>] [--kind <kind>]
repo: scoped
data: {"file": string, "kind": string, "from": string, "to": string, "changed": bool}
exit: 2 when neither or both of --level and --to are given, or --to is not bare X.Y.Z; 3 when the version file is missing or cannot be parsed; 4 when --to is not greater than the current version (a mutating verb declines, rule 7)
old: hv-release-bump-version <file> <kind> <level|X.Y.Z>
shim: `--file` and `--kind` default to the `hv-release-detect-version` result (`kind` from the basename for an explicit `--file`, which is relative to the working directory or the `--repo` checkout; unknown basename without --kind exits 2). `from` is read before the call; `to` is the stdout version. `changed` is true on success. Old exit 1 is split by message as in `rota release version`, except that `must be greater` becomes 4 here.
note: the old third positional (`patch|minor|major|X.Y.Z`) becomes `--level` or `--to`, so a version and a level keyword cannot be confused; the file and kind positionals become optional flags.

### rota release host
rota release host
repo: scoped
data: {"host": string}
exit: 4 when the origin names no forge and `forge.provider` names none (`blockedBy: forge`)
old: hv-release-detect-host
shim: `host` is the stdout line: `github`, `github-enterprise`, `gitlab`, `gitlab-self-hosted` or `none`.
note: the forge is the forge rule's, as an actor. The canonical host (`github.com`, `gitlab.com`) splits `github` from `github-enterprise` and `gitlab` from `gitlab-self-hosted`; the local forge is `none`.

### rota release notes
rota release notes --from commits [--since <ref>]
rota release notes --from issues <MNN> [--since <ref>]
repo: scoped
data: {"from": string, "markdown": string, "empty": bool}; commits also: {"unbucketed": bool, "other": number, "total": number}
exit: 2 when --from is missing or not `commits`/`issues`, when `<MNN>` is missing with `--from issues` or given with `--from commits`, or at an umbrella root without --repo (issues); 3 when the milestone is unknown, or `--since` is not a resolvable ref; backend (`--from issues` is issue-only); 5 when git fails; tracker
old: hv-release-changelog-from-commits <ref>..HEAD  |  hv-release-notes-from-issues <MNN> [--since <ref>] [--repo <repo>]
shim: `--from commits`: `<ref>..HEAD` is the old range (or `HEAD` without --since). Section headings `## X` are rewritten to `### X`; `empty` is true when stdout was empty (the `(no commits in range)` note goes to stderr). `--from issues`: stdout is used as is. The old backend rc mapping applies.
note: headings are normalised to `###` for both sources, because the notes go under the `## v<version>` changelog heading; the old commits helper used `##` (including `### Stats`) and the issues helper `###`. Sections are `New`, `Fixed`, `Changed`, `Other` for issues, plus `Breaking`, `Performance`, `Documentation` and `Stats` for commits. Text mode prints the markdown verbatim.
note: `--since <ref>` replaces the commits helper's positional range and means `<ref>..HEAD` for both sources, so arbitrary ranges are gone and no `--since` means all history for commits.
note: for commits, `unbucketed` is true only when more than half of `total` commits land in `Other`. `other` counts commits in that bucket once, including those also listed under `Breaking`; `total` includes skipped `test:` commits but excludes malformed log records. When true, a stderr warning explains that bucketing needs conventional-commit prefixes and names `--from issues <MNN>` as an alternative; the warning also enters the JSON envelope. The draft Markdown stays unchanged.

### rota release changelog
rota release changelog <X.Y.Z> --body-file <path|-> [--path <file>]
repo: scoped
data: {"path": string, "version": string, "changed": bool}
exit: 2 when the version is not bare X.Y.Z or --body-file is missing; 3 when the notes file is missing; 4 when the changelog already has a section for this version
old: hv-release-update-changelog <X.Y.Z> <notes-file> [--path <file>]
shim: `--body-file -` is spooled to a temp file. `path` is the stdout line, `changed` is true on exit 0. Old exit 1 is split by message (section exists becomes 4, bad version becomes 2, notes missing becomes 3).
note: `--path` defaults to `CHANGELOG.md`; the release skill passes `--path` directly when the user requests another changelog. The inserted heading copies the text between the version and the ISO date (`YYYY-MM-DD`) from the newest (first) existing `## v<version>` entry, for example `, ` or ` — `. If the file is empty or that newest entry has no recognisable version and date, the default is `## v<X.Y.Z> — <date>`. Older headings are left unchanged.

### rota release pending
rota release pending
repo: scoped
data: {"lastTag": string, "commits": number, "days": number, "thresholdCommits": number, "thresholdDays": number, "shouldNudge": bool, "reason": string, "message": string}
exit: 5 when git fails
old: hv-release-pending
shim: the old single-line JSON is passed through as `data`. `lastTag` is `""` and `reason` is `no-tag` when the repo has no tag. Old exit 1 becomes 5.
note: thresholds come from `release.nudgeAfterCommits` (10) and `release.nudgeAfterDays` (14). `commits` counts non-merge commits since `lastTag`, matching `release notes --from commits --since <lastTag>`. The post-ship release nudge uses the same count.

### rota release milestone-check
rota release milestone-check <MNN>
repo: scoped
data: {"clear": bool, "blocked": [{"number": number, "title": string, "label": string}], "stillOpen": [{"number": number, "title": string}], "check": {"faults": number, "uncovered": number, "uncoveredIds": [string], "ok": bool} | null}
exit: 1 when any issue is blocked (`clear: false`; open issues alone still exit 0); 2 at an umbrella root without --repo; 3 when the milestone is unknown; backend (issue-only); tracker
old: hv-release-milestone-check <MNN> [--repo <repo>]
shim: `blocked` and `stillOpen` come from the `blocked: #<n> <title> [<label>]` and `warning: #<n> <title> (still open)` lines, lowest number first. Old exit 6 becomes 1; otherwise the old backend rc mapping applies.
note: the data list of open issues is `stillOpen`, not `warnings`, so it cannot be confused with the envelope's `warnings`.
note: the last text line is `check:`, informational only and never a cause of exit 1: `check: clean`, or `check: <n> fault(s), <m> uncovered`. `faults` counts the structural findings of `rota milestone check <MNN>` on the open items, across all sub-repos in an umbrella (missing `## Change`, unknown criterion, REMOVED without Reason or Migration, bad Touches, unlisted capability). `uncovered` counts the criteria no feature serves, over open and closed features (closed as not planned excepted), across all sub-repos in an umbrella, and with no three-feature minimum, so it can differ from `milestone check`. `uncoveredIds` names those criteria, `ok` is both zero. When the milestone body or its items cannot be read the line is `check: unavailable` and `check` is `null`.

### rota release close-milestone
rota release close-milestone <MNN> --release <X.Y.Z>
repo: scoped
data: {"milestone": string, "release": string, "tag": string, "issues": number, "changed": bool}
exit: 2 when --release is missing or not bare X.Y.Z, or at an umbrella root without --repo; 3 when the milestone is unknown; backend (issue-only); tracker
old: hv-release-close-milestone <MNN> v<X.Y.Z> [--repo <repo>]
shim: prefixes `v` to `--release` for the old tag argument. `milestone`, `tag` and `issues` come from `closed-out <MNN> <tag>: <k> issues`; `changed` is true when k is greater than 0. The old backend rc mapping applies.
note: re-running is a no-op success. `changed` is true only if an issue was newly labelled, commented or closed, so a re-run reports `changed: false`. `release` is the bare X.Y.Z; `tag` is the tag name, `v` plus the release.
note: the flag is `--release` because it names what the flag holds: the release being closed out, whose tag is `v` plus it. Per the conventions `--version` is only a global alias before the first command word, so a verb flag `--version` would not clash; it would read as the plugin version.
