---
subsystem: knowledge-and-map
summary: project knowledge, decisions and glossary files, the external knowledge repo, topic-name matching, the subsystem map and QA indexes, staleness listing and the shared frontmatter parser
touched: 2026-12-11
last_mapped_commit: 9b27c435049fc360bfe9b2a11764a9c22d0c0d61
---

## Purpose

Reads and writes the tracked `.rota/` text stores that hold durable project memory: topic bullets in `KNOWLEDGE.md`, decisions, the glossary, `.rota/map/` and `.rota/qa/` files, plus the shared external knowledge repo. `topicmatch` holds the three rules that map a requested topic name to stored topics. `stale` lists entries gone stale across the backlog, knowledge and map. `frontmatter` is the one parser of the flat `---` header those files use.

Depends on (by map file): foundations (fsio, git, jsonx, pystr, stamp, strutil, bulletfmt, bulletedit, pathglob), config-and-setup (config, repos, rotatree, toolver). Also imports backlog-items (`section`, `backlog`) and cli-dispatch (`exitmap`, from `stale`). Used by cli-dispatch, config-and-setup (initproj, migrate) and doctor-and-reap (doctor).

## Entry points
- internal/knowledge/scope.go:30 — `Store`: locates the knowledge files of one project (root plus sub-repo map)
- internal/knowledge/query.go:25 — `Store.Query`: topic read by scope with tier filtering
- internal/knowledge/ops.go:73 — `Store.Add`: write a bullet (title, body, date, sha, paths); sibling verbs `Amend` :161, `RenameTopic` :287, `Replace` :427, `Remove` :461
- internal/extknowledge/fresh.go:129 — `Clone.Freshen`: bounded fetch and fast-forward before a read
- internal/extknowledge/read.go:197 — `Clone.QueryWith`: read external topics; write side is `Clone.Add` at write.go:73
- internal/topicmatch/topicmatch.go:29 — `Headings`; `ReadIndex` :72, `WriteIndex` :94, `Slugify` :14
- internal/mapqa/mapqa.go:39 — `Query`: bodies of named `.rota/map` or `.rota/qa` files; `Stats` at :211
- internal/stale/stale.go:73 — `FindReport`: stale entries (the knowledge kind reads the `knowledgeFile` the caller passes, so a sub-repo scope is reported) by kind (`Kinds` at :24: `map`, `knowledge`, `todo`) and the count of skipped undated todo items
- internal/frontmatter/frontmatter.go:53 — `Parse`: frontmatter map, list keys and body; `Fence` at :28, `SetField` at :126

