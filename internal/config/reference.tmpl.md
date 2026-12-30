# Configuration options

This page lists every config key with its type, default, allowed values and description, grouped by section. For a concept-first walk through each key, see [`usage/configuration.md`](../usage/configuration.md).

The key tables are generated from the schema in `internal/config/keys.go` (`go generate ./internal/config`); do not edit them here. Four verbs cover configuration:

- **`rota setup`** asks the machine role first (`round.role`; `support` takes the support path, see [Support role](../contributing/rounds.md#support-role)). On main it runs `rota init`, then asks the main choices on a terminal (where the issues live, isolation, merge strategy, dispatch, autonomy, review, QA), then optional ones: the worker harness (`round.harnesses`), the orchestrator harness (`orchestrator.harness`), the base branch (`git.baseBranch`) and the test commands (`test.fast`, `test.full`). Skip one and the key stays unset. Where the repo gives a signal (go.mod, CI files, the origin host, harnesses on PATH), the question suggests that value and shows where it was read. `--yes` takes the defaults that `--list` shows; `--list` prints the questions with each default, suggestion and its evidence.
- **`rota init`** writes `.rota/config.json` on first setup, fills any missing required project keys with their defaults on later runs, and stamps `rota.version`. It writes no machine or taste key, so those come from the global config or the defaults. It never overwrites a value you set.
- **`rota config show`** and **`rota config set`** read and change keys later. `rota config show --json` adds each key's `type`, `group`, `desc` and `choices`.

`rota setup --list` (or `rota --json setup --list`) prints the questions setup asks now, with their choices, defaults and suggestions. It is the one maintained list; this page does not copy it. The key tables below carry each key's default.

## rota config invocation shapes

`rota config` takes positional arguments:

| Shape | Behavior |
|-------|----------|
| `rota config show` | Prints every key, value, source layer (`local`, `project`, `global` or `default`) and scope. |
| `rota config show <key>` | Prints one key. |
| `rota config set <key> <value>` | Writes the layer the key's scope names: `.rota/config.local.json` for a machine key, `.rota/config.json` for a project or taste key. `--local`, `--project` and `--global` pick the layer instead. |

Values for list and object keys are JSON (`rota config set test.full '["go test ./..."]'`). A bare command for a list key is refused with a JSON-list example. A key outside the schema or a value of the wrong type exits 2 and nothing is written. An enum value outside its choices is refused on write (exit 2, nothing written), except for the four enums whose readers accept more (`work.isolation`, `work.mergeStrategy`, `round.dispatch`, `qa.gate`); an empty string clears an enum whose default is empty. `rota config set --global round.role` is refused: the role belongs in `.rota/config.local.json`, since the global layer merges into every project; `rota config check` flags a missing required key, a key the schema does not know, a stored value of the wrong type (naming its key, expected type and layer), an `autonomy.level` outside `off`, `roundtrip` and `auto`, and a legacy `refactor.verifyCommands` that still holds commands while `test.full` is empty.

## Autonomy

Manual gates and `ship.mergeApproval` hold at every level. `autonomy.level: "loop"` was removed; `rota config check` fails on it and on any value other than `off`, `roundtrip` and `auto`. Before 0.21.0, `auto` meant one-hop chaining: `rota config fill` rewrites an `auto` in a config stamped older than 0.21.0 (and in a global config whose `config.version` stamp file is missing or older) to `roundtrip` once (see [Removed keys](#removed-keys) for `round.autopilot`). See [Autonomy](../usage/autonomy.md).

{{KEYS}}
## Removed keys

`issues.filterMineOnly`, `issues.providers.github` and `issues.providers.gitlab` were seeded by older `rota init` runs but nothing ever read them (use `issues.source` and `forge.provider`). `round.autopilot` was retired in 0.21.0: `autonomy.level: "auto"` turns the round autopilot on, and `rota config fill` deletes the key from `.rota/config.json` and `.rota/config.local.json`, saying so when it was `true`. `rota config check` lists any still in `.rota/config.json` as `removed` with a hint and does not fail on them; `rota config fill` deletes them. `rota config set` refuses them as unknown keys.

## Legacy keys

`backlog.backend` and `issues.provider` were replaced by `issues.source` (where the issues live) and `forge.provider` (where code lands). `rota migrate source` rewrites them: `backlog.backend: file` becomes `issues.source: file`; `backlog.backend: issues` plus `issues.provider` becomes `issues.source: <provider>`, with `auto` read from the origin remote; an explicit provider the origin would miss also becomes `forge.provider`. It removes both keys and a second run changes nothing. `rota config fill` and `rota update` run the same migration. While a config still holds the legacy keys they keep deciding, so an upgraded project never flips to the file source, and `rota config check` lists them as `legacy`. An umbrella whose sub-repos sit on different hosts migrates to `issues.source: forge` (each sub-repo on its own forge). When `issues.provider` is `auto` and the origin names neither GitHub nor GitLab, the keys stay until you set `issues.source` by hand.

## Validation rules

- **`rota config set`** checks that the key is in the schema and its value has the declared JSON type (JSON when it parses, else a string). Lists and objects require JSON; integers require a whole number; `orchestrator.escalateIssue` takes a whole number or a tracker key like `PROJ-123`. The round.roster list must contain at least one unique name after trimming entries and dropping blanks; round.support may be empty but cannot be main. Both use lowercase letters, digits and hyphens, starting with a letter, and are checked before writing. Key-specific path, enum and range rules still apply; `ship.review` also accepts its documented boolean and object forms.
- **Enums without a reader check.** `models.*` (`opus`, `sonnet` or `haiku`), `work.isolation` (`branch` or `worktree`) and `work.mergeStrategy` (`direct` or `pr`) have no choice validation; their values must still be strings. The skills and the launch command read them as plain strings, so a bad value surfaces as that skill's or the model's failure. `rota config check` reports missing keys and stored type mismatches in every config layer, an `autonomy.level` that is not `off`, `roundtrip` or `auto`, or a `refactor.verifyCommands` that still holds commands `test.full` lacks (run `rota config fill` to move them).
- **Checked where a verb reads them.** A bad value exits 70 (`rota round` verbs for the `round.*` keys, `rota keepalive` for the `orchestrator.switchOnUsage` and `orchestrator.usageThreshold` keys, and any verb that reads `issues.source` or `forge.provider`). The checks are these: booleans take `true` or `false`; integers must be in the minimum-to-maximum range stated in the key's description; `round.scope` and `limits.mode` take their listed enums; `round.roster` entries are unique lowercase names. A bad stored `limits.mode`, `limits.resumePrompt`, `orchestrator.escalateIssue` or `orchestrator.restartPrompt` exits 5 instead for `rota limit watch` and `rota keepalive run`, and `config set` refuses a bad `limits.mode`. `ship.mergeApproval` is also checked at read time, but a bad value there exits 2.

For the full per-key behavior (defaults, value semantics, and how each setting affects skill execution), see [`usage/configuration.md`](../usage/configuration.md).
