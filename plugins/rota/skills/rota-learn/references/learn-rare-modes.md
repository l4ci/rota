# rota-learn rare modes

`/rota-learn` loads this file only when the args carry one of the manual flags below, or at session end when the contradiction queue is non-empty. The default capture flow never needs it.

## Contents

- Manual flags
  - `--retro`
  - `--external-review`
  - `--term <name>`
  - `--promote <topic> "<title>"`
  - `--deprecate <topic> "<title>"`
  - `--amend <topic> "<title>"`
  - `--remove <topic> "<title>"`
- Process contradiction candidates

## Manual flags

Each flag skips discovery (Steps 2 to 7 of the skill) and exits after its one report line.

### `--retro [<session-id|path>]`

Turns the session's mistakes into the right artifact, not a knowledge bullet by default. Mechanical mistakes become deterministic checks; judgement calls become written standards.

**1. Collect mistakes.** Locate the current session transcript and read it: Claude Code keeps JSONL files under `~/.claude/projects/<project-dir>/` (or `$CLAUDE_CONFIG_DIR/projects/` when set), Codex under `~/.codex/sessions/`. With an argument, `<session-id|path>` selects the transcript: a path is read as given, a session id matches the JSONL file name (or the id inside it) under the directories above; an argument that matches no file is reported in one line and stops, never falling back to another transcript. With no argument, pick the newest file whose cwd matches this worktree. If none is found, say so in one line (`No transcript found; retro runs from session memory and recent commits.`) and fall back to session memory plus recent commits. Scan it for: user corrections, reverted or redone work, failed gates or tests that a check would have caught, wrong-file or wrong-tree edits, and wasted tool calls. One line per mistake: what went wrong, what would have prevented it.

Every repeated-work, ignored-plan or skipped-step mistake must cite transcript evidence (file plus line or entry number) before it is classified or filed. A mistake with no citable evidence is dropped, or listed as `unverified` in the report and never filed as a guardrail. With no transcript, no mistake can cite one: mark those `unverified` too. No mistakes: say so and stop.

**2. Classify each mistake** into exactly one class:

| Class | Fits when | Destination |
|---|---|---|
| Guardrail | A machine can detect it (lint, test, hook, CI or smoke check) | A new item (below). Never implemented inline. |
| Written standard | Needs judgement; no mechanical check exists | `rota knowledge add` (Step 5 of the skill), or `/rota-decide` when it is a hard boundary |
| Navigation pointer | The agent looked in the wrong place or missed a file | A `rota map` entry or a line in `AGENTS.md`/`CLAUDE.md` |
| Tool-economy fix | A tool or command was used wastefully (full suite per task, broad search, repeated reads) | A skill or brief edit, or a config default; file an item when it spans files |
| Information access | The agent lacked a signal it needed (dev-server or test logs not captured, no read-only access to a service, an unreadable error source) | A new item, like a guardrail (tee the logs to a file, add read-only access). Never implemented inline. |

When a mistake is both mechanical and judgement-heavy, prefer the guardrail: a check cannot be forgotten.

**3. File guardrails.** One item per guardrail or information-access candidate:

```bash
printf '%s' "$BODY" | rota item create --kind tasks --title "<check> guards against <mistake>" --desc "<one line>" --body-file -
```

The body names the mistake (or the missing signal), quotes its transcript citation (file and line or entry number), the check that would catch it, and where it would run (lint, test, hook, CI). Dedup against open items first (`rota backlog list`). Do not write the check in this run.

**4. Write the rest.** Written standards, navigation pointers and tool-economy fixes that need no new item go through their normal verbs. Apply the skill's *Skip* list from Step 2: no restating code, no transient state.

**5. Flag no-op bullets.** Run `rota knowledge tier list --json` and read `data.entries`. Candidates: entries with `hits: 0` and a `lastSeen` older than 30 days, and bullets whose body only restates code or docs (read the bullet via `rota knowledge query "<topic>"` to judge). List them as removal candidates with the reason. **Never delete, deprecate or edit them**: removal is the user's call (`/rota-learn --deprecate` once they agree).

**5b. Audit steering files (report only).** Read `AGENTS.md`, `CLAUDE.md` and the user-global instructions file (`~/.claude/CLAUDE.md` or `$CLAUDE_CONFIG_DIR/CLAUDE.md`). They load every turn, so list: lines that restate code or docs (the agent can read the source instead), dead lines (naming a file, flag or command that no longer exists; check with `ls` or `grep`), and each file's size in lines. Never edit them: the user decides.

