---
refs:
  - internal/bulletedit
  - internal/bulletfmt
  - internal/knowledge
  - internal/extknowledge
  - internal/cli/knowledge_external.go
  - internal/cli/knowledge.go
  - internal/cli/decisions.go
---

## A5: knowledge, decisions, glossary, blocks, map, qa

A KNOWLEDGE.md, DECISIONS.md, map, QA or external knowledge file that exists but cannot be read makes the verb that reads it exit 5 with the path in the message; a missing file keeps each verb's own result. In an external clone this also covers a path that is not a regular file or resolves outside the clone. An external write reports the unreadable file even though git also counts it as an uncommitted change. The shared readers decide this (`fsio.ReadUserText`, `knowledge.ReadFile`, the clone's `readRegular`), so callers do not wrap the error themselves.

Knowledge bullet readers treat lines inside backtick or tilde fences (found by the shared `mdfence` scanner; a backtick fence whose info string contains a backtick is not a fence) as literal text. They do not count as bullets, reserve titles for `add`, or receive query annotations. A fence opened on a bullet's indented continuation stays with that bullet through its closing fence, including blank and unindented lines; external `split` moves the whole span. External `replace` refuses a new title held anywhere in the topic family (README, subtopics or stray flat file), ignoring case; a case-only change in place remains allowed.

