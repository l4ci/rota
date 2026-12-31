---
subsystem: foundations
summary: leaf primitives every other package builds on: atomic files, locks and line stores, git and process execution, JSON, timestamps, path globs, bullet lines, liveness and small string helpers
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose

The lowest layer of `internal/`. Each package is the one place for its job: writing state files atomically under a lock (and appending or rewriting line stores), running git, running any external binary, encoding JSON, formatting timestamps, matching configured paths, formatting a knowledge bullet, deciding whether a pid is alive, ordering release versions, naming host-session env vars, reading a git remote URL, and the Python-compatible string behavior some ports must keep.

Depends on: each other only. `git` imports `proc`; `pidlive` imports `proc`, `fsio` and `jsonx`; `jsonx` imports `strutil`; `fsio` imports `jsonx` and `pystr`; `pystr` imports `stamp`; `strutil` imports `pystr`; `bulletfmt` imports `stamp` and `mdfence`; `bulletedit` imports `bulletfmt`. `stamp`, `shlex`, `proc`, `mdfence`, `pathglob`, `semver`, `hostenv` and `remoteurl` import no rota package. Used by every other subsystem.

## Entry points
- internal/fsio/atomic.go:19 — `WriteFileAtomic`; `WriteJSONAtomic` at writejson.go:15, `UpdateJSON` at writejson.go:50, `Locked` (sidecar advisory lock) at lock.go:43
- internal/fsio/userfile.go:27 — `WriteUserFile` (rewrites a per-user file; a symlink stays and its target is written, mode kept); `WriteProjectFile` at :40 and `CheckProjectFile` at :58 write a project file only when it resolves under the project root and outside its `.git`; every refusal wraps `ErrLinkRefused` (:19)
- internal/fsio/lines.go:15 — `AppendLine` (frames the record with `frameLine`, so a torn last line is not fused to the new one); `ReadLines` at :124 (`Lenient`/`Strict` policy) and `RewriteLines` at :147; `ReadJSON[T]` in readjson.go:54
- internal/git/git.go:51 — `Runner` (`In` at :59 binds ctx and dir into a `Bound`); `Exec` at :64 runs git, `Via` at :70 adapts a `proc.Runner`, `Repo` (git.go:38) wraps a directory
- internal/proc/proc.go:101 — `Run`: the one external-binary runner (`Cmd` at :51, `Runner` at :98); a completed command keeps its exit code and output when descendants hold its pipes past `WaitDelay`
- internal/jsonx/jsonx.go:66 — `Decode` (key order preserved); `Marshal` at :132 matches Python `json.dumps(indent=2)`; `Obj` at :426 and `Strings` at :436 build objects
- internal/stamp/stamp.go:18 — `Format`: UTC, second precision, trailing `Z`; `Parse` at :21; `Date` at :34 and `ParseDate` at :39 for `DateLayout` dates
- internal/pathglob/pathglob.go:56 — `MatchEntry(Flavour, entry, file)`: entry equal to, a directory above, or a glob of the file, read `Recursive` (as `Match`) or `SingleLevel`; `MatchUnder` at :73, `Match` at :88 (`**` as a segment; a trailing `/` reads as `/**`), `MatchLiteral` at :99 (no directory marker; footprint overlap)
- internal/bulletfmt/bulletfmt.go:85 — `Title`: bold title of a `- **Title** — body` bullet; `Render` at :122; `ResolveTitle` at :166 (the one title-lookup rule: index, or `ErrNotFound`/`ErrMultiMatch`)
- internal/bulletfmt/marker.go:16 — `CutMarker(line, markers)` with the marker sets `DashOnly`, `DashStar`, `AnyMarker`; `Count` at :26
- internal/bulletedit/bulletedit.go:92 — `Add` (over an `AddTarget`, :75: a `Target` that also has `Find`); `Replace` at :109, `Remove` at :145, `Hit` at :160, `Resolve` at :171: the one bullet-edit sequence (select, edit, check the title is free) over a store-supplied `Target`, handing back a `Change`; `SelectFragment` and `TitleOrLine` are exported for the stores
- internal/fsio/containment.go:13 — `RelUnderRoot`: lexical containment of a path under a root (no symlink resolution)
- internal/pidlive/pidlive.go:75 — `Alive`: signal 0 succeeds and the process is not a zombie (state read from `/proc/<pid>/stat` first, `ps` as fallback; `Real.Proc` redirects the /proc root for tests)
- internal/shlex/shlex.go:24 — `Split`: Python `shlex.split` POSIX mode; `scanner.go` (`Scanner`: `Word`, `Substitution`, `Backtick`) and `heredoc.go` (`HeredocHeader`, `HeredocBody`) read shell words, `$(...)` and here-documents like bash, used by `internal/hook/guard_parse.go`

