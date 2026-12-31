---
subsystem: skills-packaging
summary: the rota-* skill sources, their embedding in the binary, install into Claude Code and Codex, the plugin manifests, install.sh, the docs generators and the agent prompt-override store
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose

Holds the skills (markdown the agent reads), packs them into the binary with `go:embed`, installs them as self-contained directories for Claude Code and Codex, ships the plugin manifests and the binary installer, and generates the skill lists in the docs from `docs/skills/*.md`. `internal/prompts` also lives here: a versioned store of per-section overrides for the reporting sections of generated agents (`rota prompts` verbs); the generated agents themselves are in workers.

Depends on (by map file): foundations (fsio, strutil, mdfence), cli-dispatch (verbs in `internal/cli/skills.go`, `prompts.go`), backlog-items (`blockedby`), knowledge-and-map (`frontmatter`; both imported by `internal/skills`), config-and-setup (rotatree, used by prompts), test-infra (`test/validate-skills.py`, `test/doclint.sh` check the sources). Used by doctor-and-reap (installed-skills check, `reap`), workers (`internal/agents` reads `prompts`; `worker` imports `skills`), round-orchestration (`round` imports `skills`) and config-and-setup (`hvmigrate`).

## Entry points
- embed.go:14 — `FS`: the embedded skills, Codex `agents/*.yaml` and shared references
- internal/skills/set.go:39 — `Embedded`: the embedded set; `Load` at :70 (only a missing `agents/` dir means no Codex policy; other read errors fail the load)
- internal/skills/install.go:299 — `Set.Install`; `Update` at :315, package func `Uninstall` at :595, `Set.Status(roots, unavailable, version)` at :701
- internal/skills/get.go:116 — `Set.Serve`: one skill or reference by name (read side)
- internal/cli/skills.go:21 — `skillsCommands`: the `rota skills` verbs
- internal/prompts/store.go:85 — `Open`; `Save` :248, `Adopt` :259, `Restore` :267; `Catalog` at internal/prompts/catalog.go:8
- scripts/skills-docs.py:107 — `main`: regenerate the marked blocks from `docs/skills/*.md` (`--check` writes nothing)
- scripts/site-sync.py:336 — `main`: generate the site's docs pages, nav and skill data
- scripts/codex-plugin.sh:1 — builds `<out>/plugins/rota` with references copied as real files

## Key files / dirs
- `skills/rota-*/` — 21 skill folders, each `SKILL.md` plus detail files, an optional `agents/*.yaml` (Codex invocation policy) and a `references` symlink to `../references`
- `skills/references/` — 39 shared reference files (including `README.md`, the index); authoring rules in `authoring-conventions.md`, worker rules in `worker-contract.md`
- `internal/skills/` — `set.go` (Set, digest), `get.go` (Serve, stubs), `install.go` (roots, manifest, install/update/uninstall/status; `codexSkipped`/`UnavailableAgents` name an agent whose user root was left out, `Status` reports them in `Report.Unavailable` and each root's digest it was judged against in `Want`; manifest reads and changes go through `withLockedManifest` under the root lock (a root with no manifest is skipped, any other stat failure is returned; Install repairs a corrupt manifest; Update, Uninstall and Status refuse it with `ErrCorruptManifest`; Update skips corrupt roots, updates the rest and returns the joined errors); unmanaged skill paths are reported), `extract.go` (cache dir; each extracted tree keyed by its digest via `CacheName`), `retry.go` (`OverwriteCommand`: overwrite hint that keeps selections), `links.go` (`Links`; skips fenced lines through `mdfence.Scanner`, trimming list indent first), `layout.go` (`LayoutViolations`), `plugin.go` (Claude Code plugin roots), `brief.go`, `classify.go`, tests
- `internal/prompts/` — store.go (revisioned `Store`: List, Show, Save, Adopt, Restore; errors `ErrConflict`, `ErrCorrupt`, `ErrNewer`), catalog.go (builtin `Section` templates)
- `embed.go` — the only Go package at the module root (package `rota`), because `go:embed` cannot reach a parent directory
- `plugin/skills/rota-install/SKILL.md` — the Claude Code plugin's own skill; `.claude-plugin/{plugin,marketplace}.json`
- `plugins/rota/.codex-plugin/plugin.json` and `.agents/plugins/marketplace.json` — Codex plugin manifest and marketplace
- `install.sh` — verifies minisign signature and sha256, installs the release binary
- `scripts/` — `skills-docs.py`, `site-sync.py`, `skilldocs.py` (validated loader for docs/skills front matter and chains; owns the skill lanes), `fmlite.py` (YAML-subset front matter reader), `codex-plugin.sh`, `rota-bin.sh` (prints a rota binary: `ROTA_BIN` or a `-tags rotatest` build of this checkout with the `VERSION` file stamped in; used by `validate-skills.py`, `codex-plugin.sh`, the Go tests and the shell suites `test/lib.sh`, `test/e2e/run.sh`, `test/grep-gate.sh`); `videos.py` and `video_catalog.py` belong to the video pipeline
- `docs/skills/*.md` — front matter is the single source for skill lanes, summaries and chains; `docs/skills/README.md` holds chains

## Stack
Go (`embed`, `io/fs`); Python 3 standard library only for scripts (no PyYAML: CI has none); POSIX `sh` for `install.sh`, bash for `codex-plugin.sh`.

## Conventions specific here
- Invariants: each installed skill is a self-contained directory (its markdown plus the references it cites) so `references/x.md` resolves against the skill's own directory; a manifest per root records what rota wrote and rota touches nothing outside it.
- Codex drops symlinks when caching a plugin, so `codex-plugin.sh` copies references as real files; release publishes the result to the `codex` branch.
- Docs lists in other files live between `<!-- generated:skills:<name> begin/end -->` markers; edit `docs/skills/*.md`, then run `python3 scripts/skills-docs.py`. Front matter must stay inside the `fmlite` subset (no comments, tabs, anchors, single quotes).
- `site-sync.py` output is generated; `docs/contributing/` is left out; `install.md` is linked from GitHub, `llms.txt` is published verbatim.
- New skill rules go in `skills/references/authoring-conventions.md`, not inline.
- `internal/cli/skills.go` adds the skipped-agent report to every root verb (`withUnavailable`) and hints `rota skills install` on a corrupt manifest.
- Install modes are `full` and `stub`; with no flag, install and update keep each root's recorded mode (an unrecorded one is `full`) and a fresh root gets `stub`; an edited or unmanaged file is reported (`Edited`, `Unmanaged`), not overwritten silently.
- The prompt store never overwrites a malformed file and rejects a store written by a newer rota; saves carry an expected revision and conflict otherwise.

## Test commands
- `go test ./internal/skills/ ./internal/prompts/ .` (root package tests: `plugin_test.go`, `skill_alignment_test.go`, `skill_autonomy_test.go`, `site_sync_test.go`, `codex_plugin_test.go`, `plugin_hook_test.go`, `layout_test.go`, `skillfm_test.go`)
- `python3 test/validate-skills.py`
- `bash test/doclint.sh` (runs `skills-docs.py --check` and `validate-skills.py` among its checks; the gate and fast tier reach the validator only through it)
- `python3 scripts/skills-docs.py --check`

## Concerns
- The `references` symlinks under each `skills/rota-*/` break on platforms that drop symlinks; the Codex build copies them for that reason.
- Skill prose is checked by regex rules (`prose_rules()` in `test/validate-skills.py`), so wording changes can fail the validator.
- `internal/prompts` is tied to generated agents (workers) more than to skill packaging; placed here for lack of a closer subsystem among these five.
