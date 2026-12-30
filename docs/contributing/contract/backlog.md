---
refs:
  - internal/artifact
  - internal/backlog
  - internal/cli/backlog.go
  - internal/cli/item.go
  - internal/cli/labels.go
  - internal/cli/item_template.go
  - internal/cli/work.go
  - internal/cycle
  - internal/itembody
  - internal/marker
---

## A4: backlog, capture, IDs, status

### rota id next
rota id next --kind <bugs|features|tasks|milestones>
repo: scoped
data: {"kind": string, "id": string, "changed": bool}
exit: 2 when `--kind` is missing or not bugs|features|tasks|milestones; backend (file-only: issue mode IDs are issue numbers)
old: hv-next-id <kind>    (`--kind` is the old positional)
shim: `id` is the printed ID, `changed` is always true (the counter is written).
note: `--kind` is a flag, as in `item create` (rule 1). Exception to rule 11: `id` is a fresh counter ID and `kind` already gives the type, so there is no `type` field.

### rota item create
rota item create --kind <bugs|features|tasks> --title <text> [--tag <tag>] [--desc <text>] [--body-file <path|->] [--depends-on <refs>] [--related <text>] [--milestone <text>] [--repos <csv>] [--subsystem <text>] [--captured <YYYY-MM-DD>] [--force] | --kind <kind> --raw-file <path|->
rota item create --batch-file <path|-> [--force]
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "kind": string, "detail"?: string, "warnings"?: []string, "changed": bool}
exit: 3 when BACKLOG.md or its section is missing, `--body-file` or `--raw-file` cannot be read, the milestone is unknown (not under `.rota/milestones/` on the file backend, absent on the tracker), or the umbrella repo is unknown or ambiguous; backend (`--raw-file` is file-only); tracker
old: hv-item-create <kind> --title <text> [--tag T] [--desc D] [--body-file F] [--field Related=<v>] [--field Milestone=<v>] [--field Repos=<v>] [--field Subsystem=<v>] [--field Captured=<v>]; with `--raw-file`: hv-append "<section for kind>" "$(cat <file>)"
shim: the helper prints one ID line. File mode: `id` is that line (for `--raw-file`, the ID parsed from the bullet). Issue mode: the line is `B12`, so `id` is `12` (letter dropped, rule 11). `type` is the dropped or leading letter; `detail` is `.rota/<kind>/<ID>.md` when `--body-file` was given; `kind` and `changed:true` are set by the shim.
note: `--kind` is a flag, not the old first positional, because the verb creates an item rather than acting on one (rule 1).
note: the repeated `--field Name=Value` becomes one flag per field (`Name` lowercased, values keep their commas), because Go `flag` does not repeat.
note: `--depends-on` takes `#N`, on a tracker that numbers its issues also the bare `N` that `item create` prints (stored as `#N`), in an umbrella the `<repo>:<N>` it prints there (stored as `#N` when the new item goes to that sub-repo; an item of another sub-repo exits 2, because readiness does not track cross-repo dependencies), file IDs or, on a key-based tracker, keys of the configured project (`PROJ-123`, any case; another project's key exits 2), comma or space separated, and appends a `## Depends on` bullet list to the body, the section `rota round` readiness reads; on the file backend that makes a detail file even without `--body-file`. A `## Depends on` already in `--body-file` is a usage error. `--raw-file` excludes it.
note: `--raw-file` absorbs hv-append: it appends one preformatted bullet (ID already in it) verbatim except for the `Since: <HEAD>` drift baseline it stamps, as hv-append did, excludes `--title`, and stays because smoke fixtures depend on it. The verb already takes `--body-file` for the detail body, so rule 3 lets this second file input take a name after its content.
note: `--batch-file <path|->` takes a JSON array, one record per item with the flags above as keys (`dependsOn` for `--depends-on`), checks every record's title, kind, tag and field shape before filing any (milestone, labels and `dependsOn` resolve at create, so a later record can still fail after earlier ones filed), files them in order and returns `{"items": [{id, type, kind, title}], "changed": true}` (Text: one id per line). When a record fails to file, the exit is the failure's own and the data carries the `items` filed so far and `failedAt` (1-based), with the filed ids also in the error message. It excludes every other flag except `--force`. A title that is empty or a placeholder (x, tbd, todo, title, untitled) exits 2 on every create path; a batch also exits 2 under three words (#838).
note: re-run guard (#2644): a create whose normalized title (case and whitespace folded) this project filed in the last 10 minutes, and a batch of more than 25 records, exit 4 before anything is filed; a batch is all-or-nothing, the refusal names the existing ids, and data carries `blockedBy` (`duplicate-create` or `batch-cap`). Filed titles are read from `create` rows in the gitignored `.rota/ledger.jsonl`, so it holds on both backends. `--force` lifts both checks.
note: on the file backend the bullet is one line its own reader can parse: `*` is removed from the title and the description is folded to one line. A title with nothing else left exits 2 and takes no ID. Issue mode keeps the `*` and the line breaks on the tracker and drops them only in rendered bullets.
note: `--tag` is P0..P3 for bugs and Major|Minor|Cosmetic for features; tasks take none (2).
note: when a step after the tracker created the issue fails (setting its body), the failure `data` carries `id`, `type`, `kind` and `changed: true`, and a retry adopts the issue.
note: missing required or recommended template sections produce one warning each in `data.warnings`, the envelope warnings and stderr, without refusing capture. Each warning names the created item ID, asks the user to add the section to its body and points at `item template` for the skeleton; section presence is checked, not content quality. For a batch, each successful row carries its own optional `warnings`, and `data.warnings` aggregates them prefixed by record number. Raw bullets are checked too. No missing sections means the optional warnings fields are absent.
note: a field flag given with an empty value (`--related ""`) exits 2, as old did; `--milestone` takes exactly one milestone (a list exits 2); a label the tracker lacks while `autoCreateLabel` is off exits 3. The bullet's fields keep the old helper's order (Related, Milestone, Repos, Subsystem, Captured).
note: an item ID in `--related` may be bare or bracketed (`F01`, `[F01]`). The file backend stores it bracketed, here and in `item field set`; the readers (`backlog list`, its clusters and `item rm`) accept both.

### rota item template
rota item template --kind <bugs|features|tasks> [--tag <tag>]
repo: none
data: {"kind": string, "tag": string, "body": string}
exit: 2 when kind is missing or invalid, or the tag is not valid for the kind
old: none
note: prints a Markdown skeleton whose comments label required, recommended and optional sections. Features of every size require Acceptance and Out of scope; Major features also recommend Touches. Bugs recommend Repro, Expected and Actual (words in the description also satisfy them at capture). Tasks require no sections. Pointers is recommended when file paths are named, optional otherwise. No backend, repository or migration is needed.

### rota item show
rota item show <ID>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "title": string, "status": string, "state": string|null, "claimedBy": string|null, "assignees": []string, "milestone": string|null, "notes": []string, "acceptance": [{"id": string, "text": string, "met": bool, "proof": string|null, "flag": string|null}], "tryIt": [{"run": string, "expect": []string, "line": number}], "tryItError": string|null, "comments": [{"who": string, "kind": string, "text": string}]}
exit: 3 item unknown; backend (issue-only); tracker
old: hv-item-show <ID>
note: issue titles match item list and review queue titles: strip `*`, collapse whitespace, strip trailing periods and default an empty title to `(untitled)`. Rendered backlog bullets retain their punctuation.
shim: parse the fixed lines (`[id] title`, `type:`, `status:`, `state:`, `claimed by:`, `assignee:`, `milestone:`, `notes:`, `comments: N`) and the comment rows `- <who> · <kind> · <text>`; `none` becomes null and csv values become lists. The old `type:` line is a word (`bug`, `feature`, `task`); `type` is its letter. In issue mode the bracketed id loses its letter (rule 11).
note: `acceptance` lists the criteria of the acceptance section (`## Acceptance` or a heading variant, see `item section set`; a body without ids shows the ids `rota plan pass` would give) with their coverage from the `acceptance` note: `met` needs a mark whose text still matches the body and whose proof row is still PASS; `proof` is `<sha>:<check>` of the mark; `flag` says why a marked criterion is not met (`changed`: text edited since, `unproven`: row gone or not PASS, `missing`: the criterion left the body; its `text` is empty, except for an older mark that stored the text). `[]` when there are none. A torn `acceptance` or `proof` note (a numbered part missing, repeated or counting another total) is an error, not a shorter note, wherever marks or proof rows are counted. Text mode adds `acceptance: N/M met` and a line per flagged criterion.
note: `tryIt` lists the steps of the body's `## Try it` section (`rota item show` parses it with the same grammar the merge gate runs): `run` is the command, `expect` the substrings its output must contain, `line` the body line the step starts on. `[]` when the body has no section or no steps. `tryItError` is the parse error (it names the body line) when the section is malformed, else null; `tryIt` is then `[]`. Text mode adds `try it: N step(s)` when the section exists and `try it: malformed: <error>` on an error, and nothing when there is no section.
note: item section lookup, enumeration, presence and updates ignore headings inside backtick and tilde fences through the shared `mdfence` scanner (`mdfence.LineStarts`), while retaining the flexible item heading grammar and raw section contents. Entries, bullet paths, Change and Try it, and the round readers of Touches, Files and Depends on and the milestone reader of Capabilities, share one line walk (`itembody.Lines`) that skips fenced examples; Try it retains actual source line numbers. A shorter or different-marker fence cannot close a block, and a backtick fence whose info string contains a backtick is not a fence; an unclosed block remains literal to EOF. Acceptance sibling promotion leaves fenced examples unchanged.

### rota item claim
rota item claim <ID> --as <claim-id>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "claimId": string, "changed": bool}
exit: 3 item unknown or closed; 4 when another claim holds the item (old rc 5; the message names the holder; failure `data` has `changed: true`, because the losing claim was posted and then released on the issue); tracker. A tracker failure after the claim comment was posted (state change or self-assign) releases that claim again; when the release fails too, the error names the claim and labels left behind and the `rota item release <ID> --as <claim-id>` that clears them. A claim that was already open stays
old: hv-item-claim <ID> --as <claim-id>
shim: `changed` is false for the file backend (silent no-op), true when stdout printed `claimed ...`. The file backend is a success no-op for an open item; unknown and closed items return 3 on both backends. `--as` must be non-empty with no whitespace and no `-->` (else 2).
note: won round claims (`<agent>@<digits>`) also add `claimed:<agent>@<machine>`, created on demand when `issues.autoCreateLabel` permits it. Main slots use machine `main`; support slots strip the committed `round.support` prefix from the agent and use that value as machine (`mac-ben@3` becomes `claimed:ben@mac`). Legacy ids and labels longer than 50 characters are skipped. Losing claims add no label. Label checks on read (claim drift, closed-issue cleanup, type, size and priority tags, the hold label) follow the issue tracker's own name rule and keep the tracker's spelling: case-insensitive on GitHub, Linear and Itsaplan, exact on GitLab and Jira (54a8f562). Label failures warn without undoing the comment claim; comments remain authoritative. `round reconcile --apply` repairs visible label drift; on a closed issue it removes the configured in-progress, needs-review, changes-requested, blocked and needs-human labels and every `claimed:` label, preserving other labels and claim records.

### rota item release
rota item release <ID> --as <claim-id>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "claimId": string, "changed": bool, "reason": string|null}
exit: 3 item unknown; tracker
old: hv-item-release <ID> --as <claim-id>
shim: old prints nothing, so `changed` is true when the backend is issues and rc 0, false for file backend; the Go port reports false when no open claim matched.
note: release removes that claim's `claimed:` label (best effort) once no remaining claim maps to it; two rounds held by the same agent share one label. An id that holds no open claim still removes its `claimed:` label when the issue carries it and no open claim maps to it (an orphaned label; `changed: true`, no release comment, other labels kept). That removal is not best effort: when it fails the verb exits 5. Only the verb does this repair: round verbs that release a claim (return, transfer, reclaim) read a release as a dropped claim and leave an orphaned label to `round reconcile --apply`. Otherwise `changed` is false and, on the issue and umbrella backends, `reason` (also printed in text mode) names the issue's open claims; `reason` is null when the item changed, on the file backend, or when the claim read fails (a warning names the error; exit stays 0). Closing an item through `item complete` removes every `claimed:` label beside the configured in-progress, needs-review, changes-requested, blocked and needs-human labels, the same set the merge gate removes.
note: the release comment carries a hand-release marker (issue and umbrella backends), so `round reconcile --apply` does not post the claim again. ClaimStore trackers (Jira, Linear and Itsaplan) retain the same release marker while deleting the claim record. Their release record also archives the original claim's server timestamp and comment id in a hidden `claim-history` marker, so the claim surface can report ordered history after deletion; older bare releases remain insufficient evidence of a takeover. A later explicit claim clears the hand-release signal; an ordinary release does not revive it.

