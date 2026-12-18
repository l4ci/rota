---
refs:
  - embed.go
  - internal/cli/skills.go
  - internal/hvmigrate/hv.go
  - internal/skills
---

## F6a: embedded skills

F6a (#230, part of #44) makes `rota` the only artifact: the binary carries the skills and the `references/` they read, and installs them for Claude Code and Codex. The Claude plugin, the `bin/rota` launcher and `npx skills` go. Rulings (maintainer, 2026-10-04, relayed in round 5): skills ship "Embedded in rota", before the 5.0 tag; the verb names are open to argument. The version lives in the binary's ldflags, set from the tag (lea, F6b, agreed in round 5); F6a reads only `version.Get()`. F6b's root `VERSION` file is only the input to `release bump`, and nothing at runtime reads it.

- **Embedding.** `embed.go` at the module root (`package rota`, the only Go package at the root, since `go:embed` cannot reach a parent directory) embeds `skills/rota-*/*.md`, each skill's Codex invocation policy `skills/rota-*/agents/*.yaml` (installed as `<skill>/agents/<name>.yaml`) and `skills/references/*.md` (the loader sees the tree through `fs.Sub(FS, "skills")`, so the installed layout is unchanged). `internal/skills` owns everything else, including the supported skill layout (`skills.SupportedFile`: flat sibling markdown and `agents/*.yaml`; `Load` selects by it, and `rota skills layout` lists what it rejects, symlinked files included, which `test/validate-skills.py` and `scripts/codex-plugin.sh` refuse; `rota skills files` lists what `Load` ships, which `scripts/codex-plugin.sh` copies). The **set digest** is the sha256 of the sorted `path NUL sha256(content) NL` lines over the files one install writes. It identifies a skill set without a version, so a dev build (`version` empty) still compares.
- **Install layout.** Each skill is installed as a self-contained directory: `<root>/<skill>/SKILL.md`, its other `*.md` files, and `<root>/<skill>/references/` holding only the references the skill cites, closed transitively over references that cite references. A skill's `references/x.md` therefore resolves relative to its own directory, which is the Agent Skills convention and the base directory both harnesses hand the model. No shared directory sits beside the skills, nothing is rewritten at install time, and installed bytes equal embedded bytes. To get there, the source changes once: links in `SKILL.md` drop the `../` (`](../references/x.md)` becomes `](references/x.md)`, the form the inline citations already use), and `test/validate-skills.py` resolves a skill's `references/` links against the repo's `skills/references/`. A test installs into a temp root and fails if any `references/<name>.md` cited by an installed file is missing from that skill's directory.
- **Roots.** `--scope user` (default): `~/.claude/skills` and `~/.agents/skills`. The Claude root follows `CLAUDE_CONFIG_DIR` when it is set (`$CLAUDE_CONFIG_DIR/skills`, where Claude Code reads user skills), so a machine with several Claude accounts installs once per config dir. A user scope with no HOME (and, for Claude, no `CLAUDE_CONFIG_DIR`) exits 3. Manifest keys that are not local paths under an `rota-*` directory are ignored, and rota never writes or deletes through a symlinked parent directory. `--scope project`: `<git toplevel>/.claude/skills` and `<git toplevel>/.agents/skills`, for the toplevel of the working directory after `-C`, so it needs no `.rota/`. `--agent claude|codex|all` (default `all`) selects which of the two. `~/.agents/skills` is the user directory Codex scans (and other Agent Skills tools share); `CODEX_HOME` does not move it. A copied skill lists in Codex as `rota-pause`, not `hv-skills:rota-pause` (E2's probe), and `$rota-pause` invokes it.
- **Manifest.** `<root>/.rota-manifest.json`, one per root, so a project install carries its own: `{"schema": 1, "version": string, "digest": string, "agent": "claude"|"codex", "files": {"<skill>/<path>": "<sha256>"}}`. It lists exactly what rota wrote, and rota never touches a path outside it except to create one. It is written under the sidecar lock `.rota-manifest.json.lock`, with an atomic rename, after the files.
- **File states.** For each path the embedded set wants: `absent` (written: `created`); in the manifest, on-disk hash equal to the manifest's (`unchanged` when the content is the same, else rewritten: `updated`); in the manifest, on-disk hash different (`edited`: kept); on disk but not in the manifest (`unmanaged`: kept). A manifest path the new set no longer has is removed when unedited (`removed`), else kept (`edited`). Empty skill directories left behind are removed. A legacy `rota init --codex` symlink (`.agents/skills/rota-*` pointing at a directory with `SKILL.md`) holds no user content, so it is replaced (`replaced`) and not reported as unmanaged.
- **No `--force`.** Rule 5 forbids `--force`. `--overwrite` replaces `edited` and `unmanaged` paths. Without it, the verb still does all the other work, then exits 4 with `blockedBy: "edited"` or `"unmanaged"`, listing the paths in `kept`.
- **Corrupt manifests.** One recovery policy applies across the root verbs: `install` treats a failed manifest read (including malformed JSON or an unsupported schema) as absent and rewrites it, keeping edited or unmanaged files unless `--overwrite` is given. `update`, `uninstall` and `status` refuse the corrupt root and hint `run: rota skills install`. Update continues with the remaining roots, reports their successful results, then exits 5 naming every corrupt root; it leaves each corrupt root untouched. Uninstall and status stop at the first corrupt root.
- **Unavailable agents.** `install`, `update`, `uninstall` and `status` report an asked-for agent whose user root was skipped: Codex when `HOME` is unset but Claude config dirs remain. Text adds `<agent>: unavailable (<reason>)`; JSON adds `unavailable: []string`, absent when empty. The exit-1 update result with no installed roots carries this report too.
- **Overwrite hints.** A refusal from `install`, `update` or `uninstall` repeats the command's scope, agent, `--current-account` selection and explicit `--stub` or `--full` mode, then adds `--overwrite`. An update with no scope or mode flag keeps those defaults: both scopes and each root's recorded mode. The blocked reinstall line from `migrate hv` names the affected root's scope and agent.

- **Built as** (worker calls, accepted by kit; unratified): `references/README.md` is copied when a file cites it, but its own links are not followed, since it links every reference and would put all of them in every skill (each skill gets 15 to 23 references, 308 files per root). The `CLAUDE_CONFIG_DIR` root, the manifest-key and symlinked-parent guards came out of review. A path on disk that is not in the manifest but has the embedded bytes is adopted as `unchanged`, so a lost manifest does not cause a false exit 4. `replaced` also covers an `--overwrite` of an `edited` or `unmanaged` path. `install` and `uninstall` default to `--scope user`; `update` and `status` default to both scopes. `uninstall` leaves the root directories and the empty lock sidecar, keeping concurrent installs and uninstalls on the same lock inode. The text output gives one line per root with a count for each status, then the kept paths and warnings; `--json` lists every file.
- **Frontmatter must be strict YAML.** Codex 0.159.2 silently dropped `rota-capture`, whose unquoted description held `GH: #N`. Claude Code reads it leniently. `test/validate-skills.py` now fails an unquoted single-line value that holds `': '` or `' #'` or starts with a YAML indicator. `rota-capture` and `rota-orchestrate` use `description: >-`.
- **Proof** (`codex debug prompt-input`, Codex 0.159.2, CODEX_HOME unset, no model session): with the real HOME, Codex lists `~/.agents/skills` as skill root `r0`. After `rota skills install --agent codex` into a temp HOME, it lists all 16 rota skills from `<HOME>/.agents/skills`.

### rota skills install
rota skills install [--scope user|project] [--agent claude|codex|all] [--overwrite] [--stub | --full]
repo: none
data: {"roots": [{"root": string, "agent": "claude"|"codex", "scope": "user"|"project", "version": string, "digest": string, "mode": "stub"|"full", "files": [{"path": string, "status": "created"|"updated"|"unchanged"|"removed"|"replaced"|"edited"|"unmanaged"}]}], "kept"?: []string, "warnings"?: []string, "unavailable"?: []string, "changed": bool}
exit: 4 when a path was kept (`blockedBy` `edited` or `unmanaged`, `changed` true when anything else was written); 3 when `--scope project` and the working directory is not in a git work tree; 5 when a root cannot be created or written
note: runs without `.rota/`. Idempotent: on a root that already has a manifest it does what `update` does there, keeping its recorded mode unless `--stub` or `--full` switches it. A fresh root defaults to stub. `files` lists only paths whose status is not `unchanged`, unless `--json` is given, where every path is listed. A stub install (the default for fresh roots since #1099; `--stub` is the explicit spelling) writes each `SKILL.md` as its frontmatter plus a body telling the agent to run `rota skills get <name>`, and drops the skill's other markdown and `references/`, which `get` serves from a cache tree keyed by version and digest. `--full` writes the full text and references. The manifest records `mode` (`stub` or `full`; a manifest with none is `full`). A stub root records the stub digest, over the skill names, each frontmatter and the agent policies, so it is `current` unless a skill was added or removed or its stub changed (frontmatter or stub text, labelled `stub changed`; an agent policy, `agent policy changed`); `status` and `doctor` name those skills. `--stub` with `--full` exits 2. Both flags are also accepted by `update`. A corrupt manifest does not block `install`: it reads as absent and the rewrite replaces it.

### rota skills update
rota skills update [--scope user|project] [--agent claude|codex|all] [--overwrite] [--stub | --full]
repo: none
data: as `skills install`
exit: 1 when no root in scope has a manifest (`roots` empty; hint `run: rota skills install`); 5 when a root's manifest is corrupt (it does not parse or records another schema; that root is untouched, other roots still update, successful results remain in `data`, and `skills install` repairs it); otherwise as `skills install`
note: refreshes only roots that already have a manifest. With no flags, it covers every root in both scopes for the current directory, so `rota skills update` after an upgrade refreshes whatever was installed. Each root keeps the mode its manifest records unless `--stub` or `--full` switches it; `--stub` with `--full` exits 2. It never creates a root. The manifest and its mode are read under the root lock used for the file changes; a root uninstalled while update waits is skipped.
note: in a git work tree with a `.rota/prompts.json`, data also carries `prompts`: [{"name": string, "status": "changed"|"removed", "revision": int}], one per saved section whose built-in default changed or was removed since its latest revision, and the text adds one line per section naming `rota prompts show`. The report rides on the exit-1 "no skills install found" result too, so a plugin-path project still sees it. It reads the store only: no revision is written and no agent file is activated (#2581).

### rota prompts list
rota prompts list
repo: none
data: {"sections": [View]}, where View is {"name": string, "revision": int, "status": "default"|"unchanged"|"changed"|"removed", "baseline": string, "baselineDigest": string, "default": string, "template": string, "override": string|null, "effective": string, "history": [{"revision": int, "baseline": string, "baselineDigest": string, "override": string|null}]}
exit: 1 when `.rota/prompts.json` (or `.rota`, or its lock) is malformed, a symlink or holds a stored override that fails template validation
note: read-only. Lists the catalog sections (`agents.explorer.report`, `agents.implementer.report`, `agents.reasoner.report`) plus any saved section this binary no longer has (`removed`). `revision` 0 is never saved. `baseline` is the expanded built-in text the latest revision was saved against (the current default when never saved); `default` and `template` are the current built-in, expanded and raw; `effective` is the expanded reporting section (empty for `removed`). Agent instructions wrap that section with the fixed role duty and quotation rule. A null `override` records an adoption; such a section follows the default and reports `unchanged` whatever the default became. `changed` means the default moved since an override's baseline.

### rota prompts show
rota prompts show <section>
repo: none
data: View (as `prompts list`)
exit: 2 when the section is neither in the catalog nor saved; 1 as `prompts list`
note: read-only. A removed section is still shown. Deliberately returns a bare View in the standard JSON envelope's `data`; unlike save, adopt and restore, it does not wrap the View in `{section, changed}`. Text labels `effective` as the expanded reporting section.

### rota prompts save
rota prompts save <section> --expect <n> --body-file <path|->
repo: none
data: {"section": View, "changed": true}
exit: 2 when `--expect` or `--body-file` is missing, the section is unknown, or the template lacks exactly one `{{status}}` and one `{{closing}}` or holds another placeholder; 4 when `--expect` is not the current revision (conflict) or the section is removed; 1 as `prompts list`
note: appends revision n+1 with the override, the expanded current default as `baseline` and its sha256 as `baselineDigest`, under the store's lock. A refusal writes nothing and never touches the draft file. It does not change agent files: `rota agents write` activates the effective text. Once the store exists, `rota init` only creates agent files that are missing (from the saved prompts) and leaves existing ones alone. A store written by a newer rota (`version` above 1) is refused with an upgrade hint, not treated as damage; every additive schema change bumps the version.

### rota prompts adopt
rota prompts adopt <section> --expect <n>
repo: none
data: as `prompts save`
exit: as `prompts save`
note: appends a revision with a null override against the current default, so the section follows the default. Earlier revisions stay.

### rota prompts restore
rota prompts restore <section> --expect <n> --revision <r>
repo: none
data: as `prompts save`
exit: as `prompts save`; 2 also when revision r does not exist
note: appends a copy of revision r, keeping r's `baseline`, so an upstream change since r still reports `changed`. A removed section cannot be restored.

### rota skills list
rota skills list
repo: none
data: {"version": string, "digest": string, "skills": []string}
exit: implied only (classifier, rule 7)
note: read-only. The skills embedded in this binary and the binary's version. Text: the version line, then one name per line.

### rota skills get
rota skills get <name> [--references | --reference <file>]
repo: none
data: `{"name": string, "text": string}` where `text` starts with the line `Base directory for this skill: <dir>` (the skill's directory in `<user cache>/rota/skills/<version>-<digest>/`, `ROTA_CACHE_DIR` replacing the user cache dir) and ends with `Files this skill links to:` and the absolute path of each relative link in the text (code spans, fences, URLs and anchors excluded); the tree is extracted once per version and skill digest (first 12 characters, for every build) through a temp dir and a rename, and a cache that cannot be written prints the text with a warning and no header or footer; with `--references` `{"name": string, "references": []string}`; with `--reference` `{"name": string, "reference": string, "text": string}`
exit: 2 on an unknown skill or reference (`hint` lists the known names) or when both flags are given
note: read-only, reads the binary's embedded set (no second copy), so the text matches the verbs and flags the binary accepts. Text mode prints the file with its trailing newline trimmed (the printer adds one back). `--references` lists the skill-local files linked by `SKILL.md` and the installed shared references, using paths relative to the skill directory (`reviewer-briefs.md`, `references/test-quality.md`). Every listed name is accepted by `--reference`. Bare shared names remain accepted as legacy aliases unless a linked local file has that name; use the `references/` prefix to select the shared file in that case. Unlisted files and paths outside the skill are rejected. Link footers resolve local files from the skill directory and shared references from the shared cache copy.

### rota skills layout
rota skills layout <skills-dir>
repo: none
data: {"violations": []string}
exit: 1 when the directory cannot be read; 2 without one
note: read-only. Lists what a source `skills/` tree holds under each `rota-*/` folder that the supported layout (`skills.SupportedFile`: `SKILL.md`, flat sibling markdown, `agents/*.yaml`) rejects, as `<skill>/<path>`, including any symlinked file (`Load` and the Codex copy would follow it out of the skill folder), plus any `rota-*` entry that is itself a symlink (the Codex builder's glob would follow it and ship its target). The skill's `references` link is skipped. `test/validate-skills.py` and `scripts/codex-plugin.sh` both ask it instead of keeping a second rule. Text mode prints one violation per line.

### rota skills files
rota skills files <skills-dir>
repo: none
data: {"files": []string, "pairs": [{"path": string, "source": string}]}
exit: 1 when the tree cannot be read; 2 without a directory
note: read-only. Lists what `skills.Load` ships from a source `skills/` tree, as `<skill>/<path>`: each skill's own files plus the references it reaches (the install closure). `scripts/codex-plugin.sh` copies exactly these pairs, so the Codex bundle and the Claude install agree on each skill's reference set; the script fails when the listing fails or is empty. `pairs` gives each path its source under that tree (`references/<name>` for a reference, else the same path); the script holds no layout rule. Text mode prints `<path>`, a TAB and the source, one pair per line.

### rota skills links
rota skills links <file>...
repo: none
data: `{"files": [{"file": string, "links": []string, "siblings": []string}]}`, one entry per argument in order
exit: 1 when a file cannot be read; 2 with no file
note: read-only. The one definition of a relative link in a skill body (`skills.Links`): code spans and fenced blocks hold none, URLs, absolute paths and bare anchors are skipped, an anchor or query is cut off and duplicates drop. `siblings` is the subset that names a flat markdown file beside the linker (`skills.FlatSibling`, the same pattern as the install closure's bare mention), so the validator keeps no link regex. The `skills get` footer and `test/validate-skills.py` both take their links from it. The install closure is a documented superset: it also installs a reference a skill only names in prose (`references/x.md` outside a link), so a reference cited without a link still ships. Text mode prints one target per line, prefixed `<file>` and a tab when several files are given.

### rota skills uninstall
rota skills uninstall [--scope user|project] [--agent claude|codex|all] [--overwrite]
repo: none
data: {"roots": [{"root": string, "agent": string, "scope": string, "removed": []string, "kept": []string}], "unavailable"?: []string, "changed": bool}
exit: 4 when an `edited` path was kept (`blockedBy: "edited"`); the manifest then keeps only the kept paths; 5 when a root's manifest is corrupt (it does not parse or records another schema; nothing is removed, `skills install` repairs it)
note: removes manifest paths whose hash matches, then the empty directories, then the manifest. Unmanaged paths are never removed, even with `--overwrite`. A root with no manifest is skipped silently. The manifest is read under the root lock, so another uninstall removing it while this call waits is also a successful skip.

### rota skills status
rota skills status [--scope user|project] [--agent claude|codex|all]
repo: none
data: {"version": string, "digest": string, "stubDigest": string, "roots": [{"root": string, "agent": string, "scope": string, "plugin": bool, "installed": bool, "version"?: string, "digest"?: string, "mode"?: "stub"|"full", "changed"?: []string, "current": bool, "edited": []string, "missing": []string, "unmanaged": []string}]}; `warnings` when a plugin state file cannot be read
exit: 5 when a root's manifest is corrupt (it does not parse or records another schema; `skills install` repairs it); otherwise implied only (classifier, rule 7)
note: read-only. `version`, `digest` and `stubDigest` at the top are the binary's. `current` is the root's manifest digest equal to the binary's (`digest` for a full root, `stubDigest` for a stub root); `changed` names the skills behind a stale stub root as `<skill> (added|removed|stub changed|agent policy changed)`. `missing` are manifest paths absent from disk. `edited` are manifest paths install would keep. `unmanaged` are paths the binary wants, the manifest does not list and install would keep (a file rota never wrote stands there; one with the shipped bytes is adopted and not listed). `Status` takes all three from the plan install runs, for installed roots only; text adds `  unmanaged <path>`. A plugin root has none. `unavailable` (absent when empty; text adds `<agent>: unavailable (<reason>)`) names an asked-for agent whose user root `Roots` left out: Codex when `HOME` is unset and Claude roots remain. `skills.UnavailableAgents` computes it for the same inputs as `Roots` and `Set.Status` carries it in `Report.Unavailable`; a stale text line shows the digest the root is judged against (`RootStatus.Want`: the stub digest for a stub root). A root of an installed rota Claude Code plugin (read from `installed_plugins.json` under each Claude config dir's `plugins/`, or `$CLAUDE_CODE_PLUGIN_CACHE_DIR`; user installs always, project and local ones when their `projectPath` is the git toplevel) is listed with `plugin: true`. It has no manifest: `current` is its files hashing to the full digest, and `mode` and `changed` are absent. `install`, `update` and `uninstall` never touch it; an `update` with no manifest root hints `claude plugin update rota@rota` when a plugin root is in scope.

### Changes to existing verbs

- **`rota init`**: `--codex` and `--skills-dir` are removed. Either flag exits 2 with the hint `run: rota skills install --scope project --agent codex`. `internal/initproj/codex.go` and its `codex` data go. `.agents/skills/rota-*` lines that earlier inits wrote to `.gitignore` are left alone.
- **`rota doctor`**: the `rota` check (binary against `.claude-plugin/plugin.json`) becomes a `skills` check in the same position. It reads the manifests in both scopes. With no manifest anywhere it is `skip` with the hint `run: rota skills install` (the repo's opt-in doctor rule: skip until installed, fail only on a broken install; orchestrator, round 5). A root resolution or status read error fails the check; a corrupt or unreadable manifest reports the root and cause with hint `run: rota skills install`, even beside a healthy root. Doctor preserves the status module's diagnosis and writes nothing. Plugin-state read problems remain warnings on their own. It also fails when an installed root's digest differs from the binary's (`skills 4.5.0, rota 5.0.0`, hint `run: rota skills update`), when an installed root has missing, edited or unmanaged files (hint for unmanaged: move the files aside, then `rota skills update`).
- **`rota round assign`**: the brief lookup drops `CLAUDE_PLUGIN_ROOT`. The order becomes `round.brief`, then `<project>/skills/references/worker-contract.md` (a source checkout), then `rota-orchestrate/references/worker-contract.md` under the first installed Claude root (project, then each user Claude config dir: the current one, then every `round.accounts` Claude `dir` that exists, the same list `skills install` uses). Exit 4 `brief missing` is unchanged.

### Removed

`.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`, `bin/rota` (the launcher), `cmd/rota/launcher_test.go`, `.stow-local-ignore`, `internal/initproj/codex.go` and its tests, `rota init --codex|--skills-dir`, the plugin-version check in `test/validate-skills.py` (plugin.json against CHANGELOG) along with its fixture in section 94, the launcher assertion in `test/grep-gate.sh`, the plugin.json lookup in `rota doctor`, and the `CLAUDE_PLUGIN_ROOT` lookup in `round assign`. Section 94 keeps its lint cases and replaces the `init --codex` cases with `rota skills` cases (no new section number). F6b (lea) owns `.goreleaser.yaml`, `install.sh`, `VERSION`, the release flow, `rota-release`, `.rota/RELEASE.md`, CHANGELOG, and `rota update` (its install detection becomes brew or script). README, `docs/install.md` and `docs/getting-started.md` are held for F5 slice B, so F6a does not edit them. `docs/usage/codex-skills.md` is rewritten for `rota skills install`.

Design reason for per-skill reference copies over one shared directory: a shared directory needs either a name every skill hard-codes or rewriting at install time, and neither harness promises to ignore a non-skill directory under a skills root.

Ratified (orchestrator, round 5): the verb names, the install/update split, `--overwrite`, `--agent all` and user scope as defaults, `.rota-manifest.json`, per-skill reference copies and the `../references` to `references/` source change. Doctor skips when nothing is installed (changed from the first draft).
