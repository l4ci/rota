---
subsystem: review-verdicts
summary: typed verdict store and routing, review-depth and change-tier policy, proof rows, acceptance-criteria grammar, test and flake ledgers, the test-audit report, failing-test-name parsing, golden records, Go test-path rules
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose
The evidence side of shipping. `verdict` records review, qa, ship and debug verdicts through a verb (no report-last-line parsing) and routes verdict to next step; `change` puts a branch's diff in a tier and `reviewpolicy` resolves the review depth and lens hits from `config.ReviewPolicy` and the text around the diff, so the gate and review do only the work a change needs; `proof` keeps verification rows on items; `acceptance` parses `## Acceptance` criteria (AC-n ids), marks and coverage; `testledger` is the sanctioned exclusion list of known-red tests; `flakeledger` logs retry recoveries; `suiteaudit` backs `rota test-audit` (recorded test costs, checkpoint, test placement inventory); `gotestout` reads failing test names out of `go test` output; `golden` pins Go output to approved records; `gopath` says which Go paths are test files.
Depends on: backlog-items (`followup` imports backlog; `proof` imports artifact and section), tracker-issues (`verdict` imports marker and tracker; `reviewpolicy`, `acceptance` and `followup` import itembody), gate-landing (gate, via suiteaudit), round-orchestration (ledger, via suiteaudit), plus acceptance, config, exitcode, fsio, git, gopath, gotestout, jsonx, marker (followup), mdfence, pathglob, pystr, rotatree, rowcodec (proof, acceptance), shlex, stamp, strutil. Used by gate-landing (ship reads proof; landing imports flakeledger and testledger), backlog-items (acceptance), cli, worker (changetier, reviewdepth, gate, test retries), round, roundtick, ledger.

