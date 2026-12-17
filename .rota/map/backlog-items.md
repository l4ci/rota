---
subsystem: backlog-items
summary: backlog item model over file and issue backends, ID counters, plans, designs, spikes, milestones, status.json, debug counter and sessions, work-cycle rules, shared section/artifact helpers, blockedBy vocabulary
touched: 2026-12-17
last_mapped_commit: 1e3bc22b3f2b51a41bedb1adcfe8327a90fae106
---

## Purpose
The item and planning state rota keeps. `backlog` presents items from either backend (file: `.rota/BACKLOG.md` plus archive; issues: the tracker, or an umbrella over sub-repos) as one `Item`, plus claim/state/note workflow, capture, shipped audit and removal. `counter` mints file-mode IDs; `itemid` holds the pure item-ID grammar (B07, #42, F42, PROJ-123), moved out of `backlog`; `plan`, `design`, `spike`, `milestone` own the file-mode (and issue-note) documents; `status` owns `.rota/status.json` and the sub-repo registry; `section` scans `## Topic` sections and writes managed blocks; `artifact` is the glue they share (`FileDocs`); `debugctr` and `debugsession` keep /rota-debug state; `cycle` holds the pure rules of a finished work cycle (sibling-path classification, post-cycle trigger gate); `blockedby` is the refusal vocabulary.
Depends on: tracker-issues (tracker, labels, marker, itembody), review-verdicts (acceptance), plus blockedby, config, counter, itemid, exitcode, frontmatter, fsio, git, jsonx, pystr, repos, rotatree, roundcfg, stamp, strutil (`SortedKeys`, `Cut`). Used by cli-dispatch (work, ship_finish verbs use `cycle`).

## Entry points
- internal/backlog/backend.go:16 — `Backend` interface; `Capabilities` at :75, `Open` at :211
- internal/backlog/workflow.go:14 — `Workflow` interface (Claim, Release, SetState, Status, Note*)
- internal/backlog/model.go:14 — `Item`; backends `File` file.go:21, `Issues` issue.go:66
- internal/itemid/itemid.go:40 — `ParseIssueRef`; `IDPattern` :116, `ValidID` :134, `ItemType` :165, `ResolveItemRef` :55
- internal/plan/plan.go:209 — `Add`; `Store` interface at :29; `Check` at internal/plan/check.go:154
- internal/milestone/store.go:50 — `FileStore.Add`; `Store` at :10; `Check` at internal/milestone/check.go:72
- internal/artifact/docs.go:16 — `FileDocs` (`Update` :59, `Replace` :51); `section.Append` at internal/section/section.go:99
- internal/cycle/gate.go:33 — `Gate`, `Classify` at internal/cycle/siblings.go:29
- internal/debugctr/debugctr.go:35 — `Open`, the fix-attempt counter; sessions: `debugsession.Put` internal/debugsession/session.go:32
- internal/blockedby/blockedby.go:159 — `All`, the closed set of `blockedBy` values

## Key files / dirs
- internal/backlog/ — body_edit.go (`BodyDoc`, `editBody`: the single read-modify-write seam for issue bodies), model.go, types.go, backend.go, capability.go, errors.go, itemid.go (now only `MilestonePattern`, `SlicePattern`, `DetailPath`, `ProofPath`), locator.go, documents.go, report.go, acceptance.go, decision.go, imported.go, file.go/write.go/maintain.go (file side), issue.go/issue_write.go/issuerefs.go (issues side), umbrella.go/umbrella_milestones.go and route.go (sub-repo routing), milestones.go/milestone_store.go/milestone_items.go, capture.go, claims.go/claimlabel.go, ready.go, note_snapshot.go (`noteSnapshot`: lazy per-item note reads for the close gate; proofgate.go is gone), setfield.go (`normalizeSetField`: shared set-field input rules), section_insert.go (`insertIntoSection`: file-writer section edits), completion_preflight.go, release_review.go, drift.go, view.go, shipped.go, rm.go, bullet.go; trackertest/ (fake tracker; `closing.go` holds `GitHubClosedNumbers`, the closing-keyword parser the backlog tests use), testdata/golden
- internal/counter/ — counter.go
- internal/itemid/ — itemid.go (`IssueRef`, `ItemLetters`, `FileIDDigits`, `IDPattern`, `ValidID`, `Atoi`, `ItemType`, `BracketedIDRe`), issueref_test.go; a leaf over `pystr` and `tracker`; imported by backlog, design, plan, landfreeze, migrate, round and cli
- internal/plan/ — plan.go (Store), files.go, notes.go, check.go, size.go, uncertain.go (`FileItems` reads through a `backlog.Backend`), validatedocs.go, units.go, split.go (`ValidTaskID`, `SplitChildID`, `TaskForSplit`, `SplitTask.Delegate`: the task span and delegation text behind `rota plan split`; cli/plan_split.go drives it), testdata/
- internal/design/ — design.go, files.go (`.rota/designs/<ID>.md`), notes.go, testdata/
- internal/spike/ — spike.go (`.rota/spikes/`, `spike/<name>` branches; `Finish` stamps `finished` with `frontmatter.SetField`)
- internal/milestone/ — milestone.go, store.go, text.go (`NormalizeText`, `PrepareText`), items.go, children.go (the `rota:children` list markers come from `marker.Line`), check.go, audit.go, capabilities.go, kind.go, title.go (`Title`/`ParseTitle`: the "<id> — <title>" grammar), decisions.go, shipped.go; testdata/fixture, testdata/golden
- internal/artifact/ — artifact.go (exit-coded Error, `Notes`), note_update.go (`CountedNoteKind`, `TrustedText`, `NoteLockPath`: trusted-part note rewrites), docs.go (`FileDocs`), item_files.go (`ItemFileOwner`, `ItemFiles`: an item's design and plan paths), verbs.go (`DocStore`), artifacttest/
- internal/section/ — section.go (`Find`, `Body`, `Replace`, `Append`, `Topics`, `Wrap`, `UpsertManaged`, `UpsertBlock`), testdata/
- internal/status/ — status.go, repos.go
- internal/cycle/ — gate.go, siblings.go (pure; siblings.go imports artifact)
- internal/debugctr/ — debugctr.go (`.rota/debug/<session>.json`; typed `Session`/`Attempt` readers: `Load`, `BugID`, `PendingAttempt`)
- internal/debugsession/ — session.go (`.rota/debug/*.md`)
- internal/blockedby/ — blockedby.go

## Stack
Go 1.22, stdlib only. Markdown with front matter (`frontmatter`); status and counters as jsonx trees. Issue mode stores plan/design/proof as `NoteGet`/`NotePut` comment notes on the item's issue. Dates through `stamp.Date`/`stamp.ParseDate`.

## Conventions specific here
- Invariants: `Backend.List` returns canonical IDs ("B07" file mode, "12" issue mode); callers enumerate through it and never parse `Backend.Markdown`. Callers branch on `Capabilities` (`IssueIDs`, `ClaimWrites`, `Forge`, `Umbrella`), not backend name. Optional interfaces (`ItemTracker`, `MilestoneStorer`, claim, body and section editors) have no capability flag: callers type-assert the backend; `ItemTrackerFor` (backend.go:96) and `MilestoneStoreOf` are the gates.
- Invariants: patterns port Python regexps with Unicode classes; use `pystr.SpaceClass` and `\p{Nd}`, with hand-written scanners where lookahead is needed.
- Invariants: `counter` sits below backlog and milestone so neither imports the other to mint an ID; `artifact` must not import internal/cli.
- Invariants: plan/design stores are file (`Files`) or notes (`NewNotes`) behind one `Store`, same verbs for both; file docs read-modify-write through `artifact.FileDocs.Update`.
- Invariants: `section.UpsertBlock` writes through `fsio.WriteProjectFile`, so a managed block never lands through a symlink out of the project (`fsio.ErrLinkRefused`).
- Invariants: status.json is a jsonx tree, so unknown keys and key order survive a round trip; `section` stays byte-identical with the old helpers.
- Invariants: label tests on an item or issue use the rule of the tracker that supplied the labels (`tracker.LabelMatcher`): `Item.HasLabel` (model.go:47) through the item's `labelMatcher`, and `tracker.HasLabel(b.Tracker, ...)`/`tracker.LabelsFor(b.Tracker)` elsewhere in `backlog`; claim and closed-issue label helpers (claimlabel.go) take the matcher and never compare names with `==` or `EqualFold`.
- `Issues.heldStateLabels` (issue_write.go:85) is the one read of which state labels an issue carries (Reopen, Status, applyState, release gate). The close-time label set is one rule, `closeDropLabels` (claimlabel.go): `Closing`/Complete apply it as the issue closes, cleanup and drift once it is closed. `ReleaseByHand` also removes an orphaned claim label when the claim record is gone and no other open claim maps to that label.
- Detail and milestone text edits are read-modify-write callbacks: `DetailWriter.UpdateDetail(ref, fn)` (file backend under the file lock; a file item with no detail wraps `ErrNoDetail`), `milestone.Update` / `MilestoneUpdate` on the tracker store (decision logging goes through it); `milestone.TextID` (milestone.go:276) is the one reader of a text's `id:` frontmatter. The tracker has no lock, so an edit between its read and write can still be lost. `backlog.CheckTag` validates a tag before a batch files anything; `Item.ClosedBy` asks the supplying tracker's closing convention. `artifact.FileDocs` types every failed stat/read/remove through `fileError` (only a missing file is NotFound, the rest unavailable).
- Invariants: debugctr keeps the old snake_case keys; session name is the git branch with `/` replaced by `-`.
- Invariants: blockedby strings are declared once, spelling kept as consumers quote them; `TestBlockedByIsClosed` checks them against the contract docs and the source tree.
- `cycle` takes literals and callbacks (`tracked func(string) bool`), reads no state; the cli verbs feed it.

## Test commands
- go test ./internal/backlog/... ./internal/counter/... ./internal/itemid/... ./internal/plan/... ./internal/design/... ./internal/spike/... ./internal/milestone/... ./internal/artifact/... ./internal/section/... ./internal/status/... ./internal/cycle/... ./internal/debugctr/... ./internal/debugsession/... ./internal/blockedby/...
- SECTION_LIST=test/sections/06_backlog.sh bash test/runner.sh (also 55_backend, 61_milestones, 41_plan_validate_docs, 125_plan_check, 151_milestone_check, 36_debug_iron_law, 80_iron_law, 154_debug_session, 01_status)

## Concerns
- backlog is ~9.8k non-test lines in 41 files (58 test files), still the largest package in this map; file, issue and umbrella backends live side by side in it.
- `Umbrella` hands its notice sink and clock to every sub-repo `Issues` (umbrella.go `sub`).
- Note trust: `NoteTrust`/`NoteTrustOf` (internal/backlog/note_trust.go:16, `NoteTrustOf` :23) count proof, acceptance and plan note parts only from the current user or a push-capable author; issue_write.go, acceptance.go, note_snapshot.go and worker/gate_records.go read it; `artifact.TrustedText` applies the same trust to note rewrites.
- backlog imports milestone; plan imports backlog; design and milestone do not (it uses counter and artifact).
