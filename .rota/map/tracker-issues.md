---
subsystem: tracker-issues
summary: forge and issue-tracker adapters (gh, glab, Jira, Linear, Itsaplan), upstream-issue verbs, label registry, comment markers and note chunking, item-body grammar, tracker connections, bug-report log
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose
The one place rota talks to a tracker or forge. `tracker` normalizes issues and PRs over the forge CLIs and REST APIs and is the only place the forge CLI runs; `issues` labels and closes upstream issues and filters the cross-reference index to issues that are still open; `labels` names every label rota sets; `marker` writes and parses the hidden `<!-- rota:... -->` comment lines, splits long notes into numbered marker comments (`Parts`, note.go) and trims a body to what people see (`Visible`); `itembody` owns the headings an item body carries; `connections` is the machine-wide registry of tracker connections and their secrets; `bugreport` is the local log of rota's own mistakes.
Depends on: tracker -> cfgdir, config, connections, fsio, git, labels, land/forgeconfirm (gate-landing), marker, proc, pystr, remoteurl, stamp, strutil; issues -> tracker, git, marker, pystr; connections -> cfgdir, fsio, jsonx, proc; bugreport -> fsio, remoteurl, rotatree, stamp, strutil. Leaves: labels (strutil only), itembody (bulletfmt, mdfence), marker (pystr, stamp, strutil). Used by backlog-items, review-verdicts, round-orchestration, workers, cli-dispatch and others.

## Entry points
- internal/tracker/tracker.go:375 — `IssueTracker` interface; `Forge` at :451, `Adapter` at :534
- internal/tracker/tracker.go:642 — `New`; `NewForge` :665, `NewIssueTracker` :680, `NewIssueTrackerFromConfig` :716
- internal/tracker/cli.go:291 — `CLI.Run`, the single place the forge CLI executes; `ResolveProvider` at :162
- internal/issues/issues.go:63 — `Forge` (the port `issues` calls); `NewEnv` :49, `Label` :118, `Close` :143, `StillOpen` :191
- internal/marker/marker.go:24 — `Line`; `ParseNote` :142, `ParseComment` :160; `Parts` internal/marker/note.go:49 (note splitting), `Visible` internal/marker/visible.go:21
- internal/labels/registry.go:152 — `Resolve`; `Diff` at internal/labels/diff.go:27
- internal/connections/connections.go:144 — `Add`; `Load` :109; secrets: `Secrets.Resolve` internal/connections/secrets.go:121
- internal/bugreport/bugreport.go:69 — `Add`; `Draft` at :443

## Key files / dirs
- internal/tracker/ — tracker.go (types, interfaces, factory), scope.go (`issueComment`: pick one comment by issue and tracker), cli.go, cli_base.go (the `base` both gh/glab adapters embed: milestone lookup, `prFiles` paging), github.go, gitlab.go, jira.go, linear.go, itsaplan*.go (itsaplan.go, itsaplan_round.go, itsaplan_write.go), rest.go, adf.go (Jira ADF), claims.go, claim_markers.go (`ClaimReader`, `OwnHolder`), closing.go (`ClosedKeys`, `CloseStep`), finding.go (`FindingSinceClaim`), warm.go (`Concurrently`, `WarmComments`: fill the ReadCache, 4 reads at once), prurl.go (`PRNumbersIn`), comment_state.go, connect.go, merge_close.go, key.go, labels.go, issuesource.go (`issueUse`: how an `issues.source` is resolved per caller), shared.go (`uniq`), workflow.go (`firstWorkflowState`, `closeInOrder`: comment and label before state so a refused step leaves the issue open), readcache.go, release.go, report.go, noissues.go, no_milestones.go, assumed.go, classify.go (failure cause and `Kind` rules table), kinds.go (own-tracker kinds and `connect add` flags), fieldsblock.go, trust.go (optional trust capabilities: authorship, push rights, current user), testseam_rotatest.go; test fakes in itsaplantest/, jiratest/, lineartest/; fixtures in testdata/
- internal/issues/ — issues.go (label, close, open-only filter; `Env.tracker` returns the `tracker.IssueActor` beside the forge)
- internal/labels/ — registry.go, diff.go, refpage.go; genref/ is a command rendering the label reference
- internal/marker/ — marker.go (all marker kinds, writers and parsers, including the `followup` frame: `FollowupHeader`, `FindFollowupFrame`), claimid.go (`ClaimID`, `ParseClaimID`: the only builder and reader of `<agent>@<round>`), claims.go (`FoldClaims(comments, ClaimFoldOptions)`: claim comments to a `ClaimState`; `PresenceHolds` and `OmitZeroTimes` carry storage differences), note.go (note splitting), visible.go
- internal/itembody/ — itembody.go (section and entry grammar, `AppendDependsOn`; `Acceptance` is the one locator of that section, `Lines` the one line walk, fenced lines skipped), template.go (per-kind), change.go, tryit.go
- internal/connections/ — connections.go (`connections.json`), secrets.go, keychain.go, machine.go, check.go
- internal/bugreport/ — bugreport.go (Record, redaction, Draft)