## Key files / dirs
- `internal/fsio/` — `atomic.go` (`WriteFileAtomic`), `writejson.go` (`WriteJSONAtomic`, `UpdateJSON`, `ReadJSONStrictBlank`), `lock.go` (`Locked`, sidecar lock), `containment.go` (`RelUnderRoot`), `lines.go`, `jsonl.go` (`AppendJSONL`, `ReadJSONL`, now read through `ReadLines` with `Lenient`; both frame a torn last line), `IsLockSidecar` in `lock.go`; `readjson.go` (`Unreadable`, `UnreadableOwn`), `readtext.go` (`ReadText`, `ReadUserText`: failures but a missing file marked `Unreadable`), `userfile.go` (`WriteUserFile`, `WriteProjectFile`, `CheckProjectFile`, `ErrLinkRefused`; `resolvePath` walks one component at a time, never cleaning `..` first), `temp.go`, `directory.go` (incl. `GlobDir`: literal dir, base-name pattern), `symlink.go`, `home.go` (`ExpandHome`), `doc.go`, `fsiotest/`, `testdata/`
- `internal/git/` — `git.go` (`Repo`, `Runner`/`Bound`, `Via`, `Base`, `CurrentBranch`, `Dirty`, `DirtyPaths`, `StatusPaths`, `CommonDirVia`, `CommitsSince`, `WorktreePath`, `IsBranchName`: rejects options, globs and shorthands such as `@{-1}`), `object.go` (`IsObjectID`: full SHA-1 or SHA-256), `blame.go` (`BlameLineDates`), `diff.go` (`listPaths` is the one `git diff --name-only -z` reader behind `ChangedPaths`, `DiffFiles` and the conflicted-files list; `ChangedPaths`, `ChangedLinesCounted`, `RemoteBase`; `DiffFiles` at :88 lists every path a span touches with `--no-renames`, so both names of a rename, the one path list for approval, freshness and footprints), `worktree.go` (`ParseWorktrees`), `ancestry.go` (`IsAncestorWith`, `AncestryError`)
- `internal/proc/` — `proc.go` (`Cmd`, `Result`, `Run`, `DefaultTimeout`, `NoTimeout`, `WaitDelay`), `duplex.go` (`Duplex`), `detached.go` (`StartDetached`: own session, no wait, output to a 0600 log; a `Cmd`'s context, timeout, stdin and limits do not apply)
- `internal/jsonx/` — `jsonx.go` ordered `Object`, `Decode`, `Marshal`, `MarshalCompact`, `PyFloat`; `testdata/`
- `internal/bulletedit/` — `bulletedit.go` (`Kind`, `Refusal`, `Change`, `Target`, `AddTarget`, `Add`, `Replace`, `Remove`, `Hit`, `Resolve`, `SelectFragment`, `TitleOrLine`), `cases.go` (`HitBullets`, `HitCase`, `AddCases`, `AddCase`: shared cases both stores run; an add reports the stored title case); built on `bulletfmt`; callers: internal/knowledge, internal/extknowledge
- `internal/pathglob/` — `pathglob.go` only (`Clean`, `Match`, `MatchLiteral`, `MatchEntry` with its `Flavour`, `MatchUnder`, `Valid`); callers: knowledge, change, config, overlap, gate, reviewpolicy, roundcfg, round, initproj
- `internal/bulletfmt/` — `bulletfmt.go` (`Title`, `Render`, `Parse`, `Spans`, `FindTitle`, `HasSpanTitle`, `End`, `SplitStamp`, `StampLines`, `SelectFragment`, `ReplaceIn`, `ResolveTitle`), `marker.go` (`CutMarker`, `Count`); callers: bulletedit, knowledge, extknowledge, itembody, cli (belongs with knowledge-and-map by use)
- `internal/mdfence/` — `fence.go` (`Scanner`, `LineStarts`: which Markdown lines sit inside backtick or tilde fences; used by section, itembody, plan, bulletfmt, acceptance, knowledge, skills)
- `internal/pidlive/` — `pidlive.go` (`Source`, `Real` (reads `/proc` before `ps` for state, command, parents and start ticks), `Alive`, `Running`, `StartTicks`, `Tree`, `KillTree`), `marker.go` (pid-stamped marker `Codec` via `JSON`/`Text`, `Stamp`, `Marker`), `listeners.go` (`Listener`, `Real.Listeners`), `ages.go` (`ReadStartClock`, `StartClock.Age`: start ticks to elapsed age without `ps etime`), `pathuse.go`/`procuse.go`/`lsofuse.go` (`ReadPathUses`: the paths live processes of a uid hold, from /proc or `lsof`, fail closed; `reap` consumes `ProcUse`)
- `internal/semver/` — `semver.go` only: the lenient rule never rejects (`CompareLenient`), `Strict` accepts only a three-part core; `Compare`, `Before`; callers: update, release, config
- `internal/hostenv/` — `hostenv.go` (`Prefixes`, `ConfigVars` and `IsolationVars`, `Drop`, `Scrub`: which env vars name a host session or point at the real harness config; `gen/` prints the prefix list to `test/lib/host-env-prefixes`); callers: worker, testiso
- `internal/remoteurl/` — `remoteurl.go` (`Parse`: host, owner, name of a git remote URL); callers: tracker, cli, bugreport
- `internal/stamp/`, `internal/shlex/` (`shlex.go`, `scanner.go` incl. `CollectSubstitutions`, `heredoc.go`), `internal/pystr/` (`tail.go`: `TailText`, the last n `Splitlines` lines read from the end; with `testdata/`), `internal/strutil/` (`SortedKeys`, `FirstLine`, `Clip`, `Cut`, `TailLines`, `ShortSHA`, `StripControls`, `Display`, `HumanBytes`, `SameSHA`, `FirstNonEmpty`, `HasControl`; `escapes.go`: terminal escape helpers `LinkEnd`, `CSIEnd`, `Strip`, `Sanitize`)

## Stack
Go, standard library only (`os/exec`, `syscall`, `encoding/json`).

## Conventions specific here
- Invariants: `internal/git` is the one place git is run, so timeout, context and `ErrNoGit` come with it (`TestNoDirectGitExec` in `internal/git/boundary_test.go` fails on direct git starts under `internal` and `cmd`: `exec.Command("git")`, `LookPath("git")`, a `proc.Cmd` or runner call naming git), and `TestNoRotatreeImport` keeps `git` below `rotatree`; `proc` is the one place any external binary runs (exit-code mapping, call timeout and pipe wait delay live there).
- Atomic writes and the sidecar lock stay compatible with the earlier Python helpers so both can share state files; `jsonx` output must not diff against theirs.
- `AppendLine` appends under the file lock and fsyncs, adding a newline first when the file ends mid-line; `ReadLines` with `Lenient` counts rejected lines as skipped, with `Strict` stops with a `*LineError`.
- `stamp` is the one registry timestamp format; writers call `Format`, readers call `Parse`, which reports a malformed value rather than returning the zero time.
- `pathglob` is the one answer to "does this repo-relative file match this configured path"; callers choose `Match`, `MatchEntry` or `MatchUnder` by what the configured string means.
- `bulletfmt` owns the bullet line shape, the list-marker rule (`CutMarker`), the bullet count and the title lookup; what goes in the stamp and where bullets live stay with each knowledge store.
- `pidlive` is the one rule for "is this pid running"; the host and the orchestrator lease both use it so an unreaped exited holder reads as gone.
- `fsio` also has `LockedCtx`, `AppendLineUnique`, `UpdateJSONStrict`, `UpdateJSONStrictBlank` (a blank file starts from the default), `WriteFileAtomicMode`; errors callers match on: `ErrLockTimeout`, `ErrNotLanded`, `ErrUnreadable`. `Unreadable(err)` (readjson.go:19) is the one way to mark a failed read of a user's file as `ErrUnreadable` (exit 5, "fix or remove it"); `mapqa` and `extknowledge` use it for their sources.
- Symlinks: state rota owns keeps `WriteFileAtomic`; a per-user file (`~/.claude/settings.json`) goes through `WriteUserFile`, a file inside a (possibly cloned) project through `WriteProjectFile`. `ErrLinkRefused` is the user's layout, so `exitmap` maps it to exit 5 with `ErrUnreadable`. Callers that create directories call `CheckProjectFile` first.
- `strutil.Cut(s, limit, keep, suffix)` is the one rune-bounded truncation (`Display` and debugctr summaries use it).
- `pystr` and `shlex` exist because Go's `\s`, `\d`, `\w` are ASCII; ports that must match Python use these.
- Callers adapt `git.Runner` and `proc.Runner` instead of carrying their own exec wrappers; tests inject fakes.

## Test commands
- `go test ./internal/fsio/... ./internal/git/ ./internal/stamp/ ./internal/pidlive/ ./internal/proc/ ./internal/jsonx/ ./internal/shlex/ ./internal/pystr/ ./internal/strutil/ ./internal/pathglob/ ./internal/bulletfmt/ ./internal/bulletedit/ ./internal/mdfence/ ./internal/semver/ ./internal/hostenv/ ./internal/remoteurl/`

## Concerns
- `jsonx.go` and the `fsio` writers (`atomic.go`, `writejson.go`, `lock.go`) byte-compat requirements make small changes affect every state file; the testdata fixtures guard them.
- `fsio.resolvePath` (userfile.go) mirrors kernel path resolution by hand (link loops capped at 40 hops, `..` and `.` after a missing component refused), so re-read it before touching write-through-symlink behavior.
- `pidlive` reads `/proc`, `ps` and `lsof` output (`StartTicks`, `parseProcStat`, `ReadPathUses`), so it is platform-sensitive.
- `bulletfmt.fragmentText` guesses which comment of a wrapped bullet is the stamp (first line or last, by date token); `SelectFragment` and `ReplaceIn` both depend on it.
- `pathglob` is shared by several policy packages, so a change to `Match` semantics moves review, scope-drift, lens and knowledge scoping together.
