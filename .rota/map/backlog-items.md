---
subsystem: backlog-items
summary: backlog item model over file and issue backends, ID counters, plans, designs, spikes, milestones, status.json, debug counter and sessions, work-cycle rules, shared section/artifact helpers, blockedBy vocabulary
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose
The item and planning state rota keeps. `backlog` presents items from either backend (file: `.rota/BACKLOG.md` plus archive; issues: the tracker, or an umbrella over sub-repos) as one `Item`, plus claim/state/note workflow, capture, merge of a linked PR, shipped audit and removal. `counter` mints file-mode IDs; `itemid` holds the pure item-ID grammar (B07, #42, F42, PROJ-123); `plan`, `design`, `spike`, `milestone` own the file-mode (and issue-note) documents; `status` owns `status.json` and the sub-repo registry; `section` scans `## Topic` sections and writes managed blocks; `artifact` is their shared glue (`FileDocs`); `debugctr` and `debugsession` keep /rota-debug state; `cycle` holds the pure rules of a finished work cycle; `blockedby` is the refusal vocabulary.
Depends on: tracker-issues (tracker, labels, marker, itembody), review-verdicts (acceptance), config-and-setup, foundations. Used by cli-dispatch and others.

## Entry points
- internal/backlog/backend.go:16 — `Backend` interface; `Capabilities` at :78, `Open` at :217
- internal/backlog/workflow.go:14 — `Workflow` interface (Claim, Release, SetState, Status, Note*)
- internal/backlog/model.go:14 — `Item`; backends `File` file.go:24, `Issues` issue.go:67
- internal/itemid/itemid.go:40 — `ParseIssueRef`; `IDPattern` :116, `ValidID` :134, `ItemType` :165, `ResolveItemRef` :55
- internal/plan/plan.go:209 — `Add`; `Store` interface at :29; `Check` at internal/plan/check.go:154
- internal/milestone/store.go:55 — `FileStore.Add`; `Store` at :15; `Check` at internal/milestone/check.go:72
- internal/artifact/docs.go:16 — `FileDocs` (`Update` :59, `Replace` :51); `section.Append` at internal/section/section.go:99
- internal/cycle/gate.go:33 — `Gate`; `Classify` at internal/cycle/siblings.go:32
- internal/debugctr/debugctr.go:39 — `Open`, the fix-attempt counter; sessions: `debugsession.Put` internal/debugsession/session.go:32
- internal/blockedby/blockedby.go:160 — `All`, the closed set of `blockedBy` values

## Key files / dirs
- internal/backlog/ — body_edit.go (`BodyDoc`, `editBody`: the single read-modify-write seam for issue bodies), model.go, types.go, backend.go, capability.go, errors.go, itemid.go (now only `MilestonePattern`, `SlicePattern`, `DetailPath`, `ProofPath`), locator.go, documents.go, report.go, acceptance.go, decision.go, imported.go, file.go/write.go/maintain.go (file side), issue.go/issue_write.go/issuerefs.go (issues side), umbrella.go/umbrella_milestones.go and route.go (sub-repo routing), milestones.go/milestone_store.go/milestone_items.go, capture.go, claims.go/claimlabel.go, ready.go, related.go (the `Related:` field grammar: `RelatedIDs`, stored bracketed in file mode), note_snapshot.go (`noteSnapshot`: lazy per-item note reads for the close gate), setfield.go (`normalizeSetField`: shared set-field input rules), section_insert.go (`insertIntoSection`: file-writer section edits), completion_preflight.go, release_review.go (review queue and `MergePRGated`), drift.go, view.go, shipped.go, rm.go, bullet.go; trackertest/ (fake tracker; `closing.go` holds `GitHubClosedNumbers`, the closing-keyword parser the backlog tests use), testdata/golden
- internal/counter/ — counter.go
- internal/itemid/ — itemid.go (`IssueRef`, `ItemLetters`, `FileIDDigits`, `IDPattern`, `ValidID`, `Atoi`, `ItemType`, `BracketedIDRe`), issueref_test.go; a leaf over `pystr` and `tracker`; imported by artifact, backlog, cli, counter, design, landfreeze, migrate, plan, round and worker
- internal/plan/ — plan.go (Store), files.go, notes.go, check.go, size.go, uncertain.go (`Uncertain` reads through a `backlog.Backend`), validatedocs.go, units.go, split.go (`ValidTaskID`, `TaskForSplit`, `SplitTask.Delegate`: the task span and delegation text behind `rota plan split`; cli/plan_split.go drives it), testdata/
- internal/design/ — design.go, files.go (`.rota/designs/<ID>.md`), notes.go, testdata/
- internal/spike/ — spike.go (`.rota/spikes/`, `spike/<name>` branches; `Finish` stamps `finished` with `frontmatter.SetField`)
- internal/milestone/ — milestone.go, store.go, text.go (`NormalizeText`, `PrepareText`), items.go, children.go (the `rota:children` list markers come from `marker.Line`), check.go, audit.go, capabilities.go, kind.go, title.go (`Title`/`ParseTitle`: the "<id> — <title>" grammar), decisions.go, shipped.go; testdata/fixture, testdata/golden
- internal/artifact/ — artifact.go (exit-coded Error, `Notes`), note_update.go (`CountedNoteKind`, `TrustedText`, `NoteLockPath`: trusted-part note rewrites), docs.go (`FileDocs`), item_files.go (`ItemFileOwner`, `ItemFiles`: an item's design and plan paths), verbs.go (`DocStore`), artifacttest/
- internal/section/ — section.go (`Find`, `Body`, `Replace`, `Append`, `Topics`, `Wrap`, `UpsertManaged`, `UpsertBlock`), testdata/
- internal/status/ — status.go, repos.go
- internal/cycle/ — gate.go, siblings.go (pure; imports artifact and backlog: `backlog.OwnsPath` marks the files the backlog writes and never commits)
- internal/debugctr/ — debugctr.go (`.rota/debug/<session>.json`; typed `Session`/`Attempt` readers; an umbrella sub-repo session is `<branch>@<repo>`)
- internal/debugsession/ — session.go (`.rota/debug/*.md`)
- internal/blockedby/ — blockedby.go

## Stack
Go, stdlib only. Markdown with front matter (`frontmatter`); status and counters as jsonx trees. Issue mode stores plan/design/proof as `NoteGet`/`NotePut` comment notes on the item's issue. Dates through `stamp.Date`/`stamp.ParseDate`.

## Conventions specific here
- Invariants: `Backend.List` returns canonical IDs ("B07" file mode, "12" issue mode); callers enumerate through it and never parse `Backend.Markdown`. Callers branch on `Capabilities` (`IssueIDs`, `ClaimWrites`, `Forge`, `Umbrella`), not backend name. Optional interfaces (`ItemTracker`, `MilestoneStorer`, claim, body and section editors, `OwnClaimer`, `ClaimFindingReader`) have no capability flag: callers type-assert the backend; `ItemTrackerFor` (backend.go:99) and `MilestoneStoreOf` are the gates.
- Invariants: PRs come from `Issues.prForge`: the tracker when it has PRs (GitHub, GitLab), else `NewForge`; a merge does not close an item of a non-forge tracker (`MergeResult.ToClose`).
- Invariants: `plan`, `design` and note locks spell an item as `backlog.CanonicalRef` (`web:7` allowed); umbrella note locks resolve the ID first (`artifact.NoteLocks`).
- Invariants: on the file backend every reader of BACKLOG.md goes through `DropClosed` (documents.go): a done line closes the open bullet with the same ID and title.
- Invariants: patterns port Python regexps with Unicode classes; use `pystr.SpaceClass` and `\p{Nd}`, with hand-written scanners where lookahead is needed.
- Invariants: `counter` sits below backlog and milestone so neither imports the other to mint an ID; `artifact` must not import internal/cli.
- Invariants: plan/design stores are file (`Files`) or notes (`NewNotes`) behind one `Store`, same verbs for both; file docs read-modify-write through `artifact.FileDocs.Update`.
- Invariants: `section.UpsertBlock` writes through `fsio.WriteProjectFile`, so a managed block never lands through a symlink out of the project (`fsio.ErrLinkRefused`).
- Invariants: status.json is a jsonx tree, so unknown keys and key order survive a round trip; `section` stays byte-identical with the old helpers.
- Invariants: label tests on an item or issue use the rule of the tracker that supplied the labels (`tracker.LabelMatcher`): `Item.HasLabel` (model.go:47) through the item's `labelMatcher`, and `tracker.HasLabel(b.Tracker, ...)`/`tracker.LabelsFor(b.Tracker)` elsewhere in `backlog`; claim and closed-issue label helpers (claimlabel.go) take the matcher and never compare names with `==` or `EqualFold`.
- `Issues.heldStateLabels` (issue_write.go:84) is the one read of which state labels an issue carries (Reopen, Status, applyState, release gate). The close-time label set is one rule, `closeDropLabels` (claimlabel.go): `Closing`/Complete apply it as the issue closes, cleanup and drift once it is closed. `ReleaseByHand` also removes an orphaned claim label when the claim record is gone and no other open claim maps to that label.
- Detail and milestone text edits are read-modify-write callbacks: `DetailWriter.UpdateDetail(ref, fn)` (file backend under the file lock; a file item with no detail wraps `ErrNoDetail`), `milestone.Update` / `MilestoneUpdate` on the tracker store (decision logging goes through it); `milestone.TextID` (milestone.go:276) is the one reader of a text's `id:` frontmatter. The tracker has no lock, so an edit between its read and write can still be lost. `backlog.CheckTag` validates a tag before a batch files anything; `Item.ClosedBy` asks the supplying tracker's closing convention. `artifact.FileDocs` types every failed stat/read/remove through `fileError` (only a missing file is NotFound, the rest unavailable).
- Invariants: debugctr keeps the old snake_case keys; session name is the git branch with `/` replaced by `-`.
- Invariants: files every worktree shares resolve through `rotatree.MainRoot` (file-mode proof, `ProofPath`); status.json and handoffs through `rotatree.StateRoot`.
- Invariants: blockedby strings are declared once, spelling kept as consumers quote them; `TestBlockedByIsClosed` checks them against the contract docs and the source tree.
- `cycle` takes literals and callbacks (`tracked func(string) bool`), reads no state; the cli verbs feed it.

## Test commands
- go test ./internal/backlog/... ./internal/counter/... ./internal/itemid/... ./internal/plan/... ./internal/design/... ./internal/spike/... ./internal/milestone/... ./internal/artifact/... ./internal/section/... ./internal/status/... ./internal/cycle/... ./internal/debugctr/... ./internal/debugsession/... ./internal/blockedby/...
- SECTION_LIST=test/sections/06_backlog.sh bash test/runner.sh (also 55_backend, 61_milestones, 41_plan_validate_docs, 125_plan_check, 151_milestone_check, 36_debug_iron_law, 80_iron_law, 154_debug_session, 01_status)

## Concerns
- backlog is ~10.4k non-test lines in 42 files (60 test files), still the largest package in this map; file, issue and umbrella backends live side by side in it.
- `Umbrella` hands its notice sink and clock to every sub-repo `Issues` (umbrella.go `sub`).
- Note trust: `NoteTrust` (internal/backlog/note_trust.go:16; `NoteTrustOf` :23) counts note parts and `TrustedComments` only from the current user or a push-capable author. `selectNote` (note_snapshot.go) is the one view for reads, rewrites and the gate; `NotePut` on a counted note rewrites only the current user's parts and deletes the other trusted ones.
- backlog imports milestone; plan, design and cycle import backlog, so backlog must not import them.