## Stack
Go, stdlib only. gh/glab through `tracker.CLI`; Jira, Linear and Itsaplan through HTTP (`rest.go`). Secrets: OS keychain, else a 0600 file in the config dir; `ROTA_<NAME>_TOKEN` overrides both.

## Conventions specific here
- Invariants: adapters hold only small per-adapter facts, each read once and retried on the next call after a failure, never issue lists: GitLab the username `AssignSelf` needs; Jira `myself` and the issue type; Linear the viewer, team id and workflow states, label ids and issue ids; Itsaplan the key's user id, the project metadata (columns, labels, custom fields, assignees, permissions; labels are reread once when a name or id is unknown) and issue ids. The opt-in `ReadCache` (never persisted, cleared by a write) is the only holder of read results; GitHub keeps its issue rows and open lists in a layer of that cache. List calls page until a short page, so results are never silently truncated; each CLI attempt has its own timeout.
- Invariants: a merge is confirmed by `forgeconfirm.Await` with uncached reads (`freshJSON`); without a merge commit GitLab checks `<git.remote>/<target>` (`Settings.Remote`).
- Invariants: code that asks which issues a PR closes uses `ClosedKeys` (key trackers read branch and title, own project prefix only), not `Forge.ClosedNumbers`. Rota's close comments carry the `done` marker line.
- Invariants: every forge call in `issues` goes through `tracker.Adapter`; with `issues.source` jira or linear, label and close go through that tracker.
- Invariants: `marker` is the only writer/parser of `<!-- rota:` lines and still accepts the legacy `<!-- hv:` prefix (#236). Report markers can carry a `harness=` field (`ReportHarness`, `ParseReport` returns it); `Note` carries `Total` beside `Part`. Note chunking moved here from the removed `notechunk` package; the per-comment limit is a parameter. Claim-history times go through `stamp.FormatNano`/`ParseNano` (UTC out; a malformed time skips the line).
- Invariants: `Visible` caps at `VisibleMax` (32000 runes, cut through `strutil.Cut`) so a comment stays under Jira's 32767-character limit.
- Invariants: `BranchPRs`/`BranchPR` (tracker.go:243, :254) are the one answer to which open PR belongs to a branch: the first PR per head branch with `SameRepository` set, so a fork reusing a branch name never counts; every branch-keyed PR reader in cli, round and worker goes through them.
- Invariants: `rest.go` wraps a cancelled context as `interrupted`, a KindInternal error whose `Cause` keeps the context error so the dispatcher answers 130, not 70. `bugreport` redacts inline `name=value` secret arguments (`redactArgs`). `itembody` `promoteSiblings` keeps sibling headings stable when a deeper Acceptance heading is rewritten at level 2.
- Invariants: `labels` has no dependency on config, trackers or harnesses.
- Invariants: the connections file holds no secret; a project only names a connection (`issues.connection`).
- Invariants: the bug log is per-developer and gitignored; nothing leaves the machine except `rota bugreport file`, a manual gate.
- Invariants: `itembody` reader and writer share one grammar, pinned by a round-trip test.
- Builds with `-tags rotatest` take the retry pause from `ROTA_ISSUES_RETRY_WAIT_SECONDS` (tracker/testseam_rotatest.go).

## Test commands
- go test ./internal/tracker/... ./internal/issues/... ./internal/labels/... ./internal/marker/... ./internal/itembody/... ./internal/connections/... ./internal/bugreport/...
- SECTION_LIST=test/sections/54_tracker_call.sh bash test/runner.sh (also 34_issues, 56_fake_tracker, 57_tracker_adapters, 58_item_notes, 59_item_claim, 145_fake_tracker_failure)

## Concerns
- GitHub issue edits go through REST via `gh api` (`GitHub.Edit` github.go:396, which reads the issue back), as do milestones and PR reads (`issueREST` :474).
- tracker is ~9.9k non-test lines in 38 files (65 test files); github.go, jira.go and linear.go each run about 1000 to 1140 lines (gitlab.go 705).
- `assumedForge` (assumed.go:13, built by `NewIssueTracker` for a forge source whose origin names no forge, `AssumedNote` :31): reads pass through, every write refuses with `UnknownForgeError` (#3972).
- Label-name matching has one owner: `labelRule` in labels.go (case-folding for GitHub, Linear, Itsaplan; exact for GitLab, Jira) read through `sameLabelName` (:71), `labelKey` (:63) and `hasLabel` (:79), and outside the package through `LabelSource`/`LabelMatcher` (`LabelsFor`, `HasLabel`, `CutPrefix`; every adapter and `IssueActor` return their own, `NoIssues` and unknown sources match exactly; `sourceLabelRule` maps an `issues.source` to its rule; `issues.Label` and backlog items match through it); adapters never compare names themselves (#3971). Changing a forge's rule needs a recorded decision. `IssueEdit.NoCreateLabels` (tracker.go:328) is the inverse of `issues.autoCreateLabel`, so the zero value creates (#3973).