**5c. Check for guardrails that do not exist.** Read the repo's own check command first (`rota config show test`, the Makefile, `package.json` scripts, `test/gate.sh` or equivalent). Then look for a CI workflow (`.github/workflows/`, `.gitlab-ci.yml`) and a pre-commit hook (`.githooks/`, `.pre-commit-config.yaml`, `.husky/`, `core.hooksPath`). If the repo has a check command but neither runs it, report a **no-guardrail finding** and file one guardrail item for it, even with no observed mistake. If the repo has no check command, say that and file nothing. If one exists, report nothing.

**6. Report** one compact block:

```
Retro: 5 mistakes
  Guardrail (2): filed #301, #302
  Standard (1): Build & Tooling :: <title>
  Navigation (1): AGENTS.md line added
  Tool economy (1): filed #303
  Information access (1): filed #304
No-op bullet candidates (not touched): 2
  <topic> :: <title> — 0 hits since <date>
Steering files (not touched): AGENTS.md 212 lines, CLAUDE.md 4 lines
  AGENTS.md:57 restates code (<one-line reason>)
No guardrail: check command `bash test/gate.sh` runs in no CI workflow or hook; filed #305
```


### `--external-review`

Maintenance pass over the external knowledge base (`knowledge.external`). With the key unset, say so and exit. Nothing here writes until the maintainer says yes: **ask before every `rota knowledge split`, whatever `autonomy.level` says.** The `autonomy.level` dial ([`references/autonomy.md`](autonomy.md)) does not apply here: a split rewrites a whole topic across files, so it is never auto-approved.

1. Measure: `rota knowledge stats --external --json`. A topic is oversized when `rota doctor` names it under `external knowledge size` (past `knowledge.externalMaxBullets` or `knowledge.externalMaxBytes`); a subtopic or `stray` entry counts as its own topic. None oversized and no stray: report `External base is within limits`, then go to step 6.
2. Draft a plan per oversized flat topic. Read it with `rota knowledge query --external "<topic>"`, group its bullets by theme into 3 to 7 subtopics, and write `plan.json` in a scratch directory:

   ```json
   {"subtopics": [{"name": "Networking", "hook": "multiplayer, RPCs, lobbies", "titles": ["RPC authority", "Lobby code"]}]}
   ```

   `name` is the short name (the verb prefixes the topic: `Godot: Networking`); `hook` is one short line for the sub-index; `titles` are the exact bold titles of the bullets that move. Bullets you leave out stay in the topic's README. A topic that is already split but still oversized gets a plan that moves more README bullets or adds subtopics; never plan a split of a subtopic.
3. Fold strays: `stats` shows `stray: true` for a flat file an older rota left beside a split topic. Folding needs no plan (`rota knowledge split --external --topic "<topic>"`); name the stray in the report.
4. Show the maintainer, per topic, the subtopics with their hooks and bullet titles, and any stray to fold. Ask once per topic: split as drafted, adjust, or skip. Edit `plan.json` on an adjustment and show it again.
5. On a yes, run `rota knowledge split --external --topic "<topic>" --plan <plan.json>`. It validates the whole plan first (exit 2 or 3 names the problem; fix the plan and ask again), keeps every bullet line, commits once and lands by the repo's policy. A rerun of the same plan is `changed: false`. Exit 4 means a dirty or diverged clone or a stray bullet that conflicts with one in the folder: report it and move on.

6. Prune candidates. In the `stats --external --json` output, each topic's `items` carry `title`, `date` (the stamp's date), `hits` and `lastHit`, counted on this machine only. List a bullet as a candidate when it has `hits: 0` and its `date` is more than 30 days old (a bullet with no date counts as old), and list near-duplicates: bullets in one topic family whose titles or bodies say the same thing (read the topic to judge). Show each with its reason (`0 hits, stamped 2026-08-01` or `near-duplicate of "<title>"`). A bullet with 0 hits here may be used on another machine: say so, and never remove, amend or merge one without the maintainer's yes for that bullet; on a yes use `rota knowledge rm --external --topic "<topic>" --title "<title>"`. Report `Prune candidates: <n>` and one `Removed:` line per yes.

Every machine that writes to the base needs a rota that knows split topics before the first split; say so when the maintainer approves the first one. Report one line per topic:

```
Split: <topic> into <N> subtopics (<left> left in the README)
Folded: <stray file> into <topic> (<n> bullets)
Skipped: <topic>
```

### `--term <name>`

Captures a domain term into the pinned `## Glossary` topic of `.rota/KNOWLEDGE.md`. Admit only project-specific terms: no general programming concepts (cache, retry), no implementation detail (a function or file name).

**Required:** `--def "<text>"` — one-paragraph canonical definition (a single line without `-->`; the verb refuses a line break with exit 4).
**Optional:** `--alias "a,b,c"` (comma-separated synonyms), `--not "x,y"` (near-miss disambiguators), `--touch` (force-bump the date stamp on an existing-term update).

