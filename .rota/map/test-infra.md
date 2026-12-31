---
subsystem: test-infra
summary: the merge gate, sharded smoke suite, doc lints, fakes, e2e scenarios, evals, test-cost audit and the shared Go test helpers
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose

Everything that checks rota rather than ships it: the full merge gate (`test/gate.sh`), the fast per-change tier (`test/fast.sh`), the smoke suite of numbered sections, doc and skill lints, the Python harness tests, fake external tools, tmux/herdr e2e scenarios, behavioural skill evals, root-level Go tests for the embedded skills and plugins, and the Go helpers that isolate tests from the developer's machine.

Depends on (by map file): foundations (`hostenv`, read by `testiso`; `gittest` wraps git; `rotastatetest` wraps rotastate/git), cli-dispatch (the built `rota` binary, `cmd/rota` frozen tests), skills-packaging (`validate-skills.py`, `skills-docs.py --check`, plugin manifests), terminal-hosts (`coretest` builds a host.Host). Used by every Go package (`testiso`, `gittest`).

## Entry points
- test/gate.sh:1 — full gate: doclint (runs validate-skills), py-tests, grep gate, gofmt, `go vet`, `go test -race`, sharded smoke, all concurrent
- test/fast.sh:45 — `FAST_PATH_MAP`: the one glob-to-check table (`glob|check`, check is `infra`, `docs`, `grep-gate` or `section:<file>`) that maps changed files to the targeted checks (`rota test run fast`; #3956; an edit under `test/lib/` or `test/fakes/` maps to the smoke sections that use it; section 179 asserts every doclint and gate script maps). `test/fast-cli-sections.txt` adds a row per `internal/cli` source file; a file with neither sections nor `none: <reason>` fails the tier (`fast_mapping_test.py`)
- test/runner.sh:1 — smoke runner: builds a throwaway `.rota/` and sources `test/sections/*.sh` in order (`test/smoke.sh` is a wrapper)
- test/py-tests.sh:1 — runs the Python harness tests listed in `test/py-tests.txt` (`--check` fails on an unlisted `test/*_test.py`; shared by gate, fast tier and CI; #3420)
- test/doclint.sh:1 — repository doc lints, no smoke state
- internal/testiso/testiso.go:35 — `init`: drops `ROTA_CONFIG_DIR`, points `XDG_CONFIG_HOME` at a missing path, scrubs host-session env by `hostenv.Prefixes` (HERDR_*, HC_*, ORCA_*, TMUX*), unsets `GOTMPDIR`, sends Go telemetry to /dev/null, points `GIT_CONFIG_GLOBAL` and `GIT_CONFIG_SYSTEM` at /dev/null
- internal/testiso/tripwire.go:22 — `NewTripwire`: fake host binaries first on PATH for TestMains; `Check` :58; the TestMains of cli, host, issues, round, tracker and worker call it instead of carrying their own copy (#3955)
- internal/sourceguard/walk.go:18 — `Walk`: shared repo traversal for source-guard tests (lexical order; skips .git, .worktrees, vendor, node_modules, testdata, dist, project temp, nested checkouts and symlinks)
- internal/gittest/gittest.go:151 — `NewRepo`; `Run` at :61, `Init` at :79, `Runner.Commit` at :136
- test/treescan/main.go:43 — `main`: runs tree-inspecting tests in the fast tier, listed in test/treescan/registry.json; finds scans by a `sourceguard.Walk` call or a `rota:tree-scan` directive
- cmd/rota/frozen_test.go:169 — `runFrozen`: frozen-output suites against `cmd/rota/testdata/frozen`
- plugin_test.go:19 — `TestPluginManifest`; root tests also cover the Codex tree and skill alignment

## Key files / dirs
- `test/sections/` — numbered `NN_name.sh` smoke sections (167), template in `test/section-template.sh`, helpers in `test/lib.sh` (`build_rota` goes through `scripts/rota-bin.sh` and ignores `ROTA_BIN`; fixture builders `fixture_repo`, `fixture_bare`, `forge_fixture`, `write_plan`)
- `test/lib/` — `isolate.sh` (env and worktree isolation; keeps Go caches, matching `internal/worker/isolate.go`), `scratch-owner.py` (stamps the gate's temp dirs with round owners from `ROTA_SCRATCH_OWNERS`), `poison.sh` (`POISON_CLIS`: gh, glab, herdr, tmux, codex; the one list smoke and e2e both stub), `fake_store.sh` (`fake_issue`: one reader for the fake tracker store), `herdr-events.sh` (`wait_herdr_socket`), `host-env-prefixes` (generated from `hostenv.Prefixes` by `internal/hostenv/gen`), `isolation-env-names` (vars `isolate.sh` unsets), `common.sh`, `forge_state.sh`, `project-tmp.sh`, `gate-lock.sh` (a stale lock it cannot unlink fails at once), `checkout-guard.py`, `gate-lock-race.py`
- `test/gate_sandbox.py` — the one owner of what a disposable gate or runner sandbox needs from the checkout (`gate_retry_test.py`, `gate_sandbox_test.py`, `runner_leak_test.py` build on it; a new runtime dependency of `test/gate.sh` or `test/runner.sh` is declared there only)
- `test/gate-go.py`, `gate-smoke.py`, `gate-flake.py`, `gate-partition.py`, `shard-weights.txt` — gate parts and shard weights; `gate-smoke-markers.txt` (smoke markers); the Python harness tests (`gate_retry_test.py`, `gate_sandbox_test.py`, `runner_leak_test.py`, `fast_tree_scans_test.py`, `fast_mapping_test.py`, `lint_sections_test.py`, `python_bytecode_test.py`, `check_doc_stamps_test.py`, `grep_gate_test.py`, `site_sync_test.py`, `validate_skills_test.py`, `video_catalog_test.py`) are listed in `py-tests.txt` and run by `py-tests.sh`
- `test/fakes/` — `gh`, `glab`, `tmux`, `herdr`, `codex`, `opencode`, `stub_worker`, `fake_forge.py`, `fake_tracker.py`, `herdr_events_server.py`, `codex_skill_worker.py`, `codex_quota_server.py`
- `test/e2e/` — `run.sh` (builds through `scripts/rota-bin.sh`; poisons `POISON_CLIS`), `lib.sh`, `scenarios/*.sh` (6: watcher, dead worker, slow output, usage limit, train bisect, isolation), `bench-round.sh` (manual before/after timing of two binaries)
- `test/evals/` — behavioural skill evals (`run.py`, `test_run.py`, `scenarios/`, `triggers.json`, `baseline/`); `test/fixtures/` — shared fixtures (frontmatter, videos, `rota-flaky.golden`)
- `test/validate-skills.py` (run only through doclint), `lint-sections.py` (also follows section-local wrapper functions; tested by `lint_sections_test.py`), `lint-verbs.py` (covers every skill and doc page), `check-doc-stamps.py`, `gofmt.sh`, `grep-gate.sh`, `videos-drift.sh`
- Root `*_test.go`: `plugin_test.go`, `plugin_hook_test.go`, `codex_plugin_test.go`, `site_sync_test.go`, `skill_alignment_test.go`, `skill_autonomy_test.go`, `skillfm_test.go`, `layout_test.go`
- `internal/gitiso/` (`Env`, `Scrub`: strips inherited command-scope git config from test children); `internal/testiso/` — blank-import package isolating global config and host env (+ `NestedCheckout`); `internal/sourceguard/` — `Walk` for source-scan tests (imports `testiso`); `internal/gittest/` — shared git fixtures; `internal/rotastatetest/` — real-git `CommonDir` lookup for tests; `internal/testutil/coretest/` — isolated JSON-RPC Core peer (`coretest.New`); `internal/testutil/bufpipe/` — `net.Pipe` whose read takes a whole write, for fake JSON peers (a plain pipe can deadlock them)

## Stack
Bash and Python 3 standard library for the suite; Go `testing`. Fakes stand in for `gh`, `glab`, `tmux`, `herdr` (plus an events server), codex and opencode.

## Conventions specific here
- Invariants: sections run under `set -euo pipefail`, so a verb capture is written `OUT=$(rota ...) || vfail`; `lint-sections.py` flags bare captures. A section may use state from earlier sections in its own shard but not from another shard (`--random` checks this).
- Only one gate runs per machine; a second waits. The gate also takes a slot of the repo test lock.
- Failed Go packages and smoke shards retry once after the first pass.
- The fake `tmux` drops a killed window from its host snapshot too (`FAKE_TMUX_SNAPSHOT`). The fake `herdr` only appends to a log and prints canned JSON; never put the real `herdr` on a test's PATH. smoke and e2e put poison stand-ins for `POISON_CLIS` first on PATH.
- A Go test package that loads config imports `testiso` blank; `gittest` fixes identity, default branch and symlink resolution, and (with `testiso`) turns user and system git config off so a developer's signing key or hooks cannot fail the code under test (a test of git config selects its own file with `t.Setenv`); tests that need a state dir use `rotastatetest.CommonDir`, not hand-built paths.
- Source-scan tests (tests that read other packages' files) walk through `sourceguard.Walk` (or carry a `rota:tree-scan` directive) and are registered in `test/treescan/registry.json` so the fast tier still runs them.
- `--smoke-only` skips the doc lints; they run in `.github/workflows/ci.yml` (`doclint.sh`, `py-tests.sh`, `grep-gate.sh`, gofmt, vet, `go test ./...`), while `.github/workflows/smoke-shards.yml` runs `gate.sh --smoke-only --random`.
- The standalone test scripts (`doclint.sh`, `fast.sh`, `py-tests.sh`, `runner.sh`, `gate.sh`, `videos-drift.sh`) export `PYTHONDONTWRITEBYTECODE=1`; `python_bytecode_test.py` checks that entry points leave no bytecode.
- Doc contract files name the paths they describe in front matter, with last-verified commits in `docs/contributing/contract/STAMPS` (`check-doc-stamps.py`).

## Test commands
- Full gate: `bash test/gate.sh` (measured median about 10 minutes, per `test/gate.sh`; run at integration boundaries only)
- Fast tier: `bash test/fast.sh <files...>`
- One smoke section in a sandbox: `bash test/runner.sh` with `SECTION_LIST` set (see `test/runner.sh`)
- `bash test/doclint.sh`, `bash test/py-tests.sh`, `python3 test/validate-skills.py`, `bash test/e2e/run.sh`
- `go test ./internal/testiso/ ./internal/gittest/ ./internal/sourceguard/ ./internal/testutil/... .`

## Concerns
- The smoke suite is slow when run whole (167 sections); only the sharded gate is fast.
- `test/fast-cli-sections.txt` is hand-kept: a new or renamed `internal/cli` file fails the fast tier until classified, and nothing shows that the listed sections still cover it.
- `coretest` and `rotastatetest` import product packages (host, rotastate).
