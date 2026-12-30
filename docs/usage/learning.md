# Learning

`/rota-learn` pulls durable knowledge out of a session and writes it to
`KNOWLEDGE.md` so future runs don't rediscover the same gotchas.

## /rota-learn

`/rota-learn` scans the current session, extracts non-obvious knowledge, groups
the entries by topic, and writes them to [`.rota/KNOWLEDGE.md`](../reference/rota-folder.md). After writing, it
updates the managed `rota-knowledge` block in the project instructions file (`AGENTS.md`) so the topic list stays
in sync. [`/rota-work`](running-work.md) reads that index to decide when the current task should
consult `KNOWLEDGE.md`.

With an [external knowledge base](external-knowledge.md) configured, `/rota-learn` also sorts each learning: project-specific ones stay in `KNOWLEDGE.md`, general platform or technology ones go to the shared repo. It states the call per learning in one line. Without the `knowledge.external` key it behaves as described here.

## What gets captured (and what doesn't)

**Captured:**

- Gotchas: non-obvious failure modes
- Conventions: project-specific patterns that aren't obvious from reading code
- Constraints: invariants, compatibility rules
- Debugging insights: root causes for bugs that took effort to track down
- Decisions with rationale
- Tool quirks

**Not captured:**

- Things already documented in code or README
- Transient session state
- Obvious facts derivable from the codebase
- Restatements of framework docs
- Personal preferences

## How `KNOWLEDGE.md` is organized

Entries are grouped under short topic headings such as `Build & Tooling`,
`Testing`, or `Networking`. Within each topic, the newest bullets sit at the
top. New entries carry an HTML-comment date stamp (`<!-- YYYY-MM-DD -->`) so
you can tell at a glance how fresh a piece of knowledge is.

`rota knowledge rename-topic --from <old> --to <new>` renames the real topic
heading and carries its tier and hit metadata to the new name. Headings inside
backtick or tilde code fences are examples and stay unchanged. A source heading
that appears only inside a fence is treated as missing.