### rota item ready
rota item ready <ID>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "ready": bool, "reasons": []string}
exit: 1 when not ready (`reasons` filled); 3 item unknown; tracker
old: hv-item-ready <ID>
shim: rc 0 gives ready true; rc 1 with stdout reasons (no `error:` on stderr) gives ready false and one reason per stdout line; rc 1 with `error:` on stderr maps to 3 or 2 by message. Works in file mode too.
note: checks acceptance criteria or a design/plan note with nonblank text, plus the same required template sections a fresh round assignment needs. In file mode the note paths are `.rota/designs/<ID>.md` and `.rota/plans/<milestone>-<ID>.md`; an empty or whitespace-only file is no note. Features of every size need Acceptance and Out of scope headings; research and decision items are exempt from the template requirement. Missing sections are named in `reasons`. Bugs and tasks retain their existing criteria rule.

### rota item state
rota item state <ID> --to <in-progress|needs-review|changes-requested|none>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "state": string|null, "changed": bool}
exit: 2 when `--to` is missing or not one of the four; 3 item unknown; tracker
old: hv-item-state <ID> <state>
shim: `state` echoes the argument (`none` becomes null); `changed` is false for the file backend, true otherwise (old cannot say if the label already matched).
note: the state moves from a second positional to `--to`, the one spelling for setting a state (`milestone status --to`, rule 1).