## Entry points
- internal/verdict/verdict.go:249 — `ParseBody`, parses a recorded verdict body
- internal/verdict/verdict.go:602 — `AddBranch` (`appendCapped` :542 keeps the newest record per kind/harness, and any held one, past the 20-record cap); `AddItem` at :613 (item verdicts, failed-fix counts)
- internal/verdict/hold.go:11 — `Held`, the explicit landing hold; `ReleaseHold` :28; `AddCombinedBranch` internal/verdict/joint.go:21 (one spec+quality review)
- internal/verdict/route.go:77 — `Route`, verdict to next step; `ProducerNext` :39, `DebugNext` :50
- internal/verdict/missing.go:95 — `CoverageAt`: what a head's recorded reviews leave missing for a `Need`; `missingReviews` :29 is the one owner of the missing-review-verdicts rule by review depth, `CoveredDepth` :41
- internal/change/classify.go:88 — `Classify`, a diff to a `Tier`; `Policy` at :51
- internal/reviewpolicy/reviewpolicy.go:74 — `Decide`, review depth; `MatchLenses` at :216
- internal/proof/proof.go:65 — `Add`; `Proves` at :198, `Mark` at :206
- internal/acceptance/acceptance.go:99 — `Parse`; `Coverage` at :252
- internal/suiteaudit/inventory.go:67 — `Inventory`: test placement report; `ReadTelemetry` report.go:82 (recorded test costs); CLI internal/cli/testaudit.go:20 `rota test-audit`
- internal/testledger/ledger.go:140 — `Ledger.Excuses`; `Load` at :63 (an entry that names a subtest is refused as malformed); it reads failing test names through `flakeledger.AssertionFailures` (internal/flakeledger/retry.go:44: Go and JS names, a known infrastructure failure covers nothing; Go subtests are covered by their parent's entry, JS names match exactly), which uses `gotestout.FailingTests` (internal/gotestout/gotestout.go:38) and `JSFailures` :79

## Key files / dirs
- internal/verdict/ — verdict.go (kinds, verdicts, Finding, Body, Record, Store), route.go, missing.go, lookup.go (`ParseReport`, `RecoverPR`: verdicts read back from PR report notes; the latest edit or post wins), hold.go, joint.go, head.go (`BindHead`, `ResolveHead`), review_sets.go (reviews at a head; `latestCross` keeps each harness's newest cross record), followup.go (the `FollowUpTitlePrefix` and floors; in verdict.go, `combine` pairs a review-spec with a review-quality at the same sha in either recording order), reask.go (`NoteMalformed` counts per error message, so only the same rejection repeated counts as a loop), check.go (`Check.Block`: the blocked error flags stale through `AtHead`, so a full sha and its short head match by prefix), item_identity.go, report.go (`RenderReport`, the text lookup.go reads back; a PASS report omits empty sections; a review-cross report carries its reviewer harness in the marker via `markerHarness`, so each harness keeps its own comment at a head)
- internal/change/ — classify.go (`Tier`, `Higher`, `Policy`, `Input`, `Result`); a leaf over `pathglob` (trailing-slash globs match as recursive directories)
- internal/reviewpolicy/ — reviewpolicy.go (`Input`, `Decision`, `Decide`, `MatchLenses`); config owns the settings, itembody the body grammar
- internal/proof/ — proof.go (Row, Store; row text through `rowcodec`, shared with acceptance marks), files.go (sidecar), notes.go (issue-mode `proof` note; locked update and trusted read go through `artifact.UpdateNote` and `artifact.TrustedText`), command.go (`{files}` expansion; `sameCheck`: checks match by words however quoted, a line with shell syntax only itself), testdata/
- internal/acceptance/ — acceptance.go (pure grammar, no I/O; the section is `itembody.Acceptance`; mark rows through `rowcodec`: legacy text rows and `[v1]` fingerprint rows)
- internal/testledger/ — ledger.go (`.rota/test-ledger.json`; imports flakeledger for failing-test names)
- internal/gotestout/ — gotestout.go (`FailingTests`, `GoFailureNames`, `JSFailureDetails`; imported by flakeledger and worker), timeout.go (`TimeoutOnly`: true only for explicit runner timeouts, never a bare timeout word)
- internal/suiteaudit/ — report.go (checkpoint, telemetry; reads verification rows through the `ledger` package), inventory.go (test placement, Playwright parsing; sorted keys through `strutil.SortedKeys`; a malformed package.json marks the report incomplete with a diagnostic)
- internal/flakeledger/ — ledger.go (`.rota/flakes.jsonl`, `Rank`; writes via `fsio.AppendLine`, reads via `fsio.ReadLines`), retry.go (`AssertionFailures`/`FailureNames`: failing test names from Go and JS runner output, shared with testledger; an entry's `RetryScope` is `narrow` or `full`, legacy rows load as `full`), infrastructure-markers.txt
- internal/followup/ — followup.go (`FileFollowUps`: files deferred review findings as one backlog item (each finding block is framed by byte length so it keeps one identity, through `marker.FollowupHeader`/`marker.FindFollowupFrame`); imports acceptance, backlog, itembody, marker, verdict, tracker; called by `rota verdict add --file-deferred` in internal/cli/verdict.go)
- internal/golden/ — golden.go, testdata/; records live in `testdata/golden/<test>.json` of each using package
- internal/gopath/ — gopath.go (`IsTestGo`, `IsProdGo`); used by stalebin, worker, reviewpolicy

## Stack
Go, stdlib only. Verdict store is a jsonx file (`rotatree.Verdicts`), gitignored; flake log is JSONL.

## Conventions specific here
- Invariants: verdict kinds and verdicts are fixed sets; verdicts order worst-of (`Worst`); the schema is `docs/contributing/contract/`, "B2: verdicts". `debug-reset` and `work-fix-reset` are written only by their reset verbs. A `review-combined` verdict is stored as two core records sharing `Joint`. `DebugFails` counts every failed debug-fix record, resets or not.
- Invariants: a `--hold` (CONCERNS only, never from a worker slot) blocks landing, not opening a PR, until a non-worker review at another head or `--release-hold` (`endsHold`, internal/verdict/hold.go:43; hold_test.go).
- Invariants: proof rows are facts, not acceptance; `Add` skips an identical row (date ignored).
- Invariants: acceptance is pure; a criterion is met by an `acceptance` item note mark, coverage read from body, marks and proof rows; a `[v1]` mark compares the criterion's `TextFingerprint`.
- Invariants: a branch's review span (target branch, head, open PR, since-commit) is resolved once, by `resolveReviewSpan` (internal/cli/review_span.go:57) into a `reviewSpan` with `logSpan`/`diffSpan`; when the open PR cannot be read on a real forge the span falls back to the project base with a warning; review preview, package, scan, change tier and depth read it and do not resolve a base themselves. The branch's leading issue key is read by `worker.BranchIssue` only (internal/worker/branch.go:65), so review depth, scope, the follow-up guard and verdict reports agree for numeric and Jira/Linear keys.
- Invariants: `change` and `reviewpolicy` do no I/O; callers read the diff, PR body and config and hand the facts in. Glob entries match through `pathglob`.
- Invariants: an expired testledger entry fails the gate; each entry carries owner, receipt and expiry.
- Invariants: flakeledger is kept separate from the tracked known-red ledger; one line is one command that passed its retry.
- Invariants: golden fails when the test's inputs differ from the recorded inputs; `-update-golden` rewrites outputs only after the test passes.

## Test commands
- go test ./internal/verdict/... ./internal/followup/... ./internal/change/... ./internal/reviewpolicy/... ./internal/proof/... ./internal/acceptance/... ./internal/testledger/... ./internal/gotestout/... ./internal/flakeledger/... ./internal/suiteaudit/... ./internal/golden/... ./internal/gopath/...
- go test ./internal/<pkg> -update-golden (accept changed golden records; read the diff)
- SECTION_LIST=test/sections/78_verdicts.sh bash test/runner.sh (also 52_proof, 119_proof_record, 122_acceptance_ids, 124_test_ledger, 86_merge_approval)

## Concerns
- verdict is ~2.4k non-test lines across 13 files (verdict.go about 1035); verdict.go still holds kinds, parsing, store and persistence together.
- golden is imported by about 15 packages' tests, so a change to its record format touches all their testdata.
- Review depth is decided in two places: `reviewpolicy.Decide` (config-driven) and `verdict.missingReviews` (what depth demands).