Shell command shape:
```bash
rota glossary write "<name>" --def "<text>" [--alias "a,b"] [--not "x,y"] [--touch]
```

The verb reads the Glossary topic, checks aliases for collisions with other terms, inserts (alphabetically) or updates the entry, and regenerates the managed `<!-- rota-knowledge-start -->` block in the instructions file. Exit 4 on alias collision (`blockedBy: alias-collision`: an alias matches one already attached to a different term in Glossary); on collision, surface the error and stop without writing.

Definitional-signal autowrite: when the user says something like *"by X I mean Y"*, *"let's call this X"*, or *"X means Y"* in a normal session (no `--term` flag), the orchestrator may run this verb inline without `/rota-learn`. The flag is the user-facing entry point; the inline form covers conversational writes.

Report one line:

```
Captured term: <name> in .rota/KNOWLEDGE.md ## Glossary
```


### `--promote <topic> "<title>"`

Sets the bullet's tier to `confirmed`, bypassing the hit-threshold path.

Shell command shape:
```bash
rota knowledge tier set --topic "<topic>" --title "<title>" --tier confirmed
```

`tier set` always writes the new tier (idempotent: promoting an already-confirmed bullet changes nothing). Report one line:

```
Promoted: <topic> :: <title> → confirmed
```


### `--deprecate <topic> "<title>"`

Sets the bullet's tier to `deprecated`.

Shell command shape:
```bash
rota knowledge tier set --topic "<topic>" --title "<title>" --tier deprecated
```

Report one line:

```
Deprecated: <topic> :: <title> → deprecated
```

**Important:** manual deprecations do NOT touch the contradictions queue. Do NOT call `rota knowledge contradiction clear` here: the queue holds heuristic candidates only.


### `--remove <topic> "<title>"`

Deletes the bullet from `.rota/KNOWLEDGE.md` and its entry from `.rota/knowledge-tier.json`. Deprecate keeps the text in the file; remove is for a bullet that no longer earns its lines.

Remove instead of deprecate when the learning is now a tracked issue, or the gap it described is fixed. Deprecate when the text still explains a past decision a reader may hit again.

Shell command shape:
```bash
rota knowledge rm --topic "<topic>" --title "<title>"
```

An unknown topic or title exits 3 and changes nothing, so a second run fails the same way. Report one line:

```
Removed: <topic> :: <title>
```


### `--amend <topic> "<title>"`

Rewrites the body of one bullet while preserving its tier and hits in the sidecar.

`rota knowledge amend` only APPENDS to the bullet body. To correct stale wording in place, use `rota knowledge replace --topic "<topic>" --old "<text>" --new "<text>"`: it swaps an exact substring inside the one bullet that contains it, refuses (exit 4) when the text sits in several bullets, and re-keys the tier entry if the bold title changes. This flow stays append-only.

Flow:
1. Ask the user for the new body suffix:
   - Header: `"Amend bullet"`
   - Question: *"Enter the text to append to `<topic> :: <title>` (appended to the existing body):"*
   - Free-text field (single-line or multi-line).
2. Call:
   ```bash
   printf '%s' "<new body suffix>" | rota knowledge amend --topic "<topic>" --fragment "<unique fragment from existing title>" --mode append --body-file -
   ```
   `--fragment` can be the title text itself (unique by (topic, title)).
3. The sidecar entry stays untouched, so tier and hits are preserved.
4. Read back the current tier and hits via `rota knowledge tier get --topic "<topic>" --title "<title>"` and report:

```
Amended: <topic> :: <title> (tier=<tier>, hits=<hits> preserved)
```


## Process contradiction candidates

Run after the Confirm step of a normal capture.

Read pending contradictions:

```bash
rota knowledge contradiction list --json
```

Read `data.items`. If empty, skip this step silently.

For each candidate `{topic, title, correctionText, loggedAt}`, ask:

- **Header:** `"Demote?"`
- **Question:** *"This learning was implicated by user feedback during the session: `<correctionText>`. Demote `<topic> :: <title>` to `deprecated`?"*
- **Options** (single-select):
  1. *"Demote (Recommended)"* — call `rota knowledge tier set --topic <T> --title <S> --tier deprecated`
  2. *"Keep — false positive"* — leave tier unchanged
  3. *"Defer to next session"* — keep candidate in the queue

Clear each candidate as soon as it is resolved (Demote or Keep), never a deferred one:

```bash
rota knowledge contradiction clear --topic <T> --title <S>
```

A deferred candidate stays in the queue, so `rota knowledge contradiction list` shows it next session. Never run a bare `rota knowledge contradiction clear` here: it empties the whole queue.

Report results in the confirm output as:

```
Cleared N contradictions: <demoted-count> demoted, <kept-count> kept, <deferred-count> deferred (still queued)
```
