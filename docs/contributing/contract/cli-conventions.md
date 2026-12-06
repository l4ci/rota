---
refs:
  - internal/cli
  - internal/exitcode
  - internal/exitmap
  - internal/fsio
---

# `rota` CLI conventions

These rules hold for every `rota` verb. Per-verb flags and `--json` data shapes live in the verb contract (A2, #46) and must fit inside them. The Go code that enforces these rules is `internal/cli`.

## Invocation

```
rota [global flags] <group> [global flags] <verb> [flags and args, in any order] [-- args]
```

The argument rule, exactly:

1. Before the verb is reached (before and between command words), the only tokens allowed are command words and global flags. Anything else that starts with `-` is a usage error (exit 2).
2. After the verb, one parser reads global and verb flags together, mixed freely with positional args: `rota item show --json 12` and `rota item show 12 --json` are the same call. The verb defines its flags. Global flags are added to every verb, and a verb may not reuse a global flag's name.
3. A token is a flag when it starts with `-` and is not `-` alone, which means stdin. `--name` and `-name` are the same flag. Docs and skills always write two dashes, except for the short globals `-C` and `-h`.
4. A flag that takes a value always takes the next token, even one that starts with `-`. `--title --json` sets the title to `--json`, and does not turn on JSON output. `--name=value` is the same as `--name value`.
5. A boolean flag takes no separate token. `--flag` means true, and `--flag=false` is allowed.
6. Giving the same flag twice keeps the last value, unless the verb contract defines that flag as repeatable (a list).
7. `--` ends flag parsing. Every later token is positional, including ones that look like flags.
8. An unknown flag is a usage error (exit 2) naming the flag.

- Any flag that takes a file path also accepts `-`, which means stdin. Bodies always come in this way (`--body-file -`), never as positional text.
- `rota` never prompts and never reads a TTY. A verb that needs a decision fails with usage (exit 2) and names the missing flag. Asking the human is the skill's job. Four things are terminal-only, styled and interactive, and none runs without a terminal: the palette (bare `rota`), `rota setup` (#25), `rota config edit` and the `--ui` views. Plain text with no ANSI codes stays the default output and the machine contract.

Views captured by the palette borrow its host context, so deferred reads remain usable after
the entry command finishes. The host cancels that context when it exits or receives SIGINT or
SIGTERM. A direct `--ui` invocation owns its context until the screen returns, then cancels it.

## Global flags

| Flag | Meaning |
|---|---|
| `--json` | Machine output: one JSON envelope on stdout (below). |
| `-C <dir>`, `--cwd <dir>` | Run as if started in `<dir>`, like `git -C`. Lets an orchestrator act on a worker's worktree without `cd`. |
| `--repo <name>` | Umbrella mode: scope the verb to the named sub-repo registered in `.rota/repos.json`. On a verb without repo scope it is an unknown flag (exit 2). Outside umbrella mode (no registered sub-repos), or with a name that isn't registered, the verb exits 3 (`resolution`). |
| `--ui` | Open the verb's terminal view instead of printing its result. Only verbs that register a view accept it. It is a usage error (exit 2) with `hint: run: rota <verb>`, naming the plain verb, with `--json`, off a terminal, or on a verb without a view. Output never changes because stdout is a terminal: a view opens only when `--ui` is given. A verb that fails with exit 1 but returns data (`doctor` with a failing check) still opens its view and exits 1. On a group, `--ui` runs the group's one named view verb: `rota config --ui` is `rota config show --ui`. `TERM=dumb` is refused like a non-terminal. Views: `doctor`, `worker account list`, `backlog list`, `knowledge stats` and `decisions stats` (a topic list; Enter reads the topic) are read-only; `round status` is live: it opens on registry data, loads the rest in the background (a view may set `UIFirst` so `--ui` skips the verb's own read), refreshes itself without blocking keys, groups issues into Active, PR review, Support queue and Upcoming, shows each held slot's quota burn (`n/a` when unknown) and opens the selected row's issue (`i`) and PR (`p`) links through `Deps.OpenURL`, besides terminal hyperlinks; `projects` can run `projects cleanup` and `projects remove` from the screen; `config show` opens the config screen, which writes through `config set`'s validation (see `rota config edit`). |
| `-h`, `--help` | Help for the group or verb, on stdout, exit 0. |

`rota --version` (before any command word) is an alias for `rota version`. There are no colour, verbosity or quiet flags: plain output carries no ANSI codes, and stdout is already the quiet channel. Only the terminal-only screens listed under Invocation (palette, `rota setup`, `rota config edit`, `--ui` views) are styled.

## Project root

A verb that needs `.rota/` walks up from the working directory (or `--cwd`) to the nearest directory that holds `.rota/`. In umbrella mode that is the umbrella root; `--repo` picks a sub-repo below it but does not move the root. When no `.rota/` is found, the verb exits 3 with the hint `run: rota init`. Only `rota init`, `rota version`, `rota update` and help run without one.

## Output

Without `--json`, stdout carries human text, also on exit 1 and 4 when the verb has an answer to print: plain lines, lists one item per line, no colour, no tables wider than the data needs. Text output is for people and may change between releases. Skills that parse output use `--json`.

With `--json`, stdout carries exactly one JSON document followed by a newline, on success and on failure:

```json
{"ok": true, "data": { … }}
{"ok": true, "data": { … }, "warnings": ["…"]}
{"ok": false, "error": {"code": "resolution", "exit": 3, "message": "item 12 not found", "hint": "…"}}
{"ok": false, "error": {"code": "failed", "exit": 1, "message": "working tree is dirty"}, "data": { … }}
```

- `data` is the verb's result, defined per verb in the contract. A verb with nothing to return sends `{}`. A list verb returns an object (`{"items": […]}`), never a bare array, so fields can be added later.
- A mutating verb reports `"changed": true|false` in `data`. An idempotent no-op is a success (`ok: true`, exit 0, `changed: false`).
- If the arguments themselves don't parse, the usage error comes as an envelope when any token before `--` is exactly `--json`. This is the one place a value token counts, because no parse exists yet.
- `warnings` is present only when non-empty. Each warning also goes to stderr.
- A failure carries `data` beside `error` on exit 1 and exit 4. The narrow exceptions are `round assign` after an unacknowledged dispatch (#1800): exit 5 carries `blockedBy: "dispatch"`, the slot and changed state, since the claim and marks may remain, and `proof record` (#4015): exit 5 carries `saved: false`, the command's `check` and `result` and, for a FAIL, `logPath`, since the command already ran but its row was not saved, and `worker dispatch` refused by an open dialog (#4747): exit 5 carries `blockedBy: "dialog"` and `changed`. `knowledge harvest --mark` with several ids (#4563) is the one exit-3 exception: an unknown id exits 3 after the other ids are marked, so the envelope keeps the batch `data` (`changed`, `marked`, `alreadyHarvested`, `unknown`). On exit 1, `data` is the verb's answer, so a check verb's result never has to travel inside `error.message`. On exit 4, `data` says what blocked the change and what the verb did change anyway. The verb contract defines the failure `data` per verb. Exit 130 carries `data` when the verb had an answer (an interrupted `worker gate` keeps `changed`). Other exits 2, 3, 5, 6, 70 and 71 mean the verb could not produce a result, so they send `error` alone, apart from the exceptions above.
- `error.code` is the name from the exit-code table, `error.exit` is the process exit code, and `hint` is optional.
- Field names are camelCase, matching `config.json` (`mergeStrategy`, `loopStartedAt`). Dates are `YYYY-MM-DD` and timestamps are RFC 3339 in UTC. Item IDs are strings (`"B07"`, or `"12"` in issue mode), so the two backends share one shape.
- Shapes change only additively within a major version. Removing or retyping a field is a breaking change.

## stderr

stderr is always text for people, never JSON, with or without `--json`:

```
rota item show: item 12 not found
hint: run rota backlog list to see open items
rota backlog drift: warning: 3 commits reference closed items
```

The first line is `rota <group> <verb>: <message>`, with `warning:` before the message for warnings. An optional next line starts with `hint:`. On failure the stderr line and `error.message` carry the same text.

## Exit codes

| Exit | `error.code` | Meaning |
|---|---|---|
| 0 | | Success, including idempotent no-ops. |
| 1 | `failed` | The verb ran and the answer is no: a guard or check failed (`dirty tree`, `item not ready`, `release blocked`), or a read-only verb's precondition doesn't hold. |
| 2 | `usage` | Bad invocation: unknown group or verb, unknown or missing flag, malformed argument. |
| 3 | `resolution` | Something named or required could not be resolved: item, milestone, plan key, sub-repo, base branch, or the `.rota/` root itself. The name follows #47. |
| 4 | `refused` | A mutating verb refused to break an invariant it enforces. Only mutating verbs exit 4: the target already exists, the operation would run on the base branch, proof is missing, a manual gate is not cleared. |
| 5 | `unavailable` | An external dependency is missing or failing: `git`, `gh`, `glab`, auth, network, or the tracker. Also a state file that exists but cannot be read or parsed and that rota refuses to overwrite (`fsio.ErrUnreadable`, below), a symlink rota refuses to write through (`fsio.ErrLinkRefused`), and a knowledge, decisions, map, QA or external-knowledge source file that exists but cannot be read (`fsio.Unreadable` marks it, so it is not a rota bug). |
| 6 | `retry` | A transient condition that a later retry can clear: a rate limit, or a lock held past its timeout. |
| 70 | `internal` | A bug in `rota`: unexpected state or an unhandled error. Report it. |
| 71 | `not_implemented` | The verb is in the tree but not ported yet. Only exists until A9. |
| 130 | `interrupted` | SIGINT or SIGTERM cancelled the verb (Ctrl-C, or a harness killing a background command). Not a rota bug: no report hint, nothing recorded in the bug-report log. An interrupted `worker gate` still returns what it already knew (`data.changed`, verdict); an interrupted `worker train` is not 130: it settles its own `cancelled` verdict with exit 1. A `context.Canceled` that no signal caused stays 70, except a tracker error that wraps one: `exitmap` maps it to 130 without checking for a signal (#3159). |

Use 1 when the verb exists to answer a question, and 4 when the verb exists to change something and declines to. A read-only verb never exits 4. When its precondition fails (the branch is the base branch, the requested version is not newer), the answer is no and the exit is 1.

Registered read-only commands delegate refusal demotion to `exitmap.Translate` with `ReadOnly` enabled, retaining the verb's Result. The translator owns the effective classification; supplied errors, including wrapped failures, remain unchanged for ordinary reuse.

Exits 1 and 4 say that the requested outcome did not happen. They do not say that nothing changed. Some verbs change state on the way to a no: `worker gate` can merge and then fail verification, and `ship pr-merge` records `changes-requested` on an unproven item when it refuses, or fails with `merged: true` and the `sha` when the PR merged and a linked item did not close. Such a verb reports `"changed": true` in its failure `data`, plus the fields its contract defines for what changed. Callers read `data.changed` and never infer it from the exit code. A verb that hits a corrupt state file exits 70, unless the contract defines a recovery for it; one that hits a state file it refuses to read as empty (`fsio.ErrUnreadable`) exits 5, since the file is the user's to fix. A config file (project, local or global) that does not parse or is not a JSON object exits 5 the same way, naming the file, with no bug-report hint. A round verb (`round`, `worker`, `doctor`, `orchestrate`, `keepalive`, `layout`, `limit`, bare `rota`) run on a config that still names the old round keys under `work.*` exits 4 with `blockedBy: "config migration"`, read-only verbs included, and the hint `run: rota migrate config --apply`; every other verb warns. Two more stops exit 4 with `blockedBy: "config"` and `changed: false`: any verb but `rota config` and `rota migrate` when the tracked `.rota/config.json` sets `round.role` (a per-machine key; `data.key` names it), and any `rota round` verb on a support machine whose `round.support` is empty, `main` or not a lowercase branch-safe name. The support fence reads `.rota/config.local.json` for `round.role`; when it does not parse or is not a JSON object the verb exits 5 naming the file, with no `blockedBy` (it was exit 4 `blockedBy: "config"` before #2924). On a support machine, a verb whose support-fence class is refused, or that declares none (`Command.Fence` unset, so a new verb fails safe, #2972), exits 4 with `blockedBy: "role"` and `changed: false`; verbs classed in-verb refuse inside the verb.

## Writes

- Every write is atomic: write a unique `<path>.<pid>.<n>.tmp` in the same directory, fsync it, rename it over `<path>`, then fsync the directory. Readers never lock. The two fsyncs keep a crash from leaving an empty or missing file. A directory fsync that fails with EINVAL or ENOTSUP (filesystems without it) is ignored, because the rename has already succeeded.
- A read-modify-write takes an exclusive advisory `flock` on the sibling `<path>.lock`, never on the data file, because the rename swaps the inode. The lock is retried every 50 ms for up to 10 s, then the verb exits 6. The empty `.lock` file stays in place, including when session sweeping, registry migration, legacy-install cleanup or receipt pruning removes the data. Removing a sidecar while another caller holds it would let a newcomer lock a different inode. This matches `hvlib_io.locked`, so `rota` and the old helpers can share a file during the port.
- Read-modify-write (`fsio.UpdateJSON`) and `WriteJSONAtomic`-style writes through it re-read the file after the rename. A file that is missing or differs from what was written is an error (`fsio.ErrNotLanded`), never a success exit.
- `fsio.UpdateJSONStrict` is for a file whose loss is destructive (the worker registry). `fsio.UpdateJSONStrictBlank` also starts from the default for a blank file; `counters.json` and the debug counter session use it. A missing file starts from the default; a file that exists but cannot be read or parsed is an error wrapping `fsio.ErrUnreadable` ("fix or remove it, rota will not overwrite it"), where `UpdateJSON` would start from the default and overwrite it. Such a verb exits 5, per Exit codes.
- `fsio.WriteUserFile` rewrites a per-user file (such as `~/.claude/settings.json`) through a symlink, writing the target and keeping the file's permission bits. `fsio.WriteProjectFile` does the same inside a project, but refuses with `fsio.ErrLinkRefused` (exit 5) a path that resolves outside the project root or inside its `.git`, or a link whose target rota cannot write.
- A marker file (a small JSON file one process owns, such as a lease) is written and removed under the same sidecar lock. A remove deletes the file only when the caller still owns its contents, so a successor's marker is never removed, and a missing file is not an error. A marker whose name only one run ever uses (a per-run temp name or a request id) takes no lock and leaves no `.lock` sidecar.
- Append-only per-developer logs (`*.jsonl`, gitignored) use `fsio.AppendJSONL`: one `O_APPEND` write per line, so concurrent processes interleave whole lines, mode 0600 in a 0700 directory. `fsio.ReadJSONL` skips and counts a torn line instead of failing. `AppendJSONL`, `AppendLine` and `AppendLineUnique` end an unterminated last line before writing, so a torn line does not take the next record with it.
- JSON state files are written the way Python's `json.dumps(data, indent=2)` writes them: two-space indent, key order preserved, `\uXXXX` for non-ASCII, and a trailing newline. A file round-tripped through `rota` produces no diff.
- Disposable body, brief and verification-log files use `fsio.WriteTemp`. Callers pass `TMPDIR` through their `Getenv` seam (empty uses the OS default), receive a closed file and a cleanup function, and keep the file until its consumer returns, including on error. Creation, write or close failures return an error; an incomplete file is removed. A failed verification keeps its log for the caller to report or remove.

## Config

`.rota/config.json` is read with `.rota/config.local.json` deep-merged on top. Nested objects merge by key. A scalar, an array, or a value whose type differs from the base replaces the base value. A missing or unparseable file counts as absent, and so does a local file holding `null`. A local file that isn't an object replaces the whole config. `rota config set` into the local layer warns (on stderr, exit unchanged) when the key is a list that replaces a non-empty list from the global config; `round.accounts` and `review.accounts`, which merge by harness kind, are exempt (#4017). This matches `hvlib_io.load_config`, and Go tests compare the two byte for byte on shared fixtures in `internal/config/testdata/`.

Two inputs behave differently from Python, on purpose:

- `NaN`, `Infinity` and `-Infinity` are not JSON. Python's `json.loads` accepts them, but `rota` treats a file containing them as unparseable, and so absent.
- Invalid UTF-8 makes Python's `load_config` raise `UnicodeDecodeError`, which crashes the helper. `rota` loads the file and replaces each bad byte with U+FFFD.

`internal/config/divergent/` holds both cases. Its test checks that Go keeps its behaviour and that Python still differs, so this list stays accurate.

## Build and packaging

- The Go module is `github.com/l4ci/rota`, at the repo root. Releases are 0.x, so the path has no `/vN` suffix; Go requires one only from v2 on. Code lives in `cmd/rota` and `internal/`, uses only the standard library, and builds with Go 1.22.
- Users get the binary from `install.sh` (a `curl | sh` script that checks the download against `checksums.txt` and fails closed) or from the Homebrew tap `l4ci/tap`. `go install` works but is not advertised. `rota skills install` then puts the skills in place.
- `.goreleaser.yaml` builds linux and darwin, amd64 and arm64, as bare binaries named `rota_<os>_<arch>`, tarballs, and `checksums.txt`. There is no Windows build, because the sidecar lock uses `flock`.
- The binary carries the skills and the `references/` they cite, and `rota skills install` copies them for Claude Code and Codex (F6a, #230; see the verb contract's "F6a: embedded skills"). The plugin and its `bin/rota` launcher are gone, so nothing downloads a binary at run time.
- A release publishes the GitHub release assets before the version bump reaches the branch, so the branch never announces binaries that are not there. The version lives in two places that must agree: the git tag (what goreleaser stamps into the binary through ldflags) and the root `VERSION` file (what `rota release bump` edits); `release.yml` fails a tag that is not `v$(cat VERSION)`. The order (F4, #74): the human pushes the tag (`rota release push --tag-only`); `.github/workflows/release.yml` runs goreleaser on the `v*` tag and attaches the binaries to a **draft** release (`release.draft` in `.goreleaser.yaml`; a draft's assets do not resolve at `/releases/download/`); `rota release publish` fills in the approved notes and un-drafts that release, so there is one release, and refuses until the four `rota_<os>_<arch>` binaries and `checksums.txt` are attached; then `rota release push --branch-only`, which needs that release published, puts the version bump on the branch. Goreleaser's own changelog is off, since the notes come from `/rota-release`. The same goreleaser run pushes a Homebrew formula to `l4ci/homebrew-tap` (over git with a deploy key, `HOMEBREW_TAP_DEPLOY_KEY`; see `.rota/RELEASE.md`).
