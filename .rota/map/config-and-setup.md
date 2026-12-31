---
subsystem: config-and-setup
summary: layered config, project seeding and registry, on-disk layout paths, version and update checks, and the one-shot migrations
touched: 2026-12-31
last_mapped_commit: b5c326b6ba42c5f37afdf33b1fc214e9b2535748
---

## Purpose

Everything a project needs to exist and be configured: the config schema and its layered load, the config migrate/reconcile/diagnose steps, `rota init` seeding of `.rota/`, the machine-wide project registry, the umbrella sub-repo registry, the single source of truth for in-tree and per-checkout paths, build and update reporting, and the migrations that move older layouts forward.

Depends on (by map file): foundations (fsio, git, jsonx, proc, pystr, strutil, stamp, pathglob, semver), knowledge-and-map (knowledge, mapqa, frontmatter), skills-packaging (skills, used by hvmigrate). Also imports tracker-issues (`labels`, `tracker`, `marker`, the last for hvmigrate), backlog-items (`milestone`, `section`, `blockedby`, `backlog`), review-verdicts (`change`, via config), hooks-guard (`hook`, used by hvmigrate), workers (`worker`, used by migrate) and round-orchestration (`roundcfg`, used by migrate). Used by every other subsystem.

## Entry points
- internal/config/config.go:24 — `Load`: schema default < global < project `config.json` < `config.local.json`
- internal/config/keys.go:128 — `Key`: schema row (type, scope, default); `ScopeOf` at :372
- internal/config/orchestrate.go:30 — `Migrate`: round-key, accounts, merges and scope steps (preview or apply); `Reconcile` at :81, `Diagnose` at :119
- internal/initproj/init.go:70 — `Init`: seed `.rota/` in a directory
- internal/projects/projects.go:126 — `Register`: add a project to the machine-wide registry (`List` :182, `Cleanup` :252, `Remove` :266; each opens the registry through `openRegistry`)
- internal/rotatree/rotatree.go:88 — `Dir`, `File` at :91: the in-tree `.rota/` layout; `FindRoot` in root.go:56
- internal/rotastate/rotastate.go:26 — `CommonDirVia`: git common dir; owns `<git-common-dir>/rota/`
- internal/rotatree/temproot.go:34 — `TempRoot`: the project temp root `<main checkout>/.rota/tmp`, creates nothing (`TempRootVia` :78 creates it; `EnclosingTempRoot` :51, `Owned` :132, `InspectTempRoot` :155)
- internal/cfgdir/cfgdir.go:43 — `Resolve`: global config dir from an injected `Env` (`Dir` at :78, `DataDir` :89, `StateDir` :100; all three share `xdgDir`)
- internal/migrate/migrate.go:133 — `Run`: backlog-file to tracker issues migration
- internal/hvmigrate/hv.go:716 — `RunHv`: the hv-era to rota project migration