### rota item comment add
rota item comment add <ID> --kind <question|answer|decision|feedback|scope|finding|learning|harvested|relay> [--round <n>] --body-file <path|->
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "kind": string, "commentId"?: string, "changed": bool}
exit: 2 for an empty body or an invalid kind; 3 item unknown; 4 for `--kind relay` from a worker slot (`ROTA_SLOT` set; `blockedBy: "round worker"`, not `role`), and for `--kind harvested` on a support machine (`round.role` support: `blockedBy` `role`, the mark is `knowledge harvest --mark`'s to post, #1631); tracker
old: hv-item-comment <ID> --kind <kind> --body-file <path|->
shim: `commentId` is the printed id (issue mode only), `changed` true.
note: split from the old `--list` mode, because read and write have different data.
note: (#1827) `--kind relay` puts `<!-- rota:relay round=<n> -->` on the first line of the text (after the tracker's own comment header), `<n>` being a positive `--round`, else the signing round (see `worker dispatch`); `--round` with another kind is exit 2. The support split's gate reads these comments as the orchestrator's relays (see `worker gate`). With the support split active (#1827, #1869) a comment of any kind except `harvested` carries a `<!-- rota:from ... -->` stamp for the machine's role: first line for ordinary kinds, last line for `relay` so the relay marker stays first.

### rota item comment list
rota item comment list <ID> [--kind <question|answer|decision|feedback|scope|finding|learning|harvested|relay>]
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "comments": [{"who": string, "kind": string, "text": string}]}
exit: 2 for an invalid kind; 3 item unknown; tracker
old: hv-item-comment <ID> --list [--kind <kind>]
shim: parse rows `- <who> · <kind> · <text>` (continuation lines joined into `text`). `who` is the author in issue mode and the date in file mode.

### rota item note add
rota item note add <ID> --kind <proof|design|plan|acceptance> --body-file <path|->
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "kind": string, "changed": bool}
exit: 2 for an invalid kind or an empty body; 3 item unknown; backend (issue-only; hint: `rota design` or `rota plan`); tracker
old: hv-item-note <ID> --kind <kind> --body-file <path|->
shim: `changed` true (old skips identical writes silently). `ROTA_NOTE_LIMIT` stays an env hook for the split size.
note: the limit counts runes in each complete comment, including its marker and newline. Numbered parts reserve enough space for the final part count, including counts above 99. Splitting prefers line boundaries and cuts longer lines by rune; CRLF becomes LF and trailing newlines are dropped before splitting.
note: split from the old `--show` and `--rm` action flags (old let the last one win).
note: `acceptance` is reserved: written by `rota plan pass`, so `add` and `rm` exit 2 for it; `show` reads it.

### rota item note show
rota item note show <ID> --kind <proof|design|plan|acceptance>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "kind": string, "exists": bool, "body": string}
exit: 2 for an invalid kind; 3 item unknown; backend (issue-only; hint: `rota design` or `rota plan`); tracker
old: hv-item-note <ID> --kind <kind> --show
shim: `show` prints text, so `exists` is `body != ""` (old cannot tell absent from empty), trailing newlines stripped.

### rota item note rm
rota item note rm <ID> --kind <proof|design|plan|acceptance>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "kind": string, "changed": bool}
exit: 2 for an invalid kind; 3 item unknown; backend (issue-only; hint: `rota design` or `rota plan`); tracker
old: hv-item-note <ID> --kind <kind> --rm
shim: `changed` true (old cannot say whether a note was there).

### rota item field get
rota item field get <ID> --name <title|detail|related|milestone|repos|subsystem|since|reason|note>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "field": string, "value": string}
exit: 2 for an unknown field; 3 item unknown; tracker
old: hv-todo-field <ID> <field>
shim: `value` is stdout minus the newline.
note: two positionals become `<ID>` plus `--name` (rule 1).

### rota item field set
rota item field set <ID> --name <milestone|related|repos|subsystem|detail> --value <text>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "field": string, "value": string, "changed": bool}
exit: 2 for an unknown or read-only field, when `--value` is missing, when `--name milestone` gets a malformed ID (or a comma-separated list on the issue backend), or when `--name detail` gets an empty value (backticks only); 3 item unknown, the `--name detail` file does not exist, or `--name milestone` names an unknown milestone; 4 for a completed or archived item; backend (`--name detail` is file-only); tracker
old: hv-todo-set-field <ID> <field> <value>
shim: `value` echoes the argument; `changed` is false when the stored value already matched (the shim compares BACKLOG.md before and after). `--value ""` clears the field. `--name detail` takes an existing file path as the value, file mode only.
note: the value is a flag, not a positional, so a value that starts with `-` cannot be mistaken for a flag and `--value ""` is explicit (conventions: a flag takes the next token).
note: setting a field on a closed item is refused (4) where old returned rc 1.
note: both backends strip control and format characters from values and collapse whitespace to single spaces. File mode accepts comma-separated milestone IDs and normalizes their separator to comma-space; issue mode accepts one ID. Every ID must be valid and name an existing milestone. At the `Backend.SetField` API, field names ignore case; field-name and milestone-format validation precede storage access and item lookup, so invalid input wins over an unknown or closed item. Existence checks follow item lookup, which file mode performs under the backlog lock. The CLI keeps its own flag validation and resolves the item before calling the backend.

### rota item section set
rota item section set <ID> --name <heading> --body-file <path|->
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "section": string, "changed": bool}
exit: 2 for a missing or empty `--name` or an empty body; 3 item unknown or the body file unreadable; 4 for a closed item; backend (issue mode only: file mode refuses with a hint to edit the detail file); tracker
old: none (the orchestrator patched the issue body by hand with `gh api`)
note: replaces the `## <heading>` section (any heading level, any case, up to the next heading of the same or a higher level, so deeper subsections belong to it) or appends it before the `<!-- rota:fields -->` block; the rest of the body and the block are kept. Matching uses the item readers' heading grammar: spaces or tabs may separate words, and `files` also matches `Files touched`. Replaced headings keep their spelling. The acceptance section has one grammar (`itembody.Acceptance`) for readiness, numbering, `plan pass`, the completion and merge gates and this verb: any heading level, any case, `Acceptance` with an optional word before it, `criteria` after it and a trailing colon, e.g. `### Acceptance criteria`. `## Acceptance` wins when a body holds several. It ends at the next heading of the same or a higher level, for the gates too. `--name Acceptance` always edits it. Another `--name` in that grammar (`User acceptance`) edits the heading with that text when the body has one besides the acceptance section, and keeps its spelling; otherwise it edits the acceptance section. When the acceptance section is written, its heading becomes `## Acceptance` and its criteria are numbered, as at capture. Only `- [ ]` and `- [x]` lines are criteria; a section without one is still written, with a warning on stderr and in the envelope `warnings`. `changed` is false when the body already reads so. The current body is read first; a failed read writes nothing.
note: on the Issues backlog API, `SetField`, `SetBody`, `SetSection` and `UpdateDetail` share an open-item lookup. An unknown item says "not an open item on the issue tracker (unknown)"; a closed item is a `RefusedError` wrapping `ErrClosed`. Input validation still runs first. `UpdateDetail` trims LF newlines at both ends on both backends, keeping interior text; file mode still requires a detail file and reads and writes it under its lock.