## Key files / dirs
- `internal/knowledge/` — `scope.go` (Store, `Umbrella`, `ErrScope`), `query.go`, `ops.go` (Add, Amend, RenameTopic, Replace, Remove, run through `bulletedit`; a rename target is checked by `checkMoveTarget`, and Replace drops the tier record of a removed title), `localtopic.go` (`localTopic`: one `## topic` section open under the markdown lock as a `bulletedit.Target`; its `Commit` writes the file and re-keys the tier sidecar, buffered hits and contradiction queue), `paths.go` (path-scoped bullets, matched with `pathglob.Match`), `tier.go` (sidecar, tiers provisional/confirmed/deprecated), `bullet.go` (on `bulletfmt`; a wrapped bullet needs its whole stamp on one line, and queried bullets are filtered by their whole span; title lookups go through `bulletfmt.ResolveTitle`, and `Stats` counts bullets with `bulletfmt.Count`), `hit.go` (`rekeyContradictions` keeps pending contradiction-queue entries through an identity edit) and `hitbuffer.go` (gitignored `knowledge-hits.jsonl`), `decisions.go`/`decisionwrite.go`/`decisionentry.go`, `glossary.go` (term names validated before write), `block.go`, `instructions.go` with `skills_block.md` (written through `fsio.WriteProjectFile`, so a project link that leaves the project is refused), `which.go`
- `internal/extknowledge/` — external repo (`README.md`, `topics/<slug>.md`, `rota-knowledge.json`): `read.go`, `write.go` (`Add` runs `bulletedit.Add` on an `addTarget`: existing file, new subtopic or new topic), `edit.go` (Remove, Replace; edits run through `bulletedit`, and `Hit` goes through `bulletedit.Hit`), `split.go` (a split keeps topic prose and blank lines; `Add` checks a title across the split topic family), `fresh.go`, `hits.go` (per-machine log in the state dir, under `fsio.Locked`; `rekeyHits` moves a retitled bullet's rows), `state.go`, `stats.go`, `lifecycle.go`, `migrate.go`, `bullet.go`, `extknowledge.go`
- `internal/topicmatch/` — `topicmatch.go`: heading, read-index and write-index matching; used by `knowledge` (`query.go`, `decisions.go`) and extknowledge read/write
- `internal/mapqa/` — `mapqa.go`: per-name reads, managed index blocks (both indexes list files through `entriesIn`) (`MapIndexBlock`, `QAIndexBlock`, `WriteIndex`), size stats (`Stats`) and stale/cap notes (`StaleNote`, `CapNote`)
- `internal/stale/` — `stale.go`: `Kinds`, `FindReport`, `TodoSource`; a knowledge file git cannot blame (untracked) yields none, a blame that fails to run is an error
- `internal/frontmatter/` — `frontmatter.go`: `Parse`, `Str`, `UpdateField`, `SetField`; `render.go`: `Render` (fields back to a frontmatter block)

## Stack
Go 1.22, standard library; markdown and JSON files on disk. `extknowledge` shells out to git through `proc`/`git`. Dates through `stamp.ParseDate`.

## Conventions specific here
- Invariants: `frontmatter` understands only `key: value` and inline lists `key: [a, b]` between `---` lines (no nesting, no quoting); file formats stay byte-compatible with the earlier Python helpers.
- Topic-name matching differs on purpose by operation and store (headings, read index, write index); each rule is one named function in `topicmatch`.
- A knowledge hit appends a JSON line to the gitignored `knowledge-hits.jsonl` instead of rewriting the tier sidecar; `rota knowledge tier fold` applies the buffer.
- Identity edits (`RenameTopic`, `Amend` with a retier) fold buffered hits, write the markdown and re-key the tier sidecar and the pending contradiction queue inside one `rekeyContradictions` pass; a hit locks the markdown owner and then the hit buffer (`lockFiles`), the same order as those edits.
- Glossary terms are canonical names and are never tiered (`GlossaryTopic`).
- `Freshen` never resets: a dirty or diverged clone or an unreachable remote returns a one-line warning and the caller reads what is on disk. Hits for the external clone live in the state dir, never in the clone.
- A source that exists but cannot be read or parsed (knowledge block, map/QA files, external topic files) returns `fsio.Unreadable(err)`, which the CLI exits 5 for; a topic indexed but not yet written is skipped, any other unreadable file is an error. `extknowledge` has one topic traversal (`Clone.walk`, walk.go:41) behind both query and match.
- Scope errors wrap `ErrScope` so callers map them to the resolution exit code.
- The map and QA index blocks are written with `section.UpsertManaged` (`mapqa.WriteIndex`).

## Test commands
- `go test ./internal/knowledge/ ./internal/extknowledge/ ./internal/topicmatch/ ./internal/mapqa/ ./internal/stale/ ./internal/frontmatter/`
- CLI surface: `go test ./internal/cli/ -run 'Knowledge|Map|Stale'`

## Concerns
- `knowledge` and `extknowledge` both implement topic query, add and hit with different storage; changes to bullet format touch both (shared rendering now in `bulletfmt`).
- `stale.FindReport` kind `todo` lists open items through the caller-supplied `TodoSource` (stale.go:52; any `backlog.Backend` satisfies it), so staleness follows the backend the project selected, issue tracker included; a nil source lists none. Items without a usable Captured date are skipped, and `FindReport` counts them in `SkippedUndated`.