Every verb that rewrites S's KNOWLEDGE.md (`knowledge add`, `amend`, `replace`, `rm`, `rename-topic`, `glossary write`, `glossary import`) holds the advisory lock on the sibling `KNOWLEDGE.md.lock` for its whole read-modify-write, and takes the `knowledge-tier.json.lock` inside it, never the reverse. `rename-topic`, `replace`, `rm` and `tier set` fold the buffered hits (see `knowledge hit`) under the `KNOWLEDGE.md` lock before they touch the sidecar. N concurrent calls each land their own change (the parallel rename batch in `rota-learn/topic-size.md` relies on it), and the temp file each write renames over the target is unique per call (`<path>.<pid>.<n>.tmp`), per the Writes rule in `cli-conventions.md`. The empty `.lock` stays behind, so a golden that records a writer's changed files lists it. (#895)

Local `knowledge hit` takes that same markdown lock before the hit-buffer lock and holds both through stored-title validation and append. Identity edits therefore fold every accepted older hit before changing its owner: removal cannot leave a late hit that recreates the deleted tier record, renames and retitles carry hits to the surviving owner, and manual tier overrides follow older hits. A hit that reaches validation after its owner changed refuses the old identity. Standalone `tier fold` keeps its buffer-only locking and takes no lock when nothing is buffered.

One repository has one hit buffer per scope, in the main checkout's `.rota/` (a project below the repository top keeps its place there). A linked worktree checks a hit against its own KNOWLEDGE.md and appends to that shared buffer, so the hit outlives the worktree. Without a git repository, or when the main checkout has no `.rota/` for the project, the buffer stays under the project's own root. KNOWLEDGE.md and the sidecar stay per checkout. In a linked worktree `tier fold` refuses, and `rename-topic`, `replace`, `rm` and `tier set` edit only that worktree's files and do not fold: the ordering above holds between commands in the main checkout only. `tier set --tier provisional` there refuses while hits for that bullet are buffered, because they would promote it again on the next read.

### Local tier identity

The Sidecar module owns tuple encoding, decoding and topic membership. New
sidecar writes use schema version 2: `entries` keys are unpadded base64url(topic)
+ `.` + unpadded base64url(title). Version 1 and missing-version files are read
without writes; uniquely split legacy `topic::title` records retain their fields
and order. Ambiguous legacy keys, including overlapping separators such as
`A:::B`, are retained in `legacyEntries` on a successful version 2 write.
Commands needing an ambiguous key refuse with exit 4 (`blockedBy: "ambiguous"`),
its possible owners and a repair diagnostic before changing metadata or markdown. Unrelated keys and queries
remain usable; complete tier listing needs every key and therefore refuses.
Folding applies unambiguous-owner hits and retains ambiguous-owner hits in the
buffer for a later fold after repair, so unrelated tier writes succeed.

The first successful upgraded write converts the tracked, shared sidecar to
version 2. Older rota fails every knowledge read against it with
`schema version mismatch — expected 1, got 2`. Every machine sharing
`.rota/knowledge-tier.json` or `.rota/knowledge/<name>/knowledge-tier.json` must
upgrade before that write. No backup is created. To downgrade, stop all writers,
run `git restore --source=PRE_UPGRADE_COMMIT -- .rota/knowledge-tier.json`
(replace `PRE_UPGRADE_COMMIT` with the last version 1 commit, or use the
repo-local sidecar path), then stage that path, commit and push; all
machines must pull the rollback before older rota resumes. This discards all
tier, hit and `lastSeen` changes after that commit; newer bullets become
untracked/provisional. It does not revert markdown, and delimiter-bearing names
remain incompatible with the old encoding.

Glossary bypasses tier identity as before. See
[legacy repair](../../usage/learning.md#tier-identity-and-legacy-repair).

### External knowledge (`--external`)
note: each external write plan checks all write and deletion destinations before changing its files or creating parent directories. A containment refusal (outside the clone or inside its `.git`) exits 5. Per-file checks repeat before writes and deletions; rollback and empty-directory cleanup skip paths whose containment check fails after the layout changes.
note: external mutations (`add`, `amend`, `rm`, `replace`, `split` and `migrate external-knowledge --apply`) reserve the checkout through a nonblocking advisory lock in its Git directory before synchronization and input reads, holding it through planning, commit, policy landing, branch restoration and rollback. A contending write exits 4 before changing the checkout and can retry after release. Freshening takes the same reservation; contention returns a warning and reads as-is without fetching or fast-forwarding. Separate path aliases and projects using the same checkout share ownership; separate clones do not. Hit-log writes stay outside this lifecycle.
note: `query --external --match "rpc authority" [<topic>…]` prints `## <Topic>` sections (subtopics as `## Topic: Subtopic`) holding only the bullets, with their continuation lines, whose title or body contain every word, in index order. Words split on whitespace only and match as case-insensitive literal substrings (`RPC.call`, `--force`); the stamp never matches; sub-index lines are never printed. Topic arguments narrow the search (a split parent includes its subtopics, a stray flat file beside it is searched and labelled `(stray: file)`; an unknown topic is a `missing` warning); without them every topic is searched, so topics are optional here. The recheck marker shows on matched bullets. No hit is exit 0, empty `text`, `data.matches: 0`; JSON keeps `text`, `missing`, `recheck` and adds `matches`; `recheck` holds the rows of the printed bullets only. `missing` (each unknown name once) and the stray-file warning behave as without `--match`. `--match ""`, `--match` without `--external` and `--match` with `--all` are exit 2.
note: split topics: `query --external --all <topic>` adds a section per subtopic, `Topic: Subtopic` names resolve to `topics/<slug>/<sub>.md`, and `add --topic "A: B"` writes into (or creates, under a split `A`) a subtopic; see `rota knowledge split`. A title held by any file of a split topic family (README, subtopics, stray flat file; case-insensitive) makes `add` to the parent or a subtopic `changed: false` with nothing written (#4719). Every machine that writes to the base needs a rota that knows split topics before the first split.
note: `--external` on `query`, `topics`, `add`, `amend`, `replace` and `rm` reads or writes the external knowledge clone named by `knowledge.external` instead of `.rota/KNOWLEDGE.md`; `--hook <line>` (add only, needs `--external`) sets the `README.md` line of a new topic; `--seen <tools>` (add, amend; needs `--external`) writes the stamp's `seen:tool@version,…` list (bare tools take the project's version, exit 3 when none; malformed or uppercase tokens exit 2) and `amend --date YYYY-MM-DD` rewrites the stamp date (exit 4 unless it is a real date, as on `add`). `amend --external` with `--seen` and/or `--date` makes `--mode`/`--body-file` optional; with none of the three it is exit 2, and `--seen` alone on a bullet with no stamp is exit 2 naming `--date`. `replace --external` matches only a bullet's title and body, never its stamp (`--old` in no such text is exit 3; several bullets or a `--new` with `-->` or a line break is exit 4); `rm --external` exits 3 for an unknown title and 4 for several. Each edit pulls, edits one bullet, commits with no trailer and lands by the repo policy like `add`. `replace --external` retitling a bullet moves the hits logged under the old title to the new one, so its count survives; a `--old` equal to `--new` changes nothing and selects nothing, as in the local store. `rename-topic --external` is a usage error. The external base has no tiers or shas: `query --tier` or `--include-deprecated` and `add --sha` with `--external` are usage errors (exit 2). Exit codes: 3 when `knowledge.external` is unset, the topic or fragment is not found or the repo policy is invalid; 4 when another write holds the clone, the clone is dirty or diverged, a fragment matches several bullets, or the title, body or amend text is not a single line without `*` (title) or `-->` (failure data `blockedBy`: `busy`, `dirty`, `diverged`, `ambiguous`, `invalid`, or `exists` for a title already held; a missing git identity, below, is `identity`); 5 when the remote is unreachable on a write; 1 when a push or forge PR creation fails. Without a policy `branch`, a push write lands on the clone's upstream branch. Index and sub-index paths must be `[a-z0-9-]` slugs; any other line (glob characters, `..`, capitals) is ignored, never followed, warned about by `query --external` and reported by `rota doctor` as `external knowledge index`. Every git command passes topic paths as literal pathspecs (`:(literal)…`). A failed write restores only its own paths (tracked ones from HEAD, new ones removed by exact path), never the whole tree, in push and pr mode alike. A commit that fails for a missing git identity is exit 4 with a hint to set `user.name`/`user.email` in the clone. `add --external --topic "Unknown: Sub"` with no topic `Unknown` is exit 3. `query --external --match` with no hit also prints `no bullet matches "<words>"` on stderr (stdout and JSON unchanged). The hits log is created `0600` in a `0700` directory. See [external-knowledge](../../usage/external-knowledge.md).

### rota knowledge split
rota knowledge split --external --topic <T> [--plan <path|->]
repo: none (acts on the clone named by `knowledge.external`)
data: {"topic": string, "subtopics": [{"name": string, "file": string, "bullets": number}], "left": number, "folded": number, "changed": bool, "write": "push"|"pr", "policyDefaulted": bool, "pushed": bool, "pr"?: string, "branch"?: string}
exit: 2 when `--external` or `--topic` is missing, `--plan` is not a split plan (malformed JSON, unknown field, no subtopics, an empty, duplicate or slug-clashing subtopic name, a subtopic with no titles, a title in two subtopics) or `--topic` names a subtopic, or a flat topic gets no `--plan` (the error shows the plan shape and names `/rota-learn --external-review`); 3 when `knowledge.external` is unset, the topic is unknown or a plan title is in none of the topic's unassigned bullets; 4 when the clone is dirty or diverged, a hook holds a line break, a bullet title is duplicated in the topic, a flat bullet is shaped like a sub-index line, a stray bullet conflicts with a different bullet of the same title (the error names both files), or the stray file is untracked (commit or remove it first; nothing is folded or deleted); 5 when the remote is unreachable; 1 when a push or forge PR creation fails
old: none (new in #2109)
note: the plan is `{"subtopics": [{"name", "hook", "titles": [<bold title>…]}]}`; titles match exactly, never as links, so `](` and `—` in a title are fine. Everything is validated before any write. A flat topic `topics/<slug>.md` becomes `topics/<slug>/README.md` (title, intro prose, sub-index, unlisted bullets) plus `topics/<slug>/<sub>.md`; the flat file is `git rm`ed and the root line is rewritten to the README path keeping its hook. One commit, `knowledge: split <Topic> into N subtopics`, no trailer, landed by the repo policy like `add`. Bullets move byte for byte with their continuation lines; the verb checks that the multiset of bullet lines is unchanged before it writes. On a split topic, a plan adds subtopics or moves more README bullets (a title already in its planned subtopic is satisfied, so a rerun is `changed: false` with no commit). `--plan` may be omitted only for a split topic with a stray flat file (what an older rota's `add` leaves beside the folder): the stray bullets join the README, or the plan's subtopics when listed, the stray file and its second root line go in the same commit, and `folded` counts them (a byte-identical duplicate of a bullet already in the folder is dropped and counted). With nothing to fold and no plan the verb is `changed: false`. In `pr` mode a failure returns the clone to its branch with no files left behind. Mutates, so its Command is not `ReadOnly`.

### rota knowledge query
rota knowledge query <topic>… [--tier provisional|confirmed|deprecated] [--include-deprecated] [--external [--all | --match "<words>"]]
repo: scoped (scope S). Umbrella scope reads `.rota/KNOWLEDGE.md`. A sub-repo scope reads umbrella then sub-repo, grouped per topic with `> from:` lines, as the old helper did.
data: text-read, with `missing` always present
exit: 2 when no topic is given or `--tier` is not one of the three values
old: hv-knowledge-query [--repo <name>] [--include-deprecated] [--tier <t>] <topic>…    (all new args map 1:1 to the same flag or positional)
shim: stdout is `text`; each stderr `warning: … no topic heading matches '<x>'` line gives one `missing` entry and one `warnings` entry.
note: a topic matches by case-insensitive substring of the `## ` heading text, so `Smoke testing` finds `Build & Tooling: Smoke testing`; when the text equals one heading (case-insensitive) that heading is returned alone. A bare category such as `Build & Tooling` therefore returns the whole family of headings containing it. `missing` lists only topics that match no heading. Matching is the same for `decisions query`.
note: an undated bullet is hidden only when its tier is deprecated, as in path recall; its backfilled default tier does not count for `--tier` or the provisional suffix. Local queries keep a matched topic's header even when its body is empty or tier filtering hides every bullet. Sub-repo queries also keep the `> from:` line for each matching source. These topics are not `missing`.
note: zero topics is exit 2, where the old helper exited 0 silently; a topic with no matching heading stays a warning and exit 0.
note: `text` is the old markdown verbatim, including the ` (provisional)` suffix and `> from:` lines, not a structured bullet list.
note: a bullet with no sidecar entry (written before tiers) reads as provisional here, in `tier get`, `tier list` and path entries alike: one in-memory backfill, never written.

### rota knowledge stats
rota knowledge stats
repo: none
data: {"topics": [{"name": string, "bullets": number, "bytes": number}]}
exit: implied only. A missing KNOWLEDGE.md gives `{"topics": []}`.
old: hv-knowledge-stats
shim: stdout JSON passes through unchanged; `topics[].name|bullets|bytes` already match.
note: the old helper reads only the umbrella file, so the verb has no repo scope and a learn run inside a sub-repo still gets umbrella numbers.
note: `--external` measures the external base instead: topics (each split topic's subtopics and any `stray: true` file included) carry `file`, `hits` and `items: [{"title", "date", "hits", "lastHit"}]`, and the data adds `tornHits`. Hits are counted from the per-machine log written by `hit --external`; see the note under `knowledge hit`.

### rota knowledge topics
rota knowledge topics [--external]
repo: none (umbrella `.rota/KNOWLEDGE.md`, like `stats`)
data: {"topics": [{"name": string, "bullets": number}]}
exit: 2 on an argument. A missing file gives `{"topics": []}`. With `--external`, 5 when an index or topic file exists but cannot be read.
old: none (new)
note: text is one `<heading>: <n> bullets` line per topic, in document order. `decisions topics` lists the topics of `.rota/DECISIONS.md` and counts active decisions instead. Use it to find the heading text to pass to `query`. It is `stats` without the byte sizes.

### rota knowledge add
rota knowledge add --topic <T> --title <S> --body-file <path|-> [--date YYYY-MM-DD] [--sha <hex>] [--path <glob>]… [--external [--hook <line>] [--seen <tools>]]
repo: scoped (scope S)
data: {"topic": string, "title": string, "changed": bool}
exit: 2 when `--topic`, `--title` or `--body-file` is missing, or `--sha` is not 7 to 40 hex digits; 3 when the `## <T>` heading does not exist in S's KNOWLEDGE.md; 4 when `--title` is not a single line or holds `*` or `-->`, or `--date` is not a real YYYY-MM-DD (#3395), or the body spans several lines or holds `-->` (a bad title, date or body carries `data.blockedBy: "invalid"` and `changed: false`, and its message has no `invalid bullet text:` prefix; `--external` refuses the same way), or when the local topic is `Glossary` (`blockedBy: "invalid"`; use `rota glossary write`)
old: hv-knowledge-merge [--repo <name>] --topic <T> --title <S> [--date <d>] [--body <text>]    (`--body-file -` pipes the shim's stdin to old stdin; `--body-file <p>` becomes `< <p>`; `--date` is the same flag)
shim: stderr `wrote:` gives `changed: true`; `noop: … (title already present)` gives `changed: false`.
note: the old inline `--body` and the TTY-blocking stdin fallback are dropped. The title is trimmed first, and a blank one is refused (exit 4, as for any bad title). Dedup is by case-insensitive title over bullets found by column (an indented continuation line is never a bullet), so a repeated title is `changed: false` and its tier entry keeps the stored title, with no second record for a case or spacing variant (b0477eba). A successful add also initializes the bullet's tier entry as provisional. The missing-topic exit moves from 1 to 3. `--sha` is new (not in the old helper): it stores the commit the bullet's claim about code was true at beside the date, as `<!-- YYYY-MM-DD sha:<hex> -->` (lowercased). `rota knowledge query` prints the bullet line as stored, so the sha shows, and still tier-filters it; entries without a sha render as before.

note: repeatable `--path` stores a JSON array in `<!-- paths: ["glob", "glob"] -->` before the date. Globs are relative to the project root (registered repo root for repo-local knowledge); `*` stays within one segment and `**` spans directories. Invalid globs, absolute paths, parent traversal and `--external --path` exit 2. Existing query/amend/replace/rename flows preserve the field. Optional paths comments also work in decision entries written by `/rota-decide`; `decisions query` retains them. Topic selection is unchanged.

### rota knowledge amend
rota knowledge amend --topic <T> --fragment <F> --mode append --body-file <path|-> [--external [--seen <tools>] [--date YYYY-MM-DD]]
repo: scoped (scope S)
data: {"topic": string, "changed": bool}
exit: 2 when a flag is missing, `--mode` is not `append`, or when no `--repo` is given and the fragment matches in both the umbrella and the resolved sub-repo (hint: pass `--repo`); 3 when the topic or fragment is not found; 4 when the text spans several lines or holds `-->`, or `--external --date` is not a real YYYY-MM-DD (as in `add`), or when the local topic is `Glossary` (as in `add`)
old: hv-knowledge-amend [--repo <name>] --topic <T> --fragment <F> --append <text>    (`--mode append` selects `--append`; the text is the body file's contents)
shim: reads the body file (or stdin for `-`) into the text argument. The old helper prints nothing, so `changed` is computed by comparing the target KNOWLEDGE.md before and after the call.
note: `--append TEXT` becomes `--mode append` plus `--body-file`, per rule 3, as for `design amend`; `append` is the only mode, so a later mode can be added. Without `--repo`, a single match across umbrella and the resolved sub-repo is amended, as before. A multi-file match was exit 1 and is now exit 2 (a missing decision, per the conventions). The text joins the end of the bullet's body, ahead of the final stamp: a `<!-- paths: … -->` comment stays where it was and the `<!-- YYYY-MM-DD[ sha:<hex>] -->` stays last, so `query` keeps recognizing the line and applying its tier. For a wrapped local bullet, the text goes on the stamp's line, whether that is the first line or the last nonblank line; a stamp alone on a continuation line keeps its indentation. (Before, the text landed after the stamp and a deprecated bullet came back in `query`.)

### rota knowledge replace
rota knowledge replace --topic <T> --old <text> --new <text> [--external]
repo: scoped (scope S); edits S's KNOWLEDGE.md only, with no umbrella/sub-repo fallback search
data: {"topic": string, "changed": bool}; on exit 4 `{"blockedBy": "ambiguous"|"exists"|"invalid", "changed": false}`; with `--external` also `"busy"|"dirty"|"diverged"|"identity"`
exit: 2 when `--topic`, `--old` or `--new` is missing (`--new ""` is allowed and deletes the text); 3 when the topic is not found or `<old>` is in no bullet of it; 4 when `<old>` is in more than one bullet of it (hint: use a longer fragment), when `<new>` spans several lines or holds `-->`, or when it would remove the bullet's `- ` marker, or when it would give the bullet a title another bullet of the topic holds, ignoring case (`blockedBy: exists` locally; nothing is written; a case change in place is allowed)
old: none (new in T4)
note: selection and replacement both join a bullet's lines with newlines, excluding the final comment of the first line and a stamp that ends the last nonblank line. When both lines end in a comment, the last one counts as the stamp only if it alone holds a date; otherwise it is body text. `--old` can span a wrap when it includes the exact newline and continuation indentation; replacing it can collapse those lines. The excluded comments stay byte-identical.
note: `--old` is a case-sensitive exact substring. A bullet is its `- ` line plus its indented continuation lines (the one local bullet unit shared by `replace`, `rm`, `rename-topic --title` and path recall), so a wrapped bullet matches as a whole and prose after a blank line or unindented text is never matched or edited. Before, the span ran to the next sibling bullet and swallowed that prose. Every occurrence inside the one matched bullet is replaced. `changed` is false when `--old` equals `--new`, and no bullet is selected, so a fragment no bullet holds is not an error then (the external store follows the same rule). When the edit changes the bullet's bold title, the tier entry is re-keyed to the new title (hits and tier kept). When the edit removes the title, the old tier entry is deleted, unless another bullet in the topic still holds that title. The Glossary topic has no tier entries, so nothing is re-keyed there.
note: `amend` only appends and `rename-topic` only renames or moves; this is the verb that corrects a stale bullet. Unlike `amend`, ambiguity is exit 4 (the file is intact and the caller can retry with a longer fragment), not 2. The ticket asked for exit 4 on zero matches too; zero matches stays exit 3, as for `amend` and `rename-topic`, because the bullet could not be resolved (unratified).
note: in the local store, changing a nonempty title to another nonempty title also re-keys its pending contradictions. The queue lock covers the identity edit and queue rewrite, preserving concern text, timestamps, duplicates and queue order alongside concurrent appends. When another scope still holds the old topic and title, the entry stays and the retitled bullet gets a copy after it, as for `rename-topic` (#4713). A case-only retitle then leaves the entry as it is, since it already matches both. Retitling does not resolve a pending concern.

### rota knowledge rm
rota knowledge rm --topic <T> --title <title> [--external]
repo: scoped (scope S); edits S's KNOWLEDGE.md and tier sidecar only
data: {"topic": string, "title": string, "changed": true}
exit: 2 when `--topic` or `--title` is missing; 3 when the topic or the bullet is not found (nothing is written); 4 when several bullets match the title, which is case-insensitive and ignores surrounding whitespace, so case-twins are refused and named (`blockedBy: ambiguous`) (#3396)
old: none (new in #1286)
note: removes the one bullet with that bold title (matched case-insensitively, as `--external` does), and its `<topic>::<title>` tier entry. The span is the bullet's `- ` line plus its indented continuation lines, so prose after it stays; a blank line left doubled by the removal collapses to one, and every other byte is kept. Buffered hits are folded under the lock first, so none recreates the entry. A rerun finds no bullet and exits 3, as `amend` and `rename-topic` do; the ticket also asked for `changed: false` on a rerun, which cannot hold beside exit 3 for an unknown title, so `changed` is always true on success (unratified). Pending contradictions for the removed title are dropped with the bullet, under the queue lock that covers the delete, so a bullet later re-added under that title is not blocked from promotion by a concern about the old one; when another scope or a twin still holds the topic and title, the entries stay (#5837). `replace` that removes a bullet's bold title drops them the same way.

### rota knowledge rename-topic
rota knowledge rename-topic --from <X> --to <Y> [--title <T>]
repo: scoped (scope S). The old helper applied `--repo` to the tier sidecar only and always edited the umbrella `.rota/KNOWLEDGE.md`. The contract requires both the heading edit and the sidecar re-key to use S.
data: {"from": string, "to": string, "title"?: string, "mode": "topic"|"bullet", "changed": bool}
exit: 2 when `--from` or `--to` is missing; 3 when topic X is not found, when bullet T is not found, or (bullet mode) when topic Y does not exist; 4 when `--to` is whitespace-only or contains a line break (nothing is written), when `--to` is `Glossary` and `--from` is not (as in `add`), when (topic mode) topic Y already exists, or (bullet mode) several bullets share the title up to case (`blockedBy: ambiguous`, nothing is written), or (bullet mode) topic Y already holds a bullet of that title, ignoring case (`blockedBy: exists`, nothing is written)
old: hv-knowledge-rename-topic [--repo <name>] --from <X> --to <Y> [--title <T>]    (same flags)
shim: `mode` is `bullet` iff `--title` was passed; `changed` is false only for `--from` equal to `--to` (the old helper printed nothing).
note: the shim cannot honor the contract's file scope, so `--repo <sub-repo>` runs sidecar-only until the port, and smoke must not assert sub-repo file edits for this verb before then.
note: one verb keeps both modes, selected by `--title`, instead of splitting out a `move-bullet` verb. With `--title` the moved unit is the bullet's `- ` line plus indented continuations; prose after it stays in the source topic (it used to travel with the bullet up to the next sibling). With `--title` the bullet matches case-insensitively, as for `rm`, and the tier entry is re-keyed by the bullet's stored title. Topic mode locates the source heading with the same fence-aware locator as the readers; a `## <from>` inside a backtick or tilde fence is never renamed.
note: pending contradictions follow the renamed topic, or only the moved bullet in bullet mode. The queue is shared by every scope: when another scope (umbrella or registered sub-repo) still holds the old topic and title, the entry stays, and if the edited scope held that bullet too, a copy with the same text and timestamp is inserted after it under the new identity (#4713). The queue lock covers the identity edit and queue rewrite, so concurrent appends are retained. The concern text, timestamps, duplicates and relative queue order stay intact; the concern still blocks automatic promotion under the new identity.

### rota knowledge harvest
rota knowledge harvest [--round <n>] [--mark <commentId>[,<commentId>…]… | --mark-all]
repo: none (reads the issue tracker for the project root)
data: list: {"round": number, "learnings": [{"issue": string, "commentId": string, "who": string, "text": string}]}; `--mark` with one id: {"issue": string, "commentId": string, "changed": bool}; several ids or `--mark-all`: {"changed": bool, "marked": [{"issue": string, "commentId": string}], "alreadyHarvested": [string], "unknown": [string]}; list refusal (exit 1) `{"blockedBy": "backend"|"forge"}`; `--mark` refusal (exit 4) `{"blockedBy": "backend"|"forge"|"role"|"config", "changed": false}`
exit: 2 on an argument, or `--mark` combined with `--mark-all`; 3 when `--mark` names a comment that is no learning on an issue merged in the round (the other ids are still marked first, and the exit-3 envelope keeps the batch data); `--mark-all` reports nothing about learnings harvested before the call; the listing exits 1 when `issues.source` is `file` (`blockedBy: backend`) or the forge cannot say who has write access (`blockedBy: forge`), since a read-only verb never exits 4; `--mark` exits 4 on those two and when it runs on a support machine (`blockedBy: role`) or one whose role cannot be read (`blockedBy: config`)
old: none (new)
note: lists the `learning` comments on the issues the ledger records as merged in the round (default: the live lease's round, else the registry's recorded round, else the highest in the ledger), minus those a `harvested` comment already names. Only comments by authors with write access count, for learnings and marks alike. `--mark` adds a `harvested` comment whose body is the learning's comment id; `--mark` takes several ids (repeated or comma-separated) and `--mark-all` takes every unharvested learning the listing shows, each writing at most one `harvested` comment per issue whose body lists all its ids, comma-separated (a mark body names one or more ids, and the listing reads every id in it as harvested). `changed` is false when the mark already exists; an already-harvested id is reported under `alreadyHarvested` and skipped, not a failure. Only list mode lacks `changed`; it follows the read-only convention in `backlog.md` (refusal exits 1) but its Command is not `ReadOnly`, because `--mark` writes.

### rota knowledge hit
rota knowledge hit --topic <T> --title <S>
repo: scoped (scope S)
data: {"topic": string, "title": string, "hits": number, "tier": "provisional"|"confirmed"|"deprecated", "promoted": bool, "promotionBlocked": bool, "changed": bool}
exit: 2 when `--topic` or `--title` is missing; 3 when the topic or the bullet is not in S's KNOWLEDGE.md, so a typo leaves no orphan tier record (#3393); 4 when several bullets share the title up to case (`blockedBy: ambiguous`, nothing is written); topic `Glossary` is exempt
old: hv-knowledge-hit [--repo <name>] --topic <T> --title <S>    (same flags)
shim: stderr `auto-promoted:` sets `promoted: true`; stderr `skip-auto-promote:` sets `promotionBlocked: true`; `hits` and `tier` come from a follow-up `hv-knowledge-tier --get` on the same scope.
note: the result moves from stderr into `data`. For topic `Glossary` the old helper does nothing and exits 0; the contract returns `changed: false` with `hits` 0 and `tier` `provisional`. The title matches case-insensitively and `data.title` and the tier entry carry the bullet's stored title. An existing bullet with no tier entry is created with hits 1, provisional (`bump_hit` behaviour). The threshold is config `learn.promoteThreshold` (default 3), and promotion is skipped while the pair is in the contradiction queue.
note: the port reads the value it reports in the same locked pass as the write; the shim's follow-up read can skew it under concurrent writers.
note: since #1290 a hit appends one JSON line `{topic, title, date}` to the gitignored per-developer buffer `knowledge-hits.jsonl` beside the scope's sidecar in the main checkout (under its `.lock`) and does not write the tracked `knowledge-tier.json`, so consulting a bullet never dirties the tree. `data` is what the sidecar reads once the buffer is folded in (`hits`, `tier`, `promoted`, `promotionBlocked`); `changed` is true. `rota knowledge tier fold` applies the buffer.

note: `--external` (`rota knowledge hit --external --topic <T> --title <S>`) appends `{topic, title, date, project}` to `<state dir>/external-knowledge/<clone-hash>.hits.jsonl` with one append-only line write, so concurrent rota processes interleave whole lines. It never fetches, never writes the clone and has no tier: `data` is `{"topic", "title", "hits": number, "changed": true}` where `hits` counts this machine's hits on the bullet. Exit 3 when the topic or the bullet is not in the base (and when `knowledge.external` is unset); exit 4 when several bullets share the title up to case. `data.title` is the bullet's stored title, matched case-insensitively. Hits join by title within the topic family, so a bullet `split` moved into `Godot: Networking` keeps the hits recorded under `Godot`. A line that does not parse is skipped and counted (`tornHits` in `stats --external`). Like the project `hit`, a gitignored per-machine write: the support fence allows `rota knowledge hit`, and its Command is not `ReadOnly` (`changed` is in its data).

### rota knowledge tier get
rota knowledge tier get --topic <T> --title <S>
repo: scoped (scope S)
data: {"topic": string, "title": string, "found": bool, "tier"?: string, "hits"?: number, "lastSeen"?: string}
exit: 2 when `--topic` or `--title` is missing
old: hv-knowledge-tier [--repo <name>] --get --topic <T> --title <S>
shim: stdout `{}` gives `found: false`; otherwise the keys are copied across (`lastSeen` is already camelCase).
note: reads the sidecar with buffered hits replayed in memory and a provisional entry for each bullet that has none; nothing is written. redesign. `rota knowledge tier` is now a group with sub-verbs `get`, `set`, `list` and `fold`, replacing the old `--get/--set/--init/--inc/--list` mode flags. Topic `Glossary` is always `found: false`.
note: the title is read as `knowledge hit` reads it (#4307): matched case-insensitively against the topic's bullets, with `data.title` the stored title. Exit 3 when no bullet under the topic has that title; exit 4 when several share it up to case. The old helper returned `{}` for an unknown title.

### rota knowledge tier set
rota knowledge tier set --topic <T> --title <S> --tier provisional|confirmed|deprecated
repo: scoped (scope S)
data: {"topic": string, "title": string, "tier": string, "previousTier"?: string, "changed": bool}
exit: 2 when a flag is missing or `--tier` is not one of the three values; 4 for `--tier provisional` in a linked worktree while the main checkout's buffer holds hits for the bullet (`blockedBy: "worktree"`, nothing is written; the message names the main checkout)
old: hv-knowledge-tier [--repo <name>] --set --topic <T> --title <S> --tier <t>    (`--tier` is always emitted after `--set`)
shim: `previousTier` and `changed` come from a `--get` call made before the `--set`.
note: `--tier` is a plain value here and a filter only in `tier list`. Its meaning no longer depends on flag order, because each sub-verb fixes it. Setting a bullet with no sidecar entry creates it with hits 0, with `previousTier` absent when there was none. Topic `Glossary` is a no-op with `changed: false` and exit 0.
note: the title is read as in `tier get` (#4307), and the record is keyed by the stored title. An unknown title (exit 3) or a shared one (exit 4) writes nothing; the old helper recorded any string.
note: the port reads the value it reports in the same locked pass as the write; the shim's follow-up read can skew it under concurrent writers.

### rota knowledge tier list
rota knowledge tier list [--tier provisional|confirmed|deprecated]
repo: scoped (scope S)
data: {"entries": [{"topic": string, "title": string, "tier": string, "hits": number, "lastSeen": string}]}
exit: 2 when `--tier` is not one of the three values
old: hv-knowledge-tier [--repo <name>] --list [--tier <t>]    (`--tier` is emitted after `--list`, so it is read as a filter)
shim: stdout JSON array becomes `entries`.
note: Glossary entries are never listed. `tier init` and `tier inc` are not verbs: `init` happens lazily inside `knowledge add` and, in memory only, on a `tier get` or `tier list` read (the absorbed `hv-knowledge-migrate`), and `inc` is covered by `knowledge hit`. Smoke that used `--init` to seed state must seed through `knowledge add` instead. Reads include buffered hits.

### rota knowledge tier fold
rota knowledge tier fold
repo: scoped (scope S)
data: {"hits": number, "changed": bool, "skipped": number, "dropped": number}; on exit 4 `{"blockedBy": "worktree", "changed": false}`
exit: 4 in a linked worktree that shares the main checkout's buffer; the message names the directory to run it in
old: none (new in #1290)
note: applies S's buffered hits with unambiguous owners to the tracked sidecar and keeps ambiguous-owner hits buffered until a later fold after repair: the one verb that writes the sidecar for hits, so the caller commits the result (text: `folded N hit(s) into the sidecar: commit <sidecar>`, or `no buffered hits`). Promotion at `learn.promoteThreshold` and the contradiction block apply as on a hit. `skipped` counts malformed buffer lines, which are dropped. A hit whose title no bullet of S's KNOWLEDGE.md holds any more (removed or retitled through git, or present only on a worktree's branch) is dropped, counted in `dropped` and named in the text; a title that changed only in case counts for the stored one. Reads leave such hits out too. The buffer is claimed by an atomic rename in its own directory. A rename failure leaves the live buffer in place and returns the error; claiming never copies and removes the live buffer. The existing `foldedBuffer` receipt records the claimed file and, when needed, deferred pending hits until the claimed file is rewritten with those hits; the receipt is then cleared. A fold that dies midway resumes without replaying applied hits or losing deferred hits. With nothing buffered it takes no lock and writes nothing.

### rota knowledge contradiction add
rota knowledge contradiction add --topic <T> --title <S> --text <text>
repo: none (the queue is the umbrella file `.rota/knowledge-contradictions.json`)
data: {"topic": string, "title": string, "pending": number, "changed": true}
exit: 2 when a flag is missing
old: hv-knowledge-contradiction --add --topic <T> --title <S> --text <text>
shim: `pending` is the length of a follow-up `--list`.
note: redesign. `rota knowledge contradiction` is now a group with sub-verbs `add`, `list`, `clear` and `has`, replacing the `--add/--list/--clear/--has` flags. The old helper appends without dedup and `changed` is always true; this is kept. `--text` is a single-line flag (the skill truncates to 200 characters).
note: the port reads the value it reports in the same locked pass as the write; the shim's follow-up read can skew it under concurrent writers.

### rota knowledge contradiction list
rota knowledge contradiction list
repo: none
data: {"items": [{"topic": string, "title": string, "correctionText": string, "loggedAt": string}]}
exit: implied only
old: hv-knowledge-contradiction --list
shim: stdout JSON array becomes `items` (keys already camelCase).

### rota knowledge contradiction clear
rota knowledge contradiction clear [--topic <T> --title <S>]
repo: none
data: {"cleared": number, "changed": bool}
exit: implied only
old: hv-knowledge-contradiction --clear
shim: `cleared` is the length of a `--list` made before the `--clear`; `changed` is `cleared > 0`.
note: addition. With `--topic` and `--title` (given together, else usage exit 2) only entries for that pair are dropped and `cleared` counts them; the rest of the queue stays. Bare `clear` still empties the queue. `/rota-learn` uses the pair form so a deferred candidate survives.

### rota knowledge contradiction has
rota knowledge contradiction has --topic <T> --title <S>
repo: none
data: {"has": bool}
exit: 1 when the pair is not in the queue; 2 when a flag is missing
old: hv-knowledge-contradiction --has --topic <T> --title <S>
shim: old exit 0 gives `has: true`; old exit 1 gives `has: false` and exit 1.

### rota decisions query
rota decisions query <topic>…
repo: none (umbrella `.rota/DECISIONS.md` only)
data: text-read
exit: 2 when no topic is given
old: hv-decisions-query <topic>…    (same positionals)
shim: stdout is `text`; `missing` is omitted.
note: unlike `knowledge query`, an unmatched topic emits no warning, as old, and only the port fills `missing`. Zero topics moves from exit 1 to 2.
note: an entry whose body carries a `*Status.* Retired` or `*Status.* Superseded` line (written by `/rota-decide --retire` and `--supersede`) is dropped from `text` by `query`, and from the `decisions` managed block; `topics` and `stats` skip it too.

### rota decisions add
rota decisions add --topic <T> --title <S> --body-file <path|-> [--date YYYY-MM-DD]
repo: none (umbrella `.rota/DECISIONS.md` only; `--repo` is rejected)
data: {"topic": string, "title": string, "changed": bool}
exit: 2 when a required flag is missing, the date is invalid or the body fails the entry check; 3 when the body file is unreadable; 4 when the title already exists or the topic is ambiguous
old: none (new in #2129)
note: the body contains a rule paragraph, `*Why.*`, `**Forbids.**` and `**Permits.**`, in that order; forbids and permits may be inline or bullet lists. The shared entry parser validates the body before any write. Decisions writes change only the targeted entry; the header above the first topic stays byte-identical (legacy `/hv-*` names included), and `rota migrate hv` lists `/hv-*` prose left for manual review. Every decisions writer validates the complete candidate file before its atomic write; a malformed entry anywhere refuses the file change and index refresh. An optional existing `<!-- paths: [...] -->` comment is accepted and preserved; no path flags are added. The writer supplies the title heading and date stamp (today unless `--date` overrides it), inserts at the top of the topic, creates a missing topic alphabetically after pinned `Architecture` / `Build & Tooling`, and refreshes the `## Project Decisions` managed block in the instructions file. All decisions writers use the umbrella file, even from a sub-repo; none accepts `--repo` or adds an interactive confirmation gate. `/rota-decide` owns that gate.

### rota decisions amend
rota decisions amend --topic <T> --title <S> --part rule|why|forbids|permits --body-file <path|->
repo: none (umbrella `.rota/DECISIONS.md` only; `--repo` is rejected)
data: {"topic": string, "title": string, "changed": bool}
exit: 2 when a required flag is missing, `--part` is invalid or the replacement would fail the entry check; 3 when the topic or title is missing or the body file is unreadable; 4 when the target is ambiguous or inactive
old: none (new in #2129)
note: replaces one part of one active entry; the body file supplies that part's contents without its marker. The other parts, optional paths comment, stamp and every other entry remain byte-identical. It can insert a missing part only when the complete resulting file passes validation; several missing parts cannot be repaired one at a time. Refusals caused by malformed stored entries name the manual recovery: repair the reported entries in `.rota/DECISIONS.md`, run `rota decisions check`, then `rota block decisions`. Malformed `*Status.*` lines require this manual repair; amend has no status part. It refreshes the decisions managed block. Topic and title matching is case-insensitive and requires a unique target.

### rota decisions check
rota decisions check
repo: none (umbrella `.rota/DECISIONS.md` only)
data: {"errors": [string], "warnings": [string]}
exit: 1 when any entry is malformed; 2 on an argument or flag
old: none (new in #2129)
note: read-only. Checks every `###` entry under a `##` topic, including retired and superseded entries, for a rule, `*Why.*`, `**Forbids.**`, `**Permits.**` and their order. Backtick and tilde fences keep status and heading examples literal in validation, active queries, stats, the managed index and path recall. An unclosed fence is an error, including in the preamble. Trailing status, paths and date fields may appear in any order when reading older entries; new entries use canonical status/paths/date order, and amendments preserve existing metadata bytes. An optional `*Status.*` line must be `Retired YYYY-MM-DD. <reason>` or `Superseded YYYY-MM-DD by "<title>".`. Errors name `topic :: title: missing <part>` (or the malformed/out-of-order part). A missing date stamp is a notice in text and a warning in data, never a failure on its own. Optional paths comments remain accepted; preamble wording is not checked. A missing file or a file with no entries and no unclosed fence passes. `test/doclint.sh` runs this check so malformed entries fail the gate. `rota doctor` uses the same validator and reports malformed entries as a Warn check with a hint covering both `rota decisions amend` and manual recovery when a verb cannot repair the file; a missing stamp appears only in the detail.

### rota decisions retire
rota decisions retire --topic <T> --title <S> --reason <text> [--date YYYY-MM-DD]
repo: none (umbrella `.rota/DECISIONS.md` only; `--repo` is rejected)
data: {"topic": string, "title": string, "changed": bool}
exit: 2 when a required flag is missing or the date or reason is invalid; 3 when the topic or title is missing; 4 when the target is ambiguous or inactive
old: none (new in #2129)
note: inserts `*Status.* Retired YYYY-MM-DD. <reason>` before the entry's stamp, with today's date unless overridden, and refreshes the decisions managed block. It retains the entry as history; active readers skip it. Topic and title matching is case-insensitive and requires a unique target.

### rota decisions supersede
rota decisions supersede --topic <T> --title <S> --new-title <S> --body-file <path|-> [--date YYYY-MM-DD]
repo: none (umbrella `.rota/DECISIONS.md` only; `--repo` is rejected)
data: {"topic": string, "title": string, "newTitle": string, "changed": bool}
exit: 2 when a required flag is missing, the date is invalid or the replacement body fails the entry check; 3 when the topic or title is missing or the body file is unreadable; 4 when the target is ambiguous or inactive, or the replacement title already exists
old: none (new in #2129)
note: validates a replacement body as `add` does, inserts it at the top of the same topic, and marks the old entry `*Status.* Superseded YYYY-MM-DD by "<new title>".` in one atomic file update. A refused replacement leaves the old entry active. It refreshes the decisions managed block after the write. Topic and title matching is case-insensitive and requires a unique target. The date defaults to today.

### rota decisions topics
rota decisions topics
repo: none (umbrella `.rota/DECISIONS.md` only)
data: {"topics": [{"name": string, "bullets": number, "decisions": number}]}
exit: 2 on an argument. A missing DECISIONS.md gives `{"topics": []}`.
old: none (new)
note: text is one `<heading>: <n> decisions` line per topic, in document order. `decisions` counts the topic's active `###` entries: retired and superseded entries, list items and headings inside fences do not count, and a topic with no entry shows 0. `bullets` holds the same number; it is kept because the shape only changes additively, so read `decisions`.

### rota decisions stats
rota decisions stats
repo: none (umbrella `.rota/DECISIONS.md` only)
data: {"topics": [{"name": string, "bullets": number, "decisions": number, "bytes": number}]}
exit: implied only. A missing DECISIONS.md gives `{"topics": []}`.
old: none
note: the text is one `<heading>: <n> decisions, <n> bytes` line per topic. `decisions` and `bullets` are as in `decisions topics`. Each count and byte size is taken from the same topic span the readers select, so an empty `## ` heading before or between topics shifts no count onto another topic and adds no topic of its own (#5421).

### rota glossary read
rota glossary read <term>…
repo: scoped (scope S). A sub-repo scope reads umbrella first, then the sub-repo, as before.
data: text-read
exit: 2 when no term is given
old: hv-glossary-read [--repo <name>] <term>…    (`--repo` placed first)
shim: stdout is `text`, including the `> from: <path> (## Glossary)` lines that callers parse; `missing` is omitted.
note: matching is case-insensitive on the term name or any of its aliases, and a term with no match is silent, exit 0. Exit codes changed: no terms or a bad flag was 1 and is now 2; a scope error was 2 and is now 3.

### rota glossary write
rota glossary write <term> --def <text> [--alias <a,b>] [--not <n,m>] [--touch]
repo: scoped (scope S)
data: {"term": string, "changed": bool}
exit: 2 when `--def` is missing; 3 when S's KNOWLEDGE.md or its `## Glossary` heading is missing; 4 when the term name, `--def`, an alias or a `--not` value is invalid, or an alias already belongs to another term or equals another term's name (`blockedBy: "alias-collision"` for the alias conflict)
old: hv-glossary-write <term> --def <text> [--alias <a,b>] [--not <n,m>] [--touch] [--repo <name>]    (same flags; `--not ""` clears the Not list)
shim: stderr `wrote: Glossary/<term>` is the success signal; `changed` is computed by comparing KNOWLEDGE.md before and after; the old `--batch` rejection is dropped.
note: `--alias` and `--not` take comma-separated lists (rule 2). Passing `--not` replaces the list with the given values (an empty value clears it), and omitting it leaves the list alone. As a side effect the verb rewrites the `knowledge` managed block in S's instructions file. The old exit 3 for alias collision is now 4; missing `--def` and parse errors stay 2; a missing target file is now 3 (was 2).
note: term names follow the `knowledge add` title rule: no blank names, CR/LF, `*` or `-->`. Validation precedes trimming surrounding whitespace. The definition, each alias and each `--not` value follow the `knowledge add` body rule: a single line without `-->` (line breaks at the end of the definition are trimmed), because the reader ends an entry at a paragraph break. A refused write changes neither KNOWLEDGE.md nor the instructions block.

### rota glossary import
rota glossary import --body-file <path|-> [--touch]
repo: scoped (scope S)
data: {"imported": number, "terms": []string, "changed": bool}
exit: 2 when `--body-file` is missing or a manifest line lacks a term or definition; 3 when the manifest file, S's KNOWLEDGE.md or its `## Glossary` heading is missing; 4 when a term name, definition, alias or not value is invalid, an alias collides with an existing term or inside the batch, or a term is repeated in the batch (`blockedBy: "alias-collision"` for alias conflicts and repeated terms)
old: hv-glossary-import <manifest> [--touch] [--repo <name>]    (`--body-file <p>` is the old positional; `--body-file -` makes the shim write stdin to a temp file and pass its path)
shim: `imported` comes from stderr `batch ok: N term(s)`; `noop: batch manifest contained no terms` gives `imported: 0, changed: false`; `terms` are the `wrote: Glossary/<term>` lines.
note: the manifest is a body, so it arrives as `--body-file` instead of a positional.
note: format is unchanged: TSV `term<TAB>def<TAB>aliases<TAB>nots`, with `#` comment lines and blank lines skipped. The import is all-or-nothing, and a refused batch writes nothing. `--touch` stamps today's date on every imported term. Exit codes shift from the old 2 and 3 to 2, 3 and 4 as listed.
note: every row follows the `glossary write` rules for the name and the text before the batch is written; an invalid row reports its manifest line. Missing terms or definitions remain manifest errors (exit 2).

### rota block <key>
rota block <key> [--body-file <path|->]
repo: scoped (scope S) for key `knowledge` only. Key `decisions` is umbrella-only, so `--repo` with `decisions` or with `--body-file` exits 2. Sub-repo scope writes `<sub-repo>/AGENTS.md` or `CLAUDE.md`.
data: {"key": string, "status": "created"|"updated"|"appended"|"unchanged", "changed": bool}
exit: 2 when the key is unknown in generated mode (without `--body-file` only `knowledge` and `decisions` are valid) or a registered `--repo` is passed where it is not allowed; an unregistered `--repo` is 3 (rule 9); 5 when the knowledge or decisions source exists but cannot be read (the message names the path)
old: hv-managed-block <key> [--body-stdin] [--repo <name>]    (`--body-file -` becomes `--body-stdin` with the shim's stdin; `--body-file <p>` becomes `--body-stdin < <p>`)
shim: the stdout status word becomes `status`; `changed` is `status != "unchanged"`.
note: the key must be the first positional. With `--body-file`, any key is accepted and the body is wrapped in `<!-- rota-<key>-start -->` … `<!-- rota-<key>-end -->`. The managed file is `AGENTS.md` if it exists, else `CLAUDE.md` (created if absent). Legacy `<!-- hv:knowledge:start -->` markers migrate in place. The unknown-key exit moves from 1 to 2.
note: `--repo` with `--body-file`, silently ignored by the old helper, is now exit 2, because ignoring it writes to the wrong place. The key `skills` is reserved for `rota block skills` below and takes no body flag.
note: generated knowledge and decisions blocks treat only a missing source as empty. Other source read errors fail with the path before writing the instructions file, including either source of a sub-repo knowledge block.

### rota block skills
rota block skills
repo: none
data: {"key": "skills", "status": "created"|"updated"|"appended"|"unchanged", "changed": bool}
exit: implied only
old: hv-skills-index    (stdout status word as for `rota block`)
shim: same transform as `rota block`.
note: the body text is generated by the binary and names `rota` verbs, not `.hv/bin/hv-*` paths (A9, G4). This is a deliberate break from byte parity with hv-skills-index: the old helper's body differs, so parity tests compare everything but the body. It says skill text comes from the installed `rota` binary and directs skill problems upstream through `/rota-bugreport`; it gives no rota source paths to edit in the consumer project. It changes the checked-in AGENTS.md section on the next run. Passing `--body-file` exits 2.

### rota instructions init
rota instructions init
repo: none (umbrella-root `AGENTS.md` and `CLAUDE.md` only; sub-repo files are untouched)
data: {"actions": [{"action": "created"|"moved"|"linked"|"skippedSymlink", "file": string, "keys"?: []string}], "changed": bool}
exit: implied only
old: hv-instructions-init
shim: stdout lines become actions: `created: <f>` gives `created`; `moved: <keys> → <f>` gives `moved` with `keys`; `linked: CLAUDE.md → @AGENTS.md` gives `linked`; `created: CLAUDE.md` gives `created`; the `note: … is a symlink` line gives `skippedSymlink`. `changed` is false when no lines were printed.
note: it is idempotent and prints nothing when it has nothing to do (`actions: []`).

### rota map query
rota map query <name>…
repo: none
data: text-read
exit: 2 when no name is given
old: hv-map-query <name>…    (same positionals)
shim: stdout is `text`; `missing` is omitted.
note: returns each `.rota/map/<name>.md` body without frontmatter, in argument order. `<name>` is the file name, in `map query`, `map index`, `map stats` and `backlog stale --kind map` alike; the `subsystem:` frontmatter field does not name a file, and a file without it is still listed. A missing file is silent, exit 0. The zero-argument exit moves from 1 to 2.

### rota map index
rota map index
repo: none
data: {"key": "map", "status": "created"|"updated"|"appended"|"unchanged", "changed": bool}
exit: 5 when the map directory or a map file exists but cannot be read (the message names the path)
old: hv-map-index    (stdout status word)
shim: same transform as `rota block`.
note: the generated block text names `rota map query <name>` (it names `.hv/bin/hv-map-query` today).
note: an unreadable map directory or file fails with its path and leaves the instructions file unchanged; a missing directory still gives the empty index. `backlog stale --kind map` also propagates these read errors.

### rota map stats
rota map stats [--cap]
repo: none
data: {"subsystems": [{"name": string, "bytes": number, "touched": string, "entryPoints": number, "brokenRefs": number, "commitsBehind"?: number}], "count": number, "cap"?: number, "overCap"?: bool}
exit: implied only. `--cap` and the staleness warning are advisory and never fail; 5 when the map directory or a map file exists but cannot be read (the message names the path)
old: hv-map-stats    (and, with `--cap`, also hv-map-cap-check)
shim: the old JSON keys `entry_points` and `broken_refs` are renamed to `entryPoints` and `brokenRefs`, and `count` is `len(subsystems)`. With `--cap` the shim also runs hv-map-cap-check; a stderr `note: project map has N subsystems (cap C)…` sets `overCap: true` and becomes a `warnings` entry. `cap` is config `map.softcap_subsystems`, default 20.
note: `touched` is `YYYY-MM-DD` from frontmatter `touched:`, else the git mtime, else `""`. A missing `.rota/map/` gives `subsystems: []`. In text mode `--cap` prints only the nudge, or nothing below the cap.
note: `--cap` only adds `cap`, `overCap` and the warning, so the verb keeps one output shape where the old pair had two.
note: directory and file read errors fail with the path, including with `--cap`, rather than returning an incomplete subsystem list.
note: `commitsBehind` is the count of commits HEAD is past the file's frontmatter `last_mapped_commit` (`git rev-list --count <sha>..HEAD`). It is omitted for a file without the field, with a value that is not a hash, or with a commit not in this history. When it is above config `map.staleCommits` (default 50; 0 disables), the verb prints `note: map <name> is <n> commits behind HEAD (map.staleCommits <limit>); re-run /rota-refactor --map` on stdout, repeats it on stderr and adds it to `warnings`. The text line of a subsystem with the field ends `, <n> commits behind`.

### rota qa query
rota qa query <target>…
repo: none
data: text-read
exit: 2 when no target is given
old: hv-qa-query <target>…    (same positionals)
shim: stdout is `text`; `missing` is omitted.
note: same shape and rules as `rota map query`, over `.rota/qa/<target>.md`. The zero-argument exit moves from 1 to 2.

### rota qa index
rota qa index
repo: none
data: {"key": "qa", "status": "created"|"updated"|"appended"|"unchanged", "changed": bool}
exit: 5 when the QA directory or a QA file exists but cannot be read (the message names the path)
old: hv-qa-index    (stdout status word)
shim: same transform as `rota block`.
note: the generated block text names `rota qa query <target>` (it names `.hv/bin/hv-qa-query` today).
note: lists the files `rota qa query` can name, sorted by name; a file with no usable name (`.md`) is skipped, and with no file left the placeholder line is written.
note: directory and file read errors fail with the path before writing the instructions file; a missing directory still gives the empty index.

### rota migrate external-knowledge
rota migrate external-knowledge [--apply]
repo: none (it acts on the clone named by `knowledge.external`)
data: {"changed": bool, "planned": bool, "applied": bool, "count": number, "changes": [{"topic": string, "title": string, "seen": string, "inferred": bool}], "manualReview": [{"topic": string, "title": string, "text": string}], "stranded": bool, "write"?: "push"|"pr", "pushed"?: bool, "pr"?: string, "branch"?: string}
exit: 3 when `knowledge.external` is unset or the base has no index or the repo policy is invalid; 4 when `--apply` meets a dirty or diverged clone (nothing written); 5 when `--apply` cannot reach the remote; 1 when the push or forge PR creation fails; 2 on a stray argument
old: none (new in #2110)
shim: none
note: moves each bullet's trailing `(seen on Godot 4.6)` (optionally followed by `.`) into its stamp as `seen:godot@4.6`: names are lowercased with spaces turned into `-`, versions stay as written, several tools split on `, ` (`seen:swift@6,macos@26`). A tool-less suffix takes the topic's slug and sets `inferred`. A bullet that already has `seen:` keeps its versions and gains the missing tools; a tool on both with different versions leaves the whole bullet unchanged and lists it in `manualReview` as `stamp says X, suffix says Y`. A `(seen on …)` that is not trailing, sits on a continuation line or has no version stays as written and is listed in `manualReview`. Other stamp fields (`source:kluft+Upracked`) are kept byte for byte. On a wrapped bullet the versions go into the stamp where it sits, on the first or the last nonblank line.
note: preview by default (adds the warning `preview only; pass --apply`), reading the clone like `query` with no sync, so a dirty clone previews. `--apply` syncs like `add`, rewrites every listed bullet in one commit `knowledge: move (seen on …) into seen: stamps` with no trailer and lands it by the policy (push, or a `rota-knowledge/seen-stamps-<time>` branch and PR in `pr` mode, which leaves the clone on its own branch after a failure). `changed` is true only when `--apply` committed; a second `--apply` is `changed: false` with no commit. `stranded` is true when nothing was left to change but the clone is ahead of its upstream (an earlier apply whose push failed); the text names `git -C <clone> push`. Rollback: `git -C <clone> revert <sha>` and push, or close the PR in `pr` mode.

### rota migrate hv
rota migrate hv [--apply] [--verbose] [--skip-skills]
repo: none (it migrates the project around the working directory and every registered sub-repo that has its own `.hv/`, each with its own backup)
data: {"applied": bool, "noop": bool, "changed": bool, "projects": [{"scope": "umbrella"|<sub-repo name>, "dir": string, "move": bool, "files": []string, "blocks": bool, "stamp": bool, "backup"?: string}], "skillRoots": [{"root": string, "agent": string, "scope": string, "removed": number, "kept": []string, "reinstalled": bool}], "settings": []string, "workerBranches": []string, "manualReview": []string, "versionStamp"?: string, "diffs"?: []string}
exit: 3 when neither `.hv/` nor `.rota/` is found here or above; 4 when the verb refuses (cwd inside a `migrate-backup/` directory, uncommitted changes outside `.hv/` and `.rota/`, `.hv/` and `.rota/` both present, a held `.hv/**/*.lock`), with `blockedBy` in the failure data and nothing written; 5 when `git` is missing or the project is not a git repo, or a legacy skills manifest cannot be read, is malformed or is not a JSON object; manifest failures name the path, suggest fixing its permissions or contents or passing `--skip-skills`, and record no bugreport entry
old: none (new in 5.0, #236: hv became rota)
shim: none
note: the one-shot move from the hv era. A preview (the default) writes nothing and exits 4 on the same refusals as `--apply`; it adds the warning `preview only; pass --apply`. A project with nothing left to migrate answers `noop: true` before any refusal, so a second `--apply` is `noop: true, changed: false` even with the tree uncommitted. A run killed after the move resumes: `.hv/` absent and `.rota/` present is not a refusal.
note: steps, in order: backup to `.hv/migrate-backup/<YYYYmmddTHHMMSS>/` (it moves with the folder, so `backup` is `.rota/migrate-backup/<...>` relative to the project) holding every file about to change, the old skills manifests and settings files under `external/`; rename `.hv/` to `.rota/` (the git index is left alone: stage with `git add -A .hv .rota`); `.gitignore` (header `# ── hv ──` and the `.hv/...` lines become `# ── rota ──` and `.rota/...`, in place); the managed blocks of `AGENTS.md` and `CLAUDE.md` (`<!-- hv-<key>-start/end -->` and `<!-- hv:<key>:start/end -->` become `<!-- rota-<key>-start/end -->`, the heading `## hv` or `## hv-skills` inside a block becomes `## rota`, then the blocks are regenerated as `rota init` writes them; text outside the blocks is never touched); tracked state files under `.rota/` (item markers `<!-- hv:<kind> ... -->` become `<!-- rota:<kind> ... -->`, the handoff first line `<!-- hv-handoff: orchestrator -->` becomes `<!-- rota-handoff: orchestrator -->`, the backlog row `Detail:` links and markdown link targets into `.hv/` follow; prose that still names `.hv/` or a `/hv-*` skill is reported in `manualReview`, not rewritten); `config.json` and `config.local.json` (keys under `hv` and `hvSkills` move under `rota`); every skills root (`~/.claude/skills` or `$CLAUDE_CONFIG_DIR/skills`, `~/.agents/skills`, and the project's `.claude/skills` and `.agents/skills`) that holds `.hv-manifest.json` loses exactly the files that manifest lists and whose content still matches, then the manifest, then gets the `rota-*` skills installed (`--skip-skills` skips all of that; a file the user edited or added stays); Claude settings files (user, each `round.accounts[].configDir`, project and project-local) hold the hv hook entries and statusline: `# hv-hook` becomes `# rota-hook`, `hv hook stop` and `hv hook session-start` become `rota hook ...`, `hv statusline dump` (plain or with `--then`) becomes `rota statusline dump`, `hvWrapped` and `hvWrappedFrom` become `rotaWrapped` and `rotaWrappedFrom`, and an hv hook next to a rota one is dropped, so `rota hook install` after the migration is a noop; last, `rota.version` is stamped (the running version, or the old value on a dev build) and `hv.version`, `hvSkills.version` and the top-level `version` go.
note: malformed JSON or a nonobject `.hv-manifest.json` fails preview and apply with its path before backup, moves, skill removal or reinstall. The live manifest and legacy skill files stay unchanged; `--skip-skills` bypasses manifest handling. Otherwise included regular text files containing invalid UTF-8 are named in `manualReview` and preserved byte for byte, including through the state-directory move. Missing files, symlinks and other excluded paths get no encoding warning. If block regeneration would rewrite an invalid instruction file or milestone index, it is deferred for manual review.

note: `hv-worker/*` branches are listed in `workerBranches` and `manualReview` and are not renamed. A `.hv/bin` mirror moves with the folder; `rota init` removes it.
note: until a project is migrated, every verb except `migrate hv`, `doctor`, `--help`, `version`, `update`, `skills`, `hook` and `statusline` stops with exit 3 and `this project still uses .hv/ (<dir>); run: rota migrate hv`; the check is one place, in the dispatcher. `rota doctor` reports the leftover as a failed check named `state` (present only then) with the hint `run: rota migrate hv`.