### rota item field list
rota item field list <ID>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "fields": {"title": string, "detail": string, "related": string, "milestone": string, "repos": string, "subsystem": string, "since": string, "reason": string, "note": string}}
exit: 3 item unknown; tracker
old: hv-todo-field --dump <ID>
shim: parse the one-line JSON (keys already camel-safe).
note: the old `--dump` flag becomes the sub-verb `list`.

### rota item complete
rota item complete <ID> [--commit <hash>] [--reason <done|handed-off|blocked|dropped>] [--note <text>] [--no-proof] [--unmet-reason <text>] [--gist <text>]
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "reason": string, "commit": string, "changed": bool, "decisionLog"?: string}
exit: 2 when the library refuses the reason (File with `blocked`); 1 when the item is a decision item (`decision:` label, file `Decision:` field) and `--gist` is missing (the message names the flag), when `--gist` is given for any other item, or when the item has a bad `decision:` label; 3 unknown ID or type-letter mismatch; 4 when a `done` close has no `## Proof` row (old rc 3, bypass with `--no-proof`), or when an explicitly numbered `AC-n` criterion is unmet (`blockedBy: "unmet acceptance"`, bypass with `--unmet-reason <text>`); 5 when git has no HEAD to default `--commit`, or (file mode, a countable B/F close) when `.rota/counters.json` exists but is unreadable or does not parse (refused before the item moves); tracker
old: hv-complete <ID> [<hash>] [--reason R] [--note N] [--no-proof]
shim: stdout is empty, so `commit` is `--commit` or `git log -1 --format=%h`, `reason` defaults to `done`, `changed` is false when already completed (stderr says no-op), else true. The shim tells proof-missing from tracker-unavailable (both old rc 3) by the stderr text.
note: a `done` close requires every explicit `AC-n` criterion to have a current acceptance mark, as `plan pass` records it, backed by PASS proof or by a decision-marker comment from an author with write access. A ticked checkbox alone is not a mark. Proof and acceptance notes count only from the current user or an author with push access (the rule PR verdict reports follow, #4983): `item complete`, `ship merge` and `worker done` leave out a note part from anyone else, and the refusal names that author (`ignored proof or acceptance notes from authors without push access: <login>`). A tracker that cannot say who has push access counts only the current user's notes. The refusal names every unmet criterion; `--no-proof` does not bypass it. `--unmet-reason` records the unmet ids, their text and the reason in the close comment (file mode: under `## Completed` in the item detail file). File mode has no acceptance notes, so its explicit AC ids require this override. Items without explicit AC ids and non-done reasons keep their existing behavior.
note: `--note` newlines are flattened to spaces and `--reason` defaults to `done`, as old.
note: in file mode an item with a done line (same ID and title) in `## Completed` or `ARCHIVE.md` is closed, also when an open bullet for it is still there (a squash merge of the closing branch leaves both). `backlog list`, `backlog drift`, the item verbs and `rota migrate` all use that rule, so `item complete` is a no-op for it and `item field set` refuses. The next write to `BACKLOG.md` removes the open bullet. An open bullet with the ID of a done line but another title is another item (two checkouts gave out one ID): it stays open and in the file, and a warning names the ID.
note: `--reason blocked` differs by backend (#2783, #5201), and `Capabilities` does not express it; callers read the item afterwards instead of assuming. File mode refuses it (`ErrInvalid`): the file backend never closes an item as blocked, so the bullet stays open and nothing is written. Issues mode closes nothing: the issue stays open, gains the `blocked` label and a `blocked` comment (`Closed` false, the label in `Labels`), and a repeat is a no-op (`changed` false). Neither runs the proof or acceptance gate. Both backends validate the reason at `Complete` entry: a reason outside `done|handed-off|blocked|dropped` (including empty) is `ErrInvalid` before anything is written. Other reasons close on both backends, and `Get` returns the reason and note a closed item was completed with (on issues, read from the `Closed:` close comment; an issue closed elsewhere reads as `dropped`). `TestBlockedCompletion` and `TestCompleteReasonMatrix` pin this.
note: `--gist` is the one-line summary of a decision item. After the close, `- <ID>: <gist>` is appended under `## Decisions` in the item's milestone plan (the section is created when missing), and `decisionLog` is that milestone's ID. A repeat adds no second line, so a retry after a lost response is safe. An item with no milestone logs nothing (`decisionLog` is `""`, the text says so). The checks run before the close, so a refusal leaves the item open. If the close succeeds but logging the decision fails, the failure envelope keeps the close result (`id`, `type`, `reason`, `commit`, `changed`), including on exit 5; `decisionLog` is absent. The close is not rolled back.

### rota item reopen
rota item reopen <ID>
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "changed": bool}
exit: 3 item unknown; 5 (file mode, a countable item) when `.rota/counters.json` exists but is unreadable or does not parse (refused before the item moves); tracker
old: hv-uncomplete <ID>
shim: `changed` is false when stderr says `noop: ... already active`, else true.
note: in file mode every done line of the item (same ID and title) is removed from `## Completed` and `ARCHIVE.md`, since one left behind would still close it, and one open bullet stays.

### rota item rm
rota item rm <ID>... [--scrub-archive] [--apply]
repo: scoped
data: {"applied": bool, "items": [{"id": string, "type": "B"|"F"|"T", "todoEntry": bool, "crossRefs": number, "detailFile"?: string, "planFiles": []string, "archive": bool, "activeBranch"?: string}], "changed": bool}
exit: 3 when any ID is in neither BACKLOG.md nor ARCHIVE.md; 4 when `--apply` is given and an ID is active on a branch (old rc 2; failure `data` is `{"blockedBy": "active", "id": string, "activeBranch": string, "changed": false}`); backend (file-only; hint: `rota item complete <ID> --reason dropped`)
old: hv-rm [--force] [--scrub-archive] <ID1>,<ID2>,... (`--apply` maps to `--force`; no `--apply` runs old without `--force`)
shim: parse the per-ID plan or `removed:` lines into `items`; `applied` is true when `--apply` was given; `changed` equals `applied`. A preview with no `--apply` adds the warning `preview only; pass --apply`. Old refuses a preview of an active ID (rc 2, no plan), so until the port the shim fills that item from `.rota/status.json` (`id`, `type`, `activeBranch`; other fields empty) and previews the other IDs through old; smoke asserts only those three fields for an active ID.
note: the preview always shows and exits 0, and `activeBranch` marks an active ID. Only `--apply` refuses it (4). Old `--force` also stripped an active stream; 5.0 drops that, so an active item can only be removed after `rota status rm <branch>`.

### rota item shipped
rota item shipped <title>...
repo: scoped
data: {"found": bool, "titles": [{"title": string, "hits": [{"level": "strong"|"medium"|"path", "hash"?: string, "subject"?: string, "tokens"?: []string, "token"?: string, "path"?: string}]}]}
exit: 1 when no title has shipped-looking evidence (`found` false); 2 when no title is given. Exit 0 means ship evidence was found, and `data.titles[].hits` names it.
old: hv-capture-audit <title> [<title>...]
shim: old rc 2 (evidence) becomes 0, old rc 0 (nothing) becomes 1, old rc 1 (no titles) becomes 2; parse `=== title ===` blocks and `[STRONG]`, `[MEDIUM]`, `[PATH]` lines into `titles` (titles with no hits are listed with empty `hits`). Runs in the caller's cwd git repo, but like every verb it needs a `.rota/` root above it (conventions), so a bare fixture needs an empty `.rota/`.
note: renamed from `item audit` so the exit follows the predicate in the name (rule 6): `shipped` holds when evidence is found. This inverts old rc 0 and 2. The A9 rewrite of `rota-capture/SKILL.md` lines 104 to 112 must flip its branch: it branches on the old helper's meaning (rc 2 = evidence, rc 0 = none, rc 1 = usage), and under `item shipped` 0 = evidence, 1 = none, 2 = usage. Blank titles are ignored.

### rota backlog list
rota backlog list [--grep <pattern>]
repo: scoped
data: {"inProgress": [{"id": string, "type": "B"|"F"|"T", "title": string, "branch": string, "startedAt": string, "repo"?: string}], "bugs": [{"id": string, "priority": string, "title": string, "onHold": bool, "related": []string, "milestone"?: string}], "features": [{"id": string, "size": string, "title": string, "onHold": bool, "related": []string, "milestone"?: string}], "tasks": [{"id": string, "title": string, "onHold": bool, "related": []string, "milestone"?: string}], "clusters": [[]string]}
exit: tracker (works under both backends)
old: hv-backlog [--grep <pattern>]
shim: parse the markdown tables (`### In Progress`, `### Bugs`, `### Features`, `### Tasks`) into the lists, `Related` cells `[F3], [B1]` into `["F3","B1"]`, and `### Clusters` bullets into ID arrays; the placeholder lines become all-empty lists. Items active in status.json appear only in `inProgress`. `--grep` is a case-insensitive substring of the raw bullet; `--grep ""` is unfiltered; in-progress rows are never filtered.
note: Single spelling `--grep <pattern>` (the `--grep=<p>` form still parses under Go `flag`).
note: `related` entries use the rule-11 `id` spelling, so in issue mode they are bare issue numbers.
note: In issue mode, active references (`12`, `#12`, `B12`) resolve to the same row for its full title, type fallback and exclusion from its type table. Umbrella references respect the stream repo unless the reference names a repo itself. In file mode, active titles keep the text before the first period, including the tag; completed bullets still supply titles, and unknown IDs show `?`.
note: Bug, feature and task rows keep `title` unchanged and carry `onHold`: true when the issue has the configured `issues.labels.onHold` label, false otherwise (including file mode). Plain text output appends ` (on hold)` to held titles for display; it is not part of the stored title or the `--grep` search.

### rota backlog ids
rota backlog ids --milestone <id>
repo: scoped
data: {"milestone": string, "ids": []string}
exit: tracker
old: hv-todo-by-milestone <id>
shim: one ID per stdout line into `ids`, backlog order, open items only; a multi-valued `Milestone: M01, M03` matches either.
note: the milestone is a required flag, not a positional, per the tree; an unknown milestone returns an empty list, not 3, as old.

### rota backlog milestones
rota backlog milestones <ID>...
repo: scoped
data: {"milestones": []string}
exit: tracker
old: hv-find-milestone-for-items <ID> [<ID>...]
shim: one milestone per stdout line, unique, numerically sorted, open sections only; unknown or untagged IDs are skipped silently.

### rota backlog drift
rota backlog drift
repo: scoped
data: {"drift": [{"id": string, "type": "B"|"F"|"T", "commits": [{"repo": string, "hash": string, "subject": string}]}], "symbolDrift": [{"id": string, "type": "B"|"F"|"T", "symbols": []string, "files": []string}]}
exit: backend (file-only)
old: hv-todo-drift
shim: rename `symbol_drift` to `symbolDrift`, always emit both keys (old drops `symbol_drift` and emits `{"drift": []}` when there are no open IDs). In an umbrella without `--repo`, all registered sub-repos are walked; with `--repo`, the shim keeps only that repo's commits.

### rota backlog backfill
rota backlog backfill
repo: scoped
data: {"stamped": number, "changed": bool}
exit: backend (file-only); 5 when no git repo has a HEAD commit
old: hv-backfill-since
shim: `stamped` is the printed integer (0 when silent) and `changed` is `stamped > 0`.
note: split from `backlog drift --backfill`, because it writes `Since:` stamps and returns a different `data` shape. It is a one-shot that silences drift false positives, and drift keeps no `--backfill` flag.

### rota backlog archive
rota backlog archive [--days <n>]
repo: scoped
data: {"days": number, "moved": number, "changed": bool}
exit: backend (file-only)
old: hv-archive-old [<n>]
shim: `days` defaults to 5; `moved` is the printed count (0 when there is no output because BACKLOG.md or `## Completed` is missing); `changed` is `moved > 0`.
note: Ported on the maintainer's decision (the triage had it as a delete). Moves `## Completed` lines older than `--days` to `.rota/ARCHIVE.md`.

### rota backlog stale
rota backlog stale --kind <map|knowledge|todo> [--days <n>]
repo: scoped (scope S for `--kind knowledge`; see the note)
data: {"kind": string, "days": number, "entries": [{"name": string, "date": string|null}], "skippedUndated": number (todo only)}
exit: 2 when `--kind` is missing or not map|knowledge|todo; 5 when `--kind map` finds a map directory or file it cannot read
old: hv-staleness <kind> [--days <n>]    (`--kind` is the old positional)
shim: each stdout line `<name> <YYYY-MM-DD>` becomes an entry; the literal `unknown` becomes null. `days` defaults to 90. `skippedUndated` (kind todo only) counts open items with no usable Captured date, which cannot be aged; the text adds one line when it is above 0. Test hook `--today` becomes env `ROTA_TEST_TODAY=YYYY-MM-DD`, passed through as `--today`.
note: the verb stays under `backlog stale`, as the tree says, though map and knowledge are not backlog data. `kind` is a flag (rule 1).
note: `--kind knowledge` dates the topics of one file, S's KNOWLEDGE.md. With `--repo <name>` that is `.rota/knowledge/<name>/KNOWLEDGE.md` and no umbrella topic. Without `--repo` it is the sub-repo's file when the working directory is inside a registered sub-repo, otherwise `.rota/KNOWLEDGE.md`; no form covers several files. `--kind map` always reads the umbrella `.rota/map/`; for `--kind todo`, scope follows the backlog (a file-mode umbrella keeps one backlog, issue mode narrows to `--repo`).

### rota summary
rota summary
repo: scoped
data: {"backlog": {"bugs": number, "features": number, "tasks": number}, "active": [{"items": []string, "branch": string, "worktree"?: string, "repo"?: string, "since": string}], "recent": [{"id": string, "type": "B"|"F"|"T", "date": string, "reason"?: string}], "milestones": [{"id": string, "title": string}], "knowledge"?: {"count": number, "topics": []string}, "decisions"?: {"count": number, "topics": []string}, "archive"?: number}
exit: tracker
old: hv-summary
shim: parse the labelled lines (`Backlog:`, `Active:` one per entry, `Recent:` top 3, `Active milestones:`, `Knowledge:`, `Decisions:`, `Archive:`); an absent line gives an empty list or an absent object. `topics` holds the names as printed (old truncates to a few). The placeholder `No .rota/ yet` becomes the root-not-found error (3).

### rota labels sync
rota labels sync [--apply]
repo: scoped
data: {"apply": bool, "writable": bool, "changed": bool, "changes": [{"kind": "missing"|"metadata"|"default-overlap"|"unused-claim"|"unknown", "name": string, "description": string, "color": string, "current"?: {"name": string, "description": string, "color": string}}]}
exit: 4 `blockedBy: backend` with the file backend (there are no tracker labels); 5 when the tracker cannot list label definitions; tracker
old: none (#2136)
note: dry run by default: no tracker writes, including when labels are missing. The registry resolves configured names, project extras and review labels. All open issues are read without backlog filters to identify claim labels still in use; a closed issue does not keep a claim definition active. A read failure stops before any writes.
note: registry definitions and open prefixes use the issue tracker's label-name rule, as the doctor labels check does. A case variant on GitHub, Linear or It's a Plan is recognized and can report metadata drift; GitLab and Jira match exactly. Existing spelling is preserved.
note: with --apply, GitHub, GitLab and Linear create missing fixed labels and finite families and correct descriptions and colors of known labels. Open prefixes update existing definitions only. Tracker defaults that overlap rota labels, unused claim definitions and unknown labels (including retired names) are report-only: never changed, renamed or deleted. Jira and It's a Plan support names only and stay report-only even with --apply; writable is false and metadata differences are omitted. changed is true after any successful upsert; an apply failure returns the measured changes and whether earlier writes succeeded.

### rota issues label
rota issues label <issue|key> (--add <name>... | --remove <name>...)
repo: scoped
data: {"issue": number|string, "label": string, "action": "add"|"remove", "changed": bool}  (several labels: {"issue", "labels": [{"label", "action", "changed"}], "changed"})
exit: 3 when the issue does not exist upstream (the forge CLI says not found) or no provider resolves (a local forge); 4 `blockedBy: forge` when the origin names no forge (forge rule, actor); tracker (works under both backends, so there is no `backend` exit)
old: hv-issues-label <apply|remove> --issue <issue> --label <name> [--repo <name>]
note: `issue` is a number for a numbered issue (GitHub, GitLab) and the key text, a string, for a key-based tracker's issue (`PROJ-123`). Same for `issues close`.
note: (#2571) `--add` and `--remove` are repeatable, one of them per call as before. Every label given applies, in the order given; one label keeps the single-label data shape, several report `labels` and `changed` true when any changed. A label named twice is exit 2 and changes nothing. A failure after some labels applied names them in the error (`already applied: ...`).
shim: `--add` maps to `apply`, `--remove` to `remove`; stdout is empty, so `changed` is true on rc 0 (old cannot report a no-op); the Go port reports the real value. Config `issues.autoCreateLabel` (default true) still governs label creation. Old exits 5 for a missing issue or provider; both are 3 now.
note: the subcommand `apply|remove` becomes the flags `--add` and `--remove` (exactly one), and the issue number becomes the positional.

### rota issues imported
rota issues imported [--for-repo <name>] [--open-only]
repo: none
data: {"entries": [{"provider": "github"|"gitlab", "repo": string|null, "issue": number, "itemId": string, "status": "open"|"archived"}]}
exit: implied only. With `--open-only`, entries `gh` or `glab` cannot resolve are dropped, as old.
old: hv-issues-imported [--repo <name>] [--open-only]
shim: wrap the array in `entries` and rename `item_id` to `itemId`; `--for-repo` maps to the old `--repo`. Scans BACKLOG.md, ARCHIVE.md and `.rota/{bugs,features,tasks}/*.md` for `GH: #N` and `GL: #N`; a multi-repo `Repos:` list yields one entry per repo.
note: `repo: none`, because the verb reads the umbrella-root files and filters on a field; the old `--repo` filter is renamed `--for-repo` so it can't collide with the global flag.

### rota issues close
rota issues close <issue|key> --commit <sha> [--item <ID>]
repo: scoped
data: {"issue": number|string, "commit": string, "changed": bool}
exit: 3 when the commit is not found, the issue does not exist upstream (the forge CLI says not found) or no provider resolves (a local forge); 4 `blockedBy: forge` when the origin names no forge (forge rule, actor); tracker (works under both backends, so there is no `backend` exit)
old: hv-issues-close --issue <issue> --commit <sha> [--item <ID>] [--repo <name>]
shim: stdout is empty (gh output passes through), so `changed` is true on rc 0 (old cannot report "already closed"); the Go port reports the real value. Old exits 5 for a missing issue or provider; both are 3 now. The comment posted is `Closed by rota: shipped in <short-sha>[ ([<ITEM>])]`, then a blank line and the marker `<!-- rota:done -->`. Global `--repo` maps to old `--repo`.
note: the issue number moves from `--issue` to the positional.

### rota issues provider
rota issues provider
repo: scoped
data: {"provider": "github"|"gitlab"|"local"}
exit: implied only. `issues.source` `github` or `gitlab` answers outright. Otherwise the forge answers by the forge rule, as a reader: an origin naming no forge is `github` with the stderr note. `issues label` and `issues close` resolve as actors: a local forge is exit 3 as before, an origin naming no forge is exit 4 `blockedBy: forge` (forge rule).
old: hv-issues-provider [--repo <name>]
shim: the single stdout word becomes `provider`.

### rota work start
rota work start <ID>[,<ID>…] [--branch <name>]
repo: scoped
data: {"branch": string, "base": string, "isolation": "branch"|"worktree", "worktree": string|null, "items": [{"id": string, "claim": "claimed"|"held"|"none"|"dropped", "ready": bool, "missing": []string}], "swept": []string, "changed": bool}
exit: 2 when no ID is given; 3 when an item is unknown or no base branch resolves; 1 when the tree has a change other than a tool-generated sibling, one of rota's own backlog files or the target's own design or plan file, or when one of those files cannot move to the base: git cannot carry it, the base lacks the source file of a sibling, another worktree has the base checked out, or the base is a remote ref and no local branch (`data.dirty` lists the paths), or when the base does not hold an item (`data.absent` lists the IDs), or the repo has no commit yet; 4 when `ROTA_SLOT` is set (`blockedBy: "round worker"`) or the project is an umbrella (`blockedBy: "umbrella"`), before any change; 4 when `--branch` names another branch than the one every item is already in work on (`blockedBy: "active"`, with `activeBranch`); 4 when the branch exists with no `status.json` entry and is not the item's own (`blockedBy: "exists"`, pass `--branch`, or run the hinted `rota status add`, which carries `--worktree` when the branch is checked out in another work tree); 4 when run in another cycle's worktree (`blockedBy: "worktree"`); 4 when another worker holds every item (`blockedBy: "claimed"`; the message names each holder and the hint the `rota item release <ID> --as <holder>` that ends a finished claim); 5 when git fails; tracker
note: the bookkeeping head of `/rota-work` (Steps 1, 3 and 5) in one call. It runs the clean-tree guard, commits a dirty tree made only of tool-generated siblings, rota's own backlog files or the target's `.rota/designs/<ID>.md` and `.rota/plans/<milestone>-<ID>.md` by name (`swept`), names the branch (`--branch`, else the branch the item is already in work on, else `rota/<first ID, lowercased>-<slug of its title>`), creates it from the base per `work.isolation` (`branch` checks it out, `worktree` adds `.claude/worktrees/<branch>`), registers it with `rota status add`, and on a tracker backend runs `item ready` and `item claim --as <branch>` per item. File plans always require a milestone (e.g. `M01-B07.md`); the sweep groups that plan under item `B07`, and another item's plan or a slice plan remains a user change. An item another worker holds, or one in work on another branch, is `dropped` and the run goes on with the rest; only the other items are registered.
note: a fresh cycle is always cut from `data.base`, never from the branch that is checked out, so an earlier cycle's commits stay out of it. `base` is what `git base` prints; when the checkout is on a `milestone/<id>` branch, the cycle starts there and `base` names that branch. With files to sweep and another branch checked out, the verb checks out the base first and commits them there, so later cycles see a captured item and its ID. In `worktree` isolation with nothing to sweep the root checkout stays on its branch.
note: before a fresh cycle on `base` the verb fetches `<git.remote>/<base>`, best effort: a failed fetch is a warning when that ref exists and silent when it does not. When the remote base is strictly ahead of the local one, the cycle starts there, and the local base is fast-forwarded first (the text output says so), so that a later `<base>..<branch>` holds only the cycle's own commits. The local base stays where it is when another worktree has it checked out. A local base with commits of its own stays the start; when it and the remote base have diverged, a warning names the `git merge` that joins them. Files to sweep that differ between the checkout and the remote base are refused before any change (`data.dirty`), and so is an item that the remote base no longer holds (`data.absent`). A `milestone/<id>` checkout is neither fetched nor moved.
note: on the file backend a fresh cycle's start commit, plus the backlog files swept onto it, must hold every item it works on. An item recorded only on the checked-out branch, for example committed with an earlier cycle's close, is refused before any change: on the new branch no verb would find it, and the next capture there would reuse its ID. Land that branch and update the base first. The check is skipped when git does not track `.rota/BACKLOG.md`.
note: rota's own backlog files are the tracked files the file backend's verbs (`item create`, `item complete`, `ship finish`, `backlog archive`) write and do not commit: `.rota/BACKLOG.md`, `.rota/ARCHIVE.md`, `.rota/counters.json`, the item detail files `.rota/{bugs,features,tasks}/<ID>.md` and `.rota/milestones/<MID>.md` (`backlog.OwnsPath`). They go into one `chore: record backlog changes` commit, whatever item is the target. A hand edit in one of them is committed with it, so the text output names every swept path (`committed: …`). Any other file under `.rota/` stays a user change. The paths are matched from the project root, like the target's design and plan: in a project below the repository root its own files are swept, and the `.rota/` files of another project in the repository are user changes. Tool-generated siblings match anywhere in the repository. `git guard clean` has no such exception: it commits nothing, and a worktree cut after it would lack the captured item.
note: fresh cycles treat `*.xcodeproj/project.pbxproj` edits as user changes, regardless of their contents. They refuse before any sweep, claim, branch creation or registration, including when generated siblings are also dirty. Harmless-regeneration judgment stays in the skill's explicit sweep procedure.
note: the clean-tree guard skips the repository's registered linked worktrees (`git worktree list`) while they are untracked, so an earlier cycle's worktree in a project whose `.gitignore` lacks `.claude/worktrees/` does not refuse the next item.
note: it does the same from any directory of the project: `swept` and `data.dirty` paths are relative to the repository root, `worktree` to the project root, in a cycle's worktree to that of the main checkout.
note: run in a cycle's worktree (`.claude/worktrees/<branch>` with that branch checked out), the verb only resumes the item in work on that branch. For any other item, also beside the worktree's own, it exits 4 (`blockedBy: "worktree"`) before any change, and the hint names the main checkout to run it in. In any other worktree, one that Claude Code made under `.claude/worktrees/` included, the verb works in that worktree.
note: an item's own cycle is the first `status.json` entry that lists it and whose branch exists, else the branch its earliest open claim names when the account that runs the verb wrote the claim comment, the name is a valid branch name, and that branch exists locally and is merged into neither the base nor its remote ref. Any other claim gives no branch, a teammate's with their branch checked out here included, and the `exists` or `claimed` refusal stands; so does every claim when the tracker cannot name the current user. The verb resumes it whatever the item's title says now, checks it out or adds its worktree again, and registers it again when `ship finish` had removed the entry. No clean tree is needed and nothing is swept. A merged branch is not resumed. A squash merge is not seen as merged: release that claim first.
note: idempotent. With a `status.json` entry for the branch already present it creates nothing, registers only an item the entry lacks, checks the branch out when it is not current, claims again (no second claim, but a `changes-requested` or `needs-review` item goes back to `in-progress`) and reports `changed: false` when nothing moved.

### rota status add
rota status add <branch> --items <csv> [--worktree <path>] [--if-absent]
rota status add <branch> --items <csv> --repos <csv> [--worktrees <csv>] [--if-absent]
repo: scoped
data: {"branch": string, "entries": [{"repo": string|null, "items": []string, "worktree": string|null, "startedAt": string}], "changed": bool}
exit: 3 when a `--repos` name, or a global `--repo`, is not a registered sub-repo; 2 for `--repo` with `--repos`, or for a `--worktrees` length that differs from `--repos`
old: single: hv-status-add [--if-absent] [--repo <r>] <branch> <items-csv> [<worktree>]; multi: hv-status-add-multi [--if-absent] --branch <branch> --items <csv> --repos <csv> [--worktrees <csv>]
shim: read the written entries back from `.rota/status.json` for `entries`; `changed` is false only when `--if-absent` met an existing (branch, repo) entry, otherwise true (an existing entry is replaced, with a new `startedAt`). Repo names are validated by `hv-resolve-repos` for both forms; `--repos` accepts spaces after commas.
note: every `status` verb, `backlog list` and `work start` use the main checkout's `.rota/status.json` and `.rota/handoff/` when run in a cycle's worktree, which is one at `.claude/worktrees/<branch>` with that branch checked out or being rebased (`rotatree.StateRoot`). Any other linked worktree, a round slot or a Claude Code session's worktree included, uses its own; so does a cycle's worktree while another branch or, outside a rebase, a detached commit is checked out there. Entries that an older rota left in the cycle worktree's own file are never moved or deleted: these verbs warn with the file and the streams while the main checkout's file lacks them.
note: single-repo `--repo` is now validated (3), per the conventions, where old `hv-status-add` accepted any name (smoke 16:88 depends on that).

### rota status rm
rota status rm <branch>
repo: scoped
data: {"branch": string, "removed": number, "handoffRemoved": bool, "changed": bool}
exit: implied only
old: hv-status-remove [--repo <r>] <branch> (`--repo` must come first)
shim: count entries and check the handoff path before and after for `removed` and `handoffRemoved`; `changed` is `removed > 0 || handoffRemoved`. Without `--repo`, only entries with repo null are removed; umbrella-tagged entries stay. Also deletes the branch's handoff note.

### rota status show
rota status show [<branch>]
repo: scoped
data: {"branch": string, "active": bool, "repo": string|null, "items": []string, "worktree": string|null, "startedAt"?: string}
exit: implied only. A branch with no entry returns `active: false`; no active stream gives an empty `entries`.
old: hv-status-repo-for <branch>
shim: old returns only the repo name, so the shim reads the matching entry from `.rota/status.json` (first entry by branch) and fills the rest; an empty stdout with no entry gives `active: false`.
note: not-active is `active: false` with exit 0, not 3, because skills call this to read the repo name and old returned empty.
note: the global `--repo` narrows the match to that (branch, repo) pair, which the old helper could not do.
note: without a branch the data is `{"entries": [{"branch": string, "repo": string|null, "items": []string, "worktree": string|null, "startedAt": string}]}`, every entry in file order (with `--repo`, that sub-repo's), so a branch active in several sub-repos has one entry for each. The text is one tab-separated line per entry in that field order, with `-` for an empty field.

### rota status handoff
rota status handoff <branch> [--canonical]
repo: scoped
data: {"branch": string, "path": string|null, "exists": bool}
exit: implied only. A read miss returns `path: null`.
old: hv-resolve-handoff [--repo <r>] [--write] <branch>
shim: read mode: stdout path or empty (null, `exists` false); `--canonical`: the path is returned without probing, `exists` is whether the file is there. Paths are relative to the project root, branches with `/` stay literal, and `--repo` gives `<branch>@<repo>.md`, falling back to `<branch>.md` in read mode.
note: in a cycle's worktree `path` is absolute, since the note is the main checkout's. A note in the worktree's own `.rota/handoff/` is left there and named in a warning. The orchestrator's note (`<base>.md`) is not shared: the SessionStart hook reads it only in the checkout the session starts in.
note: `--write` becomes `--canonical`, because the verb never writes anything.

### rota refactor age
rota refactor age
repo: scoped
data: {"features": number, "bugs": number}
exit: implied only
old: hv-refactor-age
shim: the JSON passes through unchanged (zeros when `since_refactor` is absent).
note: in issue mode the data is `{"closed": number}`, the count of non-refactor issues closed since the review time that the round's architecture check uses (exit 5 when the forge cannot be read).

### rota refactor reset
rota refactor reset
repo: scoped
data: {"changed": bool}
exit: 5 when `.rota/counters.json` exists but is unreadable or does not parse
old: hv-refactor-reset
shim: read `hv-refactor-age` first; `changed` is true when either count was non-zero.
note: in issue mode the verb stamps the current time as the review time, so the issues closed so far stop counting; `changed` is true when the count was non-zero or could not be read.

### rota refactor targets
rota refactor targets
repo: none
data: {"umbrella": {"hasCode": bool}|null, "subRepos": [{"name": string, "path": string}]}
exit: implied only
old: hv-refactor-targets
shim: the JSON passes through (single repo is `{"umbrella": null, "subRepos": []}`); `path` is absolute, `subRepos` sorted by name. Runs in the caller's cwd (no self-locate).

### rota migrate issues
rota migrate issues [--apply] [--limit <n>]
repo: none
data: {"applied": bool, "operations": [{"action": "create-milestone"|"create-issue"|"adopt"|"note"|"set"|"rewrite"|"skip", "text": string}], "map": object, "migrated": number, "total": number, "changed": bool}
exit: 3 when BACKLOG.md is missing; 4 in umbrella mode, or with `blockedBy: "ambiguous"` when something else on the tracker carries the ID of a milestone to create (`changed` is true when the run had already written); 5 on an unreadable source file or unlistable source directory, naming the path with a permissions/contents fix hint and no bugreport entry; tracker (on tracker exits 5 and 6, `.rota/issue-map.json` keeps the progress, a re-run resumes, and the message ends with `N of M migrated`, since those exits carry no failure data)
old: hv-migrate-issues [--dry-run | --apply] [--limit <n>]
shim: parse the op lines (`create milestone ...`, `create issue ...`, `adopt ...`, `note ... on ...`, `rewrite Related ...`, `rewrite body of ...`, `skip ...`) into `operations` by their first word, with `text` the rest; an open item whose bullet carries a `GH: #N` / `GL: #N` tag is `adopt`ed, not created: the map entry points at issue N, its type and size/priority labels are added, and the issue's title and body stay; `map` is the JSON after `would-be map:` in preview, or the contents of `.rota/issue-map.json` after `--apply`; `changed` is true when `--apply` changed state: it created an item or milestone on the tracker, wrote `.rota/issue-map.json`, or froze `.rota/BACKLOG.md` (a freeze-only run counts, because freezing is a state change; orchestrator ruling on #117). `--limit` must be digits (else 2). Writes are paced at a fixed 1000 ms. With `--apply` the old verb also freezes `.rota/BACKLOG.md` and hints `rota config set issues.source <provider>`.
note: (#27) with `--apply`, once every item exists, a mid-round `.rota/workers.json` is remapped through the map: a slot's `task` and a queued PR's `issue` that name a migrated file-mode ID (`B31`) become its issue number (`31`), each reported as an output line, not an `operations` entry: `remap slot <name> task <old> -> #<n>` or `remap queued PR <pr> issue <old> -> #<n>`. `claimId` (`<agent>@<round>`) is not an item ID and stays. No registry file means nothing to remap; an ID with no map entry is left alone.

note: once every item exists, the body of each created issue is written again from the source text with the new IDs, as `#N` in `## Depends on` (a tracker key on a key-based source). A dependency that is not migrated leaves the section and is listed above the detail text. The step is `body` in the map entry's `done`. It skips adopted issues, closed issues, and issues of an earlier run when `.rota/BACKLOG.md` is already frozen.

note: preview and apply fail with the source path on unreadable detail, proof, design, plan, milestone or slice files, or a source directory listing failure other than absence. Planning finishes before tracker construction, progress writes or backlog freezing. Missing optional sources and readable blank artifacts keep their existing handling.

### rota migrate source
rota migrate source [--apply]
repo: none
data: {"applied": bool, "planned": bool, "changed": bool, "source": string, "forge": string, "removed": [string], "unresolved": bool}
exit: 5 when the config is corrupt
old: none (new in #797)
note: replaces the legacy `backlog.backend` and `issues.provider` with `issues.source` and `forge.provider`. `backlog.backend: file` becomes `issues.source: file`; `backlog.backend: issues` plus `issues.provider` becomes `issues.source: <provider>`, `auto` read from the `origin` remote; an explicit provider the origin would miss also becomes `forge.provider`. Both legacy keys are removed. Without `--apply` it only reports (`planned` true, `changed` false). `unresolved` is true when the provider is `auto` and the origin names neither github nor gitlab: the keys stay and the message says to set `issues.source` by hand. A second run changes nothing.