## Key files / dirs
- `internal/config/` — `config.go` (layering), `global.go` (machine-wide layer), `local.go`, `keys.go`, `schema.go`, `types.go`, `typed.go` (typed schema), `scope.go`, `settings.go`, `autonomy.go`, `change.go`, `labels.go`, `lenses.go`, `reviewdepth.go`, `verbs.go`, `fill.go`, `names.go` (`ValidName`, `CheckName`, `ParseRoundRoster`), `stringlist.go` (`StringList`: the one list-of-strings parse, trimmed and blanks dropped; used by `ParseRoundRoster` and by worker, roundcfg and harness config reads), `orchestrate.go` (Migrate, Reconcile, Diagnose), `migrate_{round,accounts,merges,scope,source,files}.go` (config key migrations), `refpage.go` + `reference.tmpl.md`, `genref/main.go` (writes the generated config reference), `testdata/`, `divergent/`
- `internal/initproj/` — `init.go` (Init, `ErrSeed`), `seed.go`, `blocks.go` (managed blocks, including the map and qa blocks through `knowledge.Store.WriteCustomBlock`), `gitignore.go`, `signals.go`, `umbrella.go`, `check.go` (`Check`, preflight), `testdata/golden`
- `internal/projects/` — `projects.go` (`Temporary` tests a root against the temp dirs through `fsio.RelUnderRoot`; registry in `$XDG_STATE_HOME/rota`, `Register`, `List`, `Cleanup`, `Remove`; `registryPath` has no side effect, `openRegistry` first moves a registry left in the config dir, under the registry lock)
- `internal/repos/` — `repos.go` (`Load`, `LoadFile` for a legacy registry file outside root, `Rels`, `Paths`, `Realpath` for `.rota/repos.json`), `edit.go` (locked read-modify-write), `umbrella.go` (`Umbrella`, `VerdictRepo`: the repo name keying a branch's verdicts)
- `internal/rotatree/` — `rotatree.go` in-tree path helpers (`Config`, `Workers`, `Status`, ...), `root.go` (`FindRoot`, `AtUmbrellaRoot`, `ErrNoRoot`, `ErrMasked`), worktree mapping (`MainRoot`, `MainProject`, `StateRoot`, `ProjectFiles`), `temproot.go` the project temp root, `scratch.go` (`NewScratch`, `MarkScratch`, `ScratchName`: the worker, review and gate scratch kinds and their ownership marker), `walk.go`
- `internal/rotastate/` — `rotastate.go` only: the per-checkout runtime dir (`File`, `SessionDir`, `CodexDir`, `OpencodeDir`, `MainCheckout`)
- `internal/cfgdir/` — `cfgdir.go` only: config, data and state dir lookup over an injected `Env` (`Resolve`, `Dir`, `DataDir`, `StateDir`); imports no rota package, read by `config`, `projects` and the cli
- `internal/toolver/` — `Detect`, `Newer`: tool versions from manifests, reads files only
- `internal/update/` — `Check`, `Compare`: install method, latest release; never runs the update (keeps the skills refresh step unless rota is current)
- `internal/stalebin/` — `Check`: installed binary behind the source checkout
- `internal/version/` — `Get`: ldflags `Version`/`Commit`/`Date`, else build info
- `internal/migrate/` — `migrate.go`, `labels.go`, `milestones.go`, `plan.go`, `testseam_rotatest.go`: file backlog to issues, relabel, milestone bodies
- `internal/hvmigrate/` — `hv.go`, `common.go`: one-shot hv-to-rota project migration (rewrites `hv:` item markers to `rota:` through `marker.LegacyPrefix`/`marker.Prefix`)
- `internal/legacystate/` — `LegacyState`, `FindState`: probe for the hv-era state folder
- CLI verbs for this subsystem live in `internal/cli/{config,init,init_umbrella,projects,migrate*,setup*}.go`

## Stack
Go, standard library; JSON files read and written through `jsonx` and `fsio`.

## Conventions specific here
- Invariants: `config.Load` treats a missing or unparseable file as absent, nested objects merge by key, any other override replaces the base; keys marked `ProjectOwned` (version stamp, base branch, umbrella switch) are never layered from global.
- `config.Migrate` plans every step first on apply, so a refusal in any one step leaves every file untouched; each step has a `*Files` form with an `apply` flag that only reports without it.
- Packages ask `rotatree` or `rotastate` for a path instead of joining `".rota"` themselves.
- A gitignored file that all worktrees share goes through `rotatree.MainRoot` (`ConfigLocal`, `Verdicts`); status.json through `StateRoot` (cycle worktrees share the main checkout's, round slots keep their own).
- Umbrella mode is on while `.rota/repos.json` registers a sub-repo (`repos.Umbrella`); the `umbrella.enabled` key is informational.
- `rotastate` resolves the git common dir symlink-safe so every worktree and spelling of a path agree.
- A corrupt global config warns once per process (`WarnWriter`). A blank project `config.json` or `config.local.json` reads as `{}` through one rule, `config.ReadLayer` (global and support-fence reads; strict reads follow it in `readStrictObject`).
- `repos.json` edits in `repos/edit.go` hold the file's lock from read to write; `hvmigrate` reads the legacy registry through `repos.LoadFile`.
- A blank `counters.json` passes `initproj.checkCounters` (read with `fsio.ReadJSONStrictBlank`); `migrate.Run` refuses an unparseable issue-map file instead of replacing it (`fsio.CheckJSONStrictBlank`).
- Strict config reads share `readStrictObject` (verbs.go): a missing or blank file is an empty object, an unparseable one is `fsio.ErrUnreadable` naming it, any other JSON is the layer's not-object error; `config unset` and the other project-config verbs check the project layers first (`checkProjectLayers` in cli, called from cli/config.go:140 and gates.go:99). `projects.Register`/`Cleanup` and `repos` edits refuse a registry that does not parse (`fsio.ErrUnreadable`, exit 5) and leave it as is.
- `rotatree.InstructionsLock` names the lock that serializes managed-block writes to the project instructions files.
- `config.Int` and `config set` word range errors through one `rangeWant`; an unknown key wraps `config.ErrUnknownKey`.
- The legacy registry move returns its failure (the old file stays, the next call retries); a failed removal of a superseded old copy only warns on stderr.
- The `autonomy.level` key is named once as `config.AutonomyLevelKey`.
- `round.roster` and `round.support` take lowercase letters, digits and `-` starting with a letter (`main` is reserved for support), trimmed; `config set` checks before writing.
- `round.role` is machine-local: the global layer refuses it with `ErrLocalOnly` (global.go:33).
- `config.GitRemote` (settings.go:106) names the git remote cli verbs use instead of a hardcoded `origin`.
- `legacystate` is the one live dependency on the old layout and names the old spelling on purpose; `hvmigrate` can be deleted without touching it.
- `update` reports only; it never runs the update, and its install command carries `--prefix` for a binary outside `~/.local/bin`. `toolver` never runs a tool.
- Seeding failures wrap `ErrSeed` (cli maps to exit 70); config errors map through the `exitmap` config classes (usage 2, internal 70); migration refusals (`ErrNothingToMigrate`, `ErrUmbrellaMigrate`, `ErrBadMap`) map to exits 3 and 4.
- `migrate.Run` reads the backlog through `backlog.DropClosed` and rewrites item IDs in created issue bodies from the source text, never the live body. Without `Apply` it only reports; the tracker adapter is built lazily and never in a preview.

## Test commands
- `go test ./internal/config/... ./internal/initproj/ ./internal/projects/ ./internal/repos/ ./internal/toolver/ ./internal/update/ ./internal/stalebin/ ./internal/version/ ./internal/migrate/ ./internal/hvmigrate/ ./internal/legacystate/ ./internal/rotastate/ ./internal/rotatree/ ./internal/cfgdir/`
- Regenerate the config reference page: `go run ./internal/config/genref <output file>` (`-` prints to stdout)

## Concerns
- `config` no longer imports `projects`: both read the environment through `cfgdir`. `projects` imports cfgdir, fsio, jsonx, repos, rotatree and stamp.
- `rotatree.TempRoot` rejects a symlinked `.rota/tmp`, so callers fall back to the system temp dir; `InspectTempRoot` also disables reaping for a foreign or altered marker.
- The scratch prefixes in `scratch.go` are repeated by the shell writers (`test/gate.sh`); a test pins the gate script to them.
- `hvmigrate` imports `hook` and `skills`, so the one-shot migration reaches into two live subsystems.