In **umbrella mode**, `KNOWLEDGE.md` is hybrid: cross-repo learnings live in
the umbrella `.rota/KNOWLEDGE.md`, repo-local ones in
`.rota/knowledge/<name>/KNOWLEDGE.md`. `/rota-learn` (and `--term` Glossary
entries) routes to the scope resolved from cwd or an explicit `--repo`; at
the umbrella root it asks once whether a learning is umbrella-shared or
sub-repo-scoped. DECISIONS stays umbrella-only. Single-repo projects are
unaffected. Full model: [`references/persistence-skills.md`](../../skills/references/persistence-skills.md#umbrella-scoping).

## Recall before editing

With `rota hook install`, Claude Code's Edit and Write tools receive matching
knowledge and active decisions before the tool runs, once per entry per session.
Add file scopes to a project learning with repeatable `--path` flags:

```sh
rota knowledge add --topic Architecture --title "Storage seam" --body-file tip.txt --path 'internal/storage/**/*.go' --path 'cmd/server/*.go'
```

This writes `<!-- paths: ["internal/storage/**/*.go","cmd/server/*.go"] -->`
before the bullet's date stamp. `/rota-decide` can put the same optional comment
inside a decision entry. Existing query verbs preserve it; use `knowledge replace`
to change a learning's field. Decisions keep their existing skill write flow.

Globs use slash-separated paths relative to the project root, or the registered
repo root for repo-local knowledge. `*`, `?` and character classes match within a
path segment; a `**` segment spans zero or more directories. A glob with no leading `/`, no
braces, no empty segment (one trailing `/` for a directory is fine) and no `**` embedded in a
segment is valid; `knowledge add` refuses any other (exit 2), so list each brace alternative as its
own `--path`. A trailing `/` acts like `/**`: `internal/storage/` covers files directly
inside that directory and in nested directories. A bare `internal/storage` stays an
exact path and does not cover its files. No scope means topic
consult only. Deprecated learnings and retired or superseded decisions are skipped.
A knowledge or decisions file that cannot be read hides only its own entries. When
a scope's tiers cannot be read (an unparsable `knowledge-tier.json`, for example),
its matching learnings are skipped, because one may be deprecated; decisions,
glossary terms and other scopes are still recalled.
External knowledge has no project path scope. Re-run `rota hook install` to update
an older Bash-only installation; `rota hook uninstall` removes the marked hook.

## Promotion lifecycle

`KNOWLEDGE.md` bullets carry a tier (`provisional`, `confirmed`, or `deprecated`) tracked in a sidecar (`.rota/knowledge-tier.json`) along with a hit counter. Tiers separate "we wrote this down once" from "we've validated this repeatedly in real cycles."

| Tier | Meaning |
|------|---------|
| `provisional` | Default for new bullets. Same advisory weight as before, but not yet load-bearing. |
| `confirmed` | Promoted after `learn.promoteThreshold` clean hits (default 3) or manually via `/rota-learn --promote`. |
| `deprecated` | Manually marked stale via `/rota-learn --deprecate`, or auto-flagged for review when a contradiction lands. |

### Hit tracking

Every time [`/rota-work`](running-work.md) or `/rota-review` consults a bullet and the consuming step actually uses it (not just reads past it), the bullet's hit counter increments via `rota knowledge hit`. Hits accumulate across sessions; the counter is durable. Hits from a linked worktree go to the main checkout's buffer, so they stay when the worktree is removed; run `rota knowledge tier fold` in the main checkout (a linked worktree refuses it). The fold drops a hit whose bullet is not in `KNOWLEDGE.md`, for example after a pull that removed or retitled it, and prints how many it dropped.

At the `learn.promoteThreshold` mark, a `provisional` bullet auto-promotes to `confirmed`. Auto-promotion is skipped only when the bullet has a pending contradiction; it stays blocked until you resolve it. The threshold is 1 or more: `config set` refuses `0`, and a `0` written by hand falls back to the default `3`.

See [`learn.promoteThreshold`](configuration.md#learnpromotethreshold) for tuning.

### Contradiction queue

When `/rota-work` or `/rota-review` consumes a `confirmed` bullet and observes behavior that contradicts it (the rule said X, the code or test shows ¬X), the bullet lands in `.rota/knowledge-contradictions.json` rather than getting silently demoted. Mid-cycle is the wrong moment to commit to a demotion: the contradiction might be the bug under investigation, not a stale truth.

`/rota-learn` reads the queue at the start of a session and prompts for each pending entry:

1. *Demote (Recommended)*: flips the bullet to `deprecated`.
2. *Keep, false positive*: leaves the tier unchanged.
3. *Defer to next session*: leaves the tier unchanged and keeps the entry queued.

Each demoted or kept entry is cleared from the queue as it is handled. Deferred entries stay, so the next session asks again.

Renaming a topic, moving a bullet with `knowledge rename-topic --title`, or changing its title with `knowledge replace` carries pending contradictions to the new identity. The concern keeps blocking automatic promotion until you explicitly resolve it. In an umbrella project the queue covers every scope. If the umbrella or another sub-repo still holds the old topic and title, the concern stays there too, and the bullet you edited gets its own copy under the new identity.

### Manual lifecycle flags

Three explicit flags bypass the heuristic flow when you already know what you want:

- `/rota-learn --promote <topic> "<title>"`: sets the bullet to `confirmed` without waiting for hits. Use for a brand-new lesson you trust on the strength of the session that produced it.
- `/rota-learn --deprecate <topic> "<title>"`: marks `deprecated`. Manual deprecations do NOT touch the contradiction queue. That queue is for heuristic candidates only.
- `/rota-learn --amend <topic> "<title>"`: rewrites the body of one bullet while preserving its tier and hits. Use when you want sharper wording without resetting the validation history.

All three operate on `(topic, title)` pairs. `rota knowledge tier get` and `tier set` match the title as `knowledge hit` does: case and surrounding space are ignored, and a title that names no bullet under the topic is refused (exit 3). The tier sidecar is the source of truth for the lifecycle state. `KNOWLEDGE.md` itself stays human-readable without tier annotations.

Local hits are ordered with bullet edits. An accepted hit follows its bullet through a topic move or title change, and removing the bullet discards its hits; reusing that identity starts with no inherited hits. A manual tier override applies after older accepted hits, so a delayed hit cannot undo it. Hits naming an identity that has already changed are refused. This order holds for edits in the main checkout. An edit in a linked worktree does not touch the shared buffer: after a retitle or topic move made there reaches the main checkout, the next fold drops the hits still buffered under the old title. To keep them, fold in the main checkout and bring the committed sidecar into the branch before the edit. Setting a bullet to `provisional` in a linked worktree is refused (exit 4) while hits for it are buffered, because they would promote it again; set the tier in the main checkout.

### Tier identity and legacy repair

Topic and title names may contain `::`. New sidecar writes use schema version 2:
each `entries` key joins the unpadded URL-safe base64 of the topic and title
with a period. This keeps `(A::B, C)` separate from `(A, B::C)` through tier
updates, hit folding, moves, renames and deletion. Glossary remains untiered.

Version 1 sidecars (including files without a version) remain readable. A
legacy key with exactly one possible `::` split keeps its tier, hits, date and
unknown fields. Reads convert it only in memory; the next successful write
saves version 2. Entry order and unknown document fields are preserved. If a version 1 file
already has an extension field named `legacyEntries`, reads still work, but
writes require preserving that field under another name to avoid overwriting it.

A legacy key such as `A::B::C` could belong to either `(A, B::C)` or `(A::B, C)`.
Rota refuses operations that need that key's tier and names every possible
owner in the diagnostic. It leaves the sidecar bytes unchanged on refusal;
unrelated keys and topic queries continue to work. A complete tier list needs
all records, so it refuses until the ambiguity is repaired. Hit folding applies
every hit with an unambiguous owner and keeps ambiguous-owner hits buffered;
a later fold applies them after repair. Unrelated tier writes succeed and retain
unresolved records under `legacyEntries` in version 2.

To repair an ambiguous record:

1. Stop writers and back up the sidecar. Use the knowledge file and Git history
   to determine which bullet owned the metadata. The flattened key alone cannot
   recover ownership; do not assign the same record to every possible owner.
2. In a version 2 file, move the entire record from `legacyEntries` to `entries`,
   using the chosen pair's encoded key, and remove the old legacy key. Keep
   unknown record fields. If the file is still version 1, convert each
   unambiguous key to this encoding, move unresolved keys to `legacyEntries`,
   and set `version` to `2`, retaining other document fields.
3. Read the chosen pair with `rota knowledge tier get --topic "A::B" --title C`
   and query both topics to check that only the intended bullet is filtered.

For example, the key for topic `A::B` and title `C` is `QTo6Qg.Qw`.
To calculate a key for other names:

```python
import base64

def component(name):
    return base64.urlsafe_b64encode(name.encode("utf-8")).decode("ascii").rstrip("=")

print(component("A::B") + "." + component("C"))
```

The first successful upgraded write is a one-way format change. Older rota
fails every knowledge read against a version 2 sidecar with
`schema version mismatch — expected 1, got 2`. The sidecar is tracked and shared:
upgrade every machine sharing it **before the first upgraded write**, including
read-only users. This applies to `.rota/knowledge-tier.json` and repo-local
`.rota/knowledge/<name>/knowledge-tier.json` sidecars. Rota creates no backup.

To return to an older rota, stop writers on every machine and coordinate a Git
rollback of each affected sidecar. Replace `PRE_UPGRADE_COMMIT` below with a
commit where the sidecar still used version 1:

```sh
git restore --source=PRE_UPGRADE_COMMIT -- .rota/knowledge-tier.json
git add -- .rota/knowledge-tier.json
git commit -m "Restore version 1 knowledge tier metadata"
git push
```

For repo-local metadata, use `.rota/knowledge/<name>/knowledge-tier.json` in
those commands. Have every machine pull the rollback before resuming older
rota, and prevent upgraded writers from converting it again. This loses all
tier, hit and `lastSeen` changes after the restored commit. Newer bullets have
no tracked metadata and are treated as provisional. Restoring metadata does
not revert `KNOWLEDGE.md`; names containing `::` remain incompatible with the
old encoding and must be resolved separately before using older rota.

### Retrospective: `--retro [<session-id|path>]`

`/rota-learn --retro` looks at the session's mistakes instead of its discoveries. It reads the newest session transcript for this worktree, or the one you name with `--retro <session-id|path>` (Claude Code under `~/.claude/projects/`, Codex under `~/.codex/sessions/`) and cites the line or entry for each repeated-work, ignored-plan or skipped-step mistake; one with no citable evidence is marked unverified, not filed. With no transcript it falls back to session memory and recent commits and says so. It sorts each into one of five classes: a **guardrail** (lint, test, hook or CI check), a **written standard** (a `KNOWLEDGE.md` bullet or a decision), a **navigation pointer** (a map entry or an `AGENTS.md` line), a **tool-economy fix** or an **information-access** gap (logs not captured, no read-only service access; filed as an item like a guardrail). Guardrail candidates are filed as items with `rota item create` and never built in the same run. The retro also lists bullets that look like no-ops (never hit, or restating code) as removal candidates. It does not delete or deprecate them; you decide, then use `--deprecate`. It also audits `AGENTS.md`, `CLAUDE.md` and your global instructions, reporting lines that restate code or docs, dead lines and file size without editing them, and reports a repo whose check command runs in no CI workflow or hook as a no-guardrail finding.

## When to invoke

Invoke `/rota-learn` after a session that surfaced discoveries: two or more
gotchas resolved in a cycle, a broad change touching many files, or a hard bug
whose root cause wasn't obvious. Skip it for single-item fixes and mechanical
changes where nothing worth re-using was learned.

Skills nudge or auto-invoke `/rota-learn` depending on your
[autonomy](autonomy.md) level. With `off` you get a one-line nudge; with `roundtrip` or `auto`,
`/rota-ship` runs it after integrating. `/rota-work` only nudges.

## Verification

`learn.verify` in `.rota/config.json` controls a second-opinion pass, off by
default. Set it to `true`, or pass `--strict` for one run, and `/rota-learn` dispatches a fresh Opus subagent that cold-reads `KNOWLEDGE.md` and the
managed index block (no session context) and judges each new bullet on five
criteria: durable (not ephemeral), sharp (concrete claim, not vague),
non-obvious, correctly topic'd, and non-duplicate. On `PASS_WITH_NOTES` the
skill rewords weak bullets, removes duplicates and moves wrong-topic bullets;
on `FAIL` it removes the new entries and reports why.

| Value | Behavior |
|-------|----------|
| `true` or `--strict` | After writing, run the verifier. Catches weak, duplicate, or wrong-topic entries before they accrete. Adds one Opus roundtrip per `/rota-learn` call. |
| `false` (default) | Skip the verifier. `/rota-learn` writes and reports immediately. Faster and cheaper. |

See [configuration](configuration.md) for the full `learn.verify` setting.

## CLAUDE.md integration

Each run, `/rota-learn` rewrites the managed `rota-knowledge` block in the project instructions file (`AGENTS.md` when present, else `CLAUDE.md`) to match the topic headings in `KNOWLEDGE.md`.

If a knowledge or decisions source cannot be read, `rota block` reports the source path and leaves the instructions file unchanged. A missing source still produces an empty topic list.

## Knowledge vs decisions

If you find yourself wanting to write *"we will never X"* or *"X is forbidden in
this codebase,"* that belongs in a [decision](decisions.md). Knowledge is
advisory ("remember this if relevant"). Decisions are hard boundaries that FAIL
review when violated. Use `/rota-decide` for the latter. It captures
rule + why + forbids + permits and is consulted as a constraint by `/rota-work`,
[`/rota-debug`](debugging.md), [`/rota-plan`](vision-and-plans.md), [`/rota-refactor`](../skills/rota-refactor.md), [`/rota-review`](review-and-ship.md), and [`/rota-vision`](vision-and-plans.md).

## See also

- Sibling persistence skill: [`docs/usage/decisions.md`](decisions.md)
