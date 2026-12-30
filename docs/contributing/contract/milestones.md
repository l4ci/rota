---
refs:
  - internal/artifact/docs.go
  - internal/milestone
  - internal/cli/milestone.go
  - internal/cli/plan_pass.go
  - internal/cli/acceptance_marks.go
  - internal/debugctr
---

## A6: milestones, plans, designs, spikes, proof, debug

File-backed document reads (`milestone show`, `plan show`, `design show`, `spike show`,
`debug session show`) and document stat/update/remove failures (`milestone put`, `plan put`,
`plan rm`, `design put`, `design rm`, `spike finish`, `debug session rm`) exit 5 (`unavailable`) for non-missing filesystem errors,
including permission denial or an unsuitable file type. The message names the
path and OS error. A missing document remains exit 3 (`resolution`). This does
not change lock-file handling.

### rota milestone add
rota milestone add --title <text> --summary <text> [--depends M01,M02] [--kind <delivery|decision>]
repo: none
data: {"id": string, "changed": true}
exit: 2 when --title or --summary is missing, or `--kind` is not `delivery` or `decision`; 4 when (file mode) the minted ID already has a detail file; tracker
old: hv-vision-add "<--title>" "<--summary>" ["<--depends>"]    (title, summary, depends-csv were positionals 1, 2, 3)
shim: wraps the printed ID (`M01`) as `id`; old rc 2 and 3 both become 5, rc 4 becomes 6.
note: `--kind decision` marks a milestone of decision items (`decision:research`, `decision:grilling`): the plan gets `kind: decision` in its frontmatter plus `## Decisions` (one line per closed decision, written by `rota item complete --gist` and `rota round accept --gist`) and `## Not yet specified` (the fog). `--kind delivery` (the default) leaves the plan byte-identical to before. A decision milestone ships under the usual rule.
note: a new plan carries `## Capabilities` (one contract per bullet, tagged `(new)`, `(modified)` or `(removed)`) and `## Acceptance` with `- [ ]` criteria, as `milestone check` reads them.
note: the key is minted, so `add` takes no positional. In file mode, a lagging counter can mint an existing key: `add` refuses with exit 4, naming the detail file, and leaves that file and the overview unchanged. The counter still advances. `--depends` IDs are not validated, as old.
note: at an umbrella root in issue mode the milestone lives on the home sub-repo (`issues.homeRepo`, else the first registered): its tracking issue, plan text and slice plans. `add` mints the ID over the native milestones of every sub-repo and creates the native milestone on the home repo only (other sub-repos get theirs on first use of the ID). `list` and `active` report `shipped` only while every sub-repo's native milestone of it is closed, else `active`, and `ready` follows the adjusted status. `status` moves the home tracking issue, then opens or closes the native milestone in every other sub-repo that has one. The item reads of `status` (the ship audit, the untag on archive) and `check` cover every sub-repo too, whatever the working directory. `show` and `put` act on the home plan. No `--repo` is needed for any of these.

### rota milestone list
rota milestone list
repo: none
data: {"milestones": [{"id": string, "title": string, "status": string, "depends": []string, "ready": bool}]}
exit: tracker
old: hv-vision-list
shim: wraps the printed JSON array as `milestones`, keys unchanged. `status` is one of planned|active|shipped|archived.

### rota milestone show
rota milestone show <id>
repo: none
data: {"id": string, "kind": "delivery"|"decision", "body": string}
exit: 2 when <id> is not `M\d{2,}`; 3 when the milestone doesn't exist; tracker
old: hv-vision-show <id>
shim: stdout (the markdown) becomes `body`. Both stores return LF line endings and exactly one trailing newline; text mode prints that body verbatim. Frontmatter line 4 stays `status:` (smoke 61 reads it).

### rota milestone put
rota milestone put <id> --body-file <path|->
repo: none
data: {"id": string, "changed": bool}
exit: 2 when <id> is malformed, --body-file is missing or the body file is unreadable; 3 when the milestone doesn't exist (hint: rota milestone add); 4 when the body has no frontmatter `id:` equal to <id>; tracker
old: hv-vision-put <id> --body-file <path|->
shim: `changed` compares `hv-vision-show <id>` before and after.
note: file mode: after writing, it regenerates the `## Items` section (a body without one gets it back). If regeneration fails, the failure envelope keeps `id` and the completed write's `changed`, including on exit 5; the write is not rolled back.
note: both modes read the body's id the same way: the first whitespace-delimited token of the first `id:` line in the frontmatter, so `id: M03 # note` names M03. Quotes are part of the token, so `id: "M03"` is refused.
note: there is no `milestone rm`, because milestones end as `archived` via `milestone status`.
note: both stores check ID format, milestone existence, then the body ID, in that order. `put` normalises line endings to LF and trailing newlines to one; `changed` compares the normalised plan text.
note: `put` and store `Update` keep the current status (the file's status, defaulting to planned, or the tracker's label status). A differing, missing or repeated `status:` field is accepted and rewritten to that status; use `milestone status` to change it. `Update` callbacks receive the same normalised text as `show`; returning that text or an error writes nothing.

### rota milestone overview
rota milestone overview --body-file <path|->
repo: none
data: {"changed": bool}; on exit 4 `{"blockedBy": "heading in body", "changed": false}`
exit: 2 when --body-file is missing, unreadable or the text is blank; 3 when `.rota/MILESTONES.md` doesn't exist (hint: rota milestone add); 4 when the text contains a heading line (`# ` or `## `)
old: none (new in T4)
note: replaces only the overview text of MILESTONES.md: everything between the optional `# ` title line and the first `## ` heading. The title, the `## Active milestones` list and the milestone entries are untouched, and `milestone index` keeps the new text. The file is tracked in file and issue mode alike, so the verb needs no tracker and does not branch on mode. `changed` is false when the text is already in place. Surrounding blank lines in the body are trimmed.

### rota milestone status
rota milestone status <id> --to <planned|active|shipped|archived> [--force] [--branch keep|delete]
repo: none
data: {"id": string, "status": string, "changed": bool}; on exit 4 `{"blockedBy": "unfinished milestone", "changed": false, "open": []string, "unticked": []string}`
exit: 2 when <id> is malformed or --to is missing or not one of the four; 3 when the milestone doesn't exist (checked before any branch step, so nothing on origin changes); 4 when `--to shipped` and the milestone still has an open child item (the set `milestone check` reads) or an unticked `- [ ]` criterion in its own body, with a hint naming `rota milestone check <id>` and `--force`; 4 when `--to shipped` finds commits on `milestone/<id>` that are not on the base (the message lists the newest ten and counts the rest, the hint names `/rota-release` and `--force`; the status and the branch are unchanged); 4 when a branch step is refused: the push of `milestone/<id>` was rejected (including a protected branch; the message names the branch and the status is unchanged), or `--to planned` from active finds `milestone/<id>` holding commits that are not on the base; 5 when origin cannot be read for the branch (`ls-remote` or `fetch` fails; unavailable); 2 when `--to archived` finds `milestone/<id>` on origin and `--branch` is missing, or `--branch` is not keep or delete; tracker
old: hv-vision-status <id> <to>    (--to was positional 2)
shim: `changed` compares the `status:` line (`hv-vision-show`) before and after. The old helper also runs hv-vision-index on every call, and the new verb keeps that side effect, with `changed: false` too. If index regeneration fails after the status write, the failure envelope keeps `id`, `status` and the status write's `changed`, including on exit 5; the status is not rolled back.
note: shipping records a closing summary: closed child items (in an umbrella those of every sub-repo, the ones outside the home sub-repo as `<repo>:<n>`), milestone acceptance checkbox status and the `## Decisions` list. It is the tracking issue's closing comment on the issue backend and `## Shipped` in the file milestone.
note: in an umbrella, `changed` is true when any sub-repo was written, also when only another sub-repo's native milestone moved.
note: `--force` skips the ship audit and ships with an unmerged milestone branch; a warning then lists the commits that deleting the branch drops, the newest ten and a count of the rest. `planned`, `active` and `archived` never run it. The audit does not look at proof rows per item.
note: the milestone branch. Projects with an origin remote keep `milestone/<id>` there; no origin or no git repository means no branch step. In an umbrella the branch step acts on the sub-repo of the working directory only, and there is none at the umbrella root. `--to active` cuts it from the resolved base branch, `origin/<base>` when that exists (`git.baseBranch`, else main, master, trunk, origin/HEAD) and pushes it before the status is written; an existing branch is reused as it is, and a base that does not resolve is exit 3. `--to shipped` deletes it after the status is written, and refuses before the write when the branch holds commits not on the base (linked issues close when their PR lands on the branch, so the audit cannot see this); it fetches the remote first, so a merge on the forge counts. A squash-merged branch keeps commits the base lacks and needs `--force`. `--to archived` needs `--branch`: `keep` renames it to `archive/milestone/<id>`, `delete` removes it (the verb never prompts, so the answer is a flag); with or without a branch, the milestone's open items lose its tag, leaving any other milestone tag in place. `--to planned` from active deletes the branch unless it holds commits not on the base, which is refused; the delete runs before the status write, so a failed delete leaves the status active and a rerun converges. A shipped or archived delete that fails after the status was written returns the error and the status stays; running the same command again repeats the step.
note: issues of an active milestone route to its branch: `rota round assign` cuts the worker branch from `origin/milestone/<id>` and records it as the slot's base, and the worker's PR opens against it. `base-drift` in `round reconcile --apply` handles a re-tag after assign (`rounds.md`).
note: the status value moves from a second positional (the tree's `status <id> <s>`) to `--to`, per rule 1.

### rota milestone active
rota milestone active
repo: none
data: {"ids": []string}
exit: tracker (the old helper's pipe failure becomes a real exit)
old: hv-vision-active
shim: splits stdout on newlines into `ids`, and `[]` when stdout is empty.

### rota milestone index
rota milestone index
repo: none
data: {"changed": bool}
exit: tracker
old: hv-vision-index
shim: `changed` compares a hash of `.rota/MILESTONES.md` and CLAUDE.md before and after. The old helper's stdout (managed-block output) is dropped.
note: with no active milestone the vision block's intro is `Project milestones live in .rota/MILESTONES.md.` in file mode and, in issue mode, says milestones are tracker milestones with a tracking issue (`rota milestone show MNN`) and `.rota/MILESTONES.md` is the index. In issue mode a MILESTONES.md that still holds `shipped` or `archived` file-mode entries counts as history, so the block reads `no active milestones` rather than `no milestones yet`.

### rota migrate milestones
rota migrate milestones [--apply]
repo: none
data: {"applied": bool, "milestones": [{"id": string, "changed": bool}], "changed": bool}
exit: 2 on a positional argument; 3 when the milestone store can't be opened; tracker
old: none (new)
note: renames `## Acceptance criteria` to `## Acceptance` and prefixes every bare top-level bullet in that section with `[ ] ` (an indented sub-bullet stays detail under its criterion), so the acceptance package can number the criteria AC-n as it does for issues. Nothing else in the body changes. Preview by default: without `--apply` it prints `<id>: would migrate` and writes nothing. `changed` is true only when `--apply` rewrote at least one body. Idempotent: a second run prints `nothing to migrate`. It goes through the milestone store, so it works on `.rota/milestones` files and on tracker milestones alike.

### rota migrate milestone-files
rota migrate milestone-files [--apply]
repo: none
data: {"applied": bool, "files": [string], "changed": bool}
exit: 2 on a positional argument; 4 in file mode (`blockedBy: backend`), where the files are the milestone store; tracker
old: none (new)
note: with milestones on the tracker no verb reads `.rota/milestones/*.md`, so files left from file mode mislead (`milestone show` says not found while the file sits there). `rota doctor` warns (`milestones`) when they exist. This verb moves them to `.rota/archive/milestones/`. Preview by default: without `--apply` it prints `would archive <file>` and writes nothing. Idempotent: a second run prints `nothing to archive`. Both `.rota/milestones` and `.rota/archive` are tracked, so after `--apply` the tree holds deletions plus untracked files: the verb warns `commit .rota/milestones and .rota/archive/milestones` and leaves the commit to the caller.

### rota milestone check
rota milestone check <MNN> [--strict]
repo: none
data: {"milestone": string, "ok": bool, "strict": bool, "belowThreshold": bool, "features": int, "criteria": [string], "uncovered": [string], "noChange": [string], "unknown": [{"item": string, "ids": [string]}], "noMigration": [{"item": string, "fields": [string]}], "badTouches": [{"item": string, "entries": [string]}], "badCapability": [{"item": string, "capability": string}], "children": {"changed": bool, "count": int, "added": [string], "removed": [string]}, "itemsRegenerated": bool}
exit: 0 when ok, or when only uncovered criteria remain and --strict is off; 1 otherwise; 2 when <id> is malformed; 3 when the milestone doesn't exist; tracker
old: none (new)
note: it reads the milestone's `## Acceptance` criteria and `## Capabilities`, then every feature issue tagged with the milestone (bugs and tasks are ignored). It needs three feature issues; with fewer it prints `below threshold: N feature items, 3 needed`, sets `belowThreshold`, and reports nothing else.
note: `noChange` lists features with no `## Change` section or a first line that is not `ADDED|MODIFIED|REMOVED|RENAMED <capability>`. `unknown` lists features whose `Serves:` cites an AC id the milestone lacks. `noMigration` lists REMOVED features missing a `Reason:` or `Migration:`, with the empty field names. `badTouches` lists `## Touches` entries that are not a listed capability, compared normalised (case and backticks ignored). `badCapability` lists features whose `## Change` line names a capability the milestone does not list, compared the same way; a RENAMED line reads `RENAMED <old> -> <new>` and names the old capability before ` -> `. `uncovered` lists criteria no feature serves: a warning by default, a failure with `--strict`. Item ids print as `rota backlog ids` returns them.
note: on the tracker backend it also regenerates the tracking issue's generated child list (see `rota item create --milestone`) and adds `data.children`: `count` issues listed, `changed` true when the list was rewritten, `added` and `removed` the refs (`#12`) the list gained and lost against the native milestone (drift). A drift line `children: list regenerated (added ...; removed ...)` joins the text output. The verdict and exit code ignore the list; a failure to regenerate is a warning. `data.children` is absent on the file backend and at an umbrella root.
note: the child list is a `<!-- rota:children -->` ... `<!-- rota:/children -->` block in the tracking issue body, after the plan and before the fields block: `- #N title` per issue in the native milestone, open and closed, in issue order, the tracking issue itself left out. `rota item create --milestone` and `rota item field set <ID> milestone` (old and new milestone) refresh it; `milestone show` and `milestone put` leave it out and keep it. It adds no sub-issue, epic or task-list link: the native milestone stays the back-reference.
note: file backend only: before reading, it regenerates the `## Items` section of every milestone file (see below). When milestone `<MNN>`'s section had drifted it sets `itemsRegenerated: true` in `data` (the key is absent otherwise, and on the tracker backend) and prints a line saying so; drift does not change the exit code. It writes the tracked milestone files, so it is a write verb in file mode.
note: a file-mode milestone file carries a generated `## Items` section: one bullet per item tagged with it, open items first in backlog order, then completed ones (`## Completed`, then `ARCHIVE.md`), `- [[B07] title](../bugs/B07.md)` (plain `- [B07] title` when the item has no detail file). A completed item carries its closure reason as a trailing mark, `- [[B07] title](../bugs/B07.md) (done)`, `(dropped)`, `(handed-off)` or `(blocked)`; `rota backlog ids --milestone` still returns open items only. `rota item create --milestone` (and `--raw-file` with a `Milestone:` field), `rota item field set <ID> milestone`, `rota item complete`, `rota item reopen`, `rota item rm` and `rota milestone put` rewrite it for every milestone file, so it agrees with the items' `Milestone:` field (each file's rows are read inside its lock, under the backlog locks, and one milestone that fails to sync does not stop the rest); `milestone put` keeps the section even when the new body has none. Text outside the section is kept; a milestone with no items and no section is left untouched. Tracker backends keep this list on the tracking issue.

### rota plan add
rota plan add <milestone>-<unit> --title <text> [--design <ID>] [--repos a,b]
rota plan add <#N|B7> --title <text> [--design <ID>] [--repos a,b]    (issue mode only: no milestone)
rota plan add --milestone <M01> --slice --title <text> [--design <ID>] [--repos a,b]
repo: none
data: {"key": string, "unitKind": "slice"|"item", "changed": true}
exit: 2 when the key is malformed, --title is missing, <ID> is not `[BFT]\d{2,}`, a key is given together with `--slice` or `--milestone`, or `--slice` has no `--milestone`; 3 when the --design document doesn't exist, a --repos name isn't registered in repos.json (the message names it), or (issue mode) a slice plan's milestone has no tracker; 4 when the key already exists; tracker
old: hv-plan-add [--repo <repos, joined ", ">] [--design .rota/designs/<ID>.md] <milestone> <unit|slice> "<title>"    (the key splits on its first `-`; `--slice` becomes the literal unit `slice`; flags go before the positionals)
shim: prints the minted key (`M01-S03`) as `key`; `unitKind` is `slice` when the old unit was `slice` or `S\d+`, else `item`.
note: `--design` takes `[BFT]\d{2,}` in file mode. In issue mode it takes an issue number (`3`) or the lettered form with any digit count (`F3`), matching issue-mode IDs (a number string, the letter in the type). Maintainer ruling, relayed by the orchestrator, round 3.
note: the first form names the key, like `show`, `put` and `rm`. `plan add --milestone M01 --slice` mints the next `S<NN>` and `data.key` returns the real one; it replaces the old `M01-slice` pseudo-key.
note: slice plans (`--slice`, an `S<NN>` key) live on the milestone tracking issue, so at an umbrella root in issue mode `plan add|show|put|rm|list` for a slice act on the home sub-repo. Item plans resolve through the item as usual.
note: the old `--repo` free-text tag list is renamed `--repos`, because `--repo` is global. It is a comma list (rule 2); the shim joins it with `, `.
note: `--design` takes a design ID instead of a `.rota/designs/…` path, and the shim builds the path.
note: in issue mode an item key may omit the milestone (`#7`, `F7`; a `#` needs quoting in a shell). `data.key` echoes the key as given, and `show`, `put` and `rm` accept the same forms. File mode still needs `M01-B07`.
note: in issue mode an item plan is a note on the item's issue, so its milestone is never validated; only a slice plan needs the milestone's tracker issue.
note: key identity follows the storage owner for every plan verb: files use the full milestone-unit key; notes use the item alone for item plans and the full milestone-slice key for slice plans. See [Plan keys and creation](../../usage/issue-backend.md#plan-keys-and-creation). An explicit `--design` must exist; notes retain the named item's design as `note:<ID>:design` for both item and slice plans. Slice creation, explicit or minted, holds a per-milestone lock through the write; replacement and removal use the same lock. Item-plan creation, replacement and removal use the canonical item-note lock. Note locks are shared through the Git common state directory, with reads refreshed after acquisition; separate clones or machines are not serialized.

### rota plan list
rota plan list [--milestone M01]
repo: none
data: {"plans": [{"key": string, "milestone": string, "unit": string, "unitKind": "slice"|"item", "title": string, "status": string, "created": string, "repos": []string}]}
exit: 2 when --milestone is malformed; tracker
old: hv-plan-list [<--milestone>]
shim: wraps the JSON array as `plans`, and splits the old `repo` string ("web, api") on `, ` into `repos` (`[]` for ""). In issue mode the helper's stderr note (`item plans live on their issues …`) becomes one `warnings` entry, and only slice plans are listed.
note: the old positional filter becomes `--milestone`, because a list verb takes no key.

### rota plan show
rota plan show <key>
repo: none
data: {"key": string, "body": string}
exit: 2 when <key> is malformed; 3 when the plan doesn't exist (stdout stays empty, so callers can test emptiness); tracker
old: hv-plan-show <key>
shim: stdout becomes `body`.

### rota plan put
rota plan put <key> --body-file <path|->
repo: none
data: {"key": string, "changed": bool}
exit: 2 when <key> is malformed, --body-file is missing or unreadable, or the body is blank (nothing written); 3 when the plan doesn't exist (hint: rota plan add); tracker
old: hv-plan-put <key> --body-file <path|->
shim: `changed` compares `hv-plan-show <key>` before and after.
note: every plan verb takes the key shape `M\d{2,}-(S\d+|[BFT]\d+)` (issue mode also `#N`, `[BFT]\d+` and an umbrella's `<repo>:<N>` for item plans), tighter than the `[A-Z]\d+` old `put` and `rm` accepted.

### rota plan rm
rota plan rm <key>
repo: none
data: {"key": string, "changed": true}
exit: 2 when <key> is malformed; 3 when the plan doesn't exist (not an idempotent no-op, because smoke 12/58 expect failure); tracker
old: hv-plan-rm <key>

### rota plan split
rota plan split <key> --task <Tn> [--child <ID>]
repo: scoped
data: {"id": string, "type": "B"|"F"|"T", "parent": string, "task": string, "changed": bool}
exit: 3 when the item, plan or task is missing; 4 on the file backend, a closed parent, a parent without `partial-slice`, or a task without valid `Serves:` criteria and `Verify:`; 5 on tracker failure
note: splits one task of a partial-slice issue's plan into a child issue with the parent's issue type. The operator sets size and risk labels on the child. The child carries only the acceptance criteria named by the task's `Serves:` line, with their original ids, the task instructions and a link to the parent. Related, milestone, repos and subsystem fields link it to the same project context. Claims are untouched. The parent plan replaces the task's implementation instructions with a delegation notice, retaining criterion coverage; its issue body records the child under `## Split tasks`. An already split task returns the same child and repairs a missing body record. Before creating a child, a plain rerun looks for an open issue whose `Split source` matches the canonical parent ID and task, and adopts it after a failed plan write. Multiple matches refuse with exit 4; select one with `--child <ID>`. Tracker writes are not transactional: if child creation succeeds but the plan write fails, failure data retains the child id and the error gives `--child <ID>` to select that existing child explicitly. The flag validates the child's parent/task source before adopting it; a failed child read reports the read error without asserting that the child exists. Shared-checkout plan-note locking serializes splits with other plan writes, but cannot serialize different machines.

### rota plan pass
rota plan pass <key> <AC-id> (--proof <sha>:<check> | --decision <comment>)
repo: none
data: {"key": string, "item": string, "ac": string, "proof": string, "changed": bool}
exit: 2 when <key> is malformed or a slice key, <AC-id> is not `AC-<n>`, the item has no such criterion or repeats an id, or `--proof` lacks a sha or a check, or `--proof` and `--decision` are both given; 3 when the item doesn't exist; 4 when no proof row matches `<sha>:<check>` or the latest match is FAIL (data `{"blockedBy": "proof", "changed": false}`), and under the file backend (data `{"blockedBy": "backend", "changed": false}`); 4 with `--decision` (data `{"blockedBy": "unmet acceptance", "changed": false}`) when the backend cannot report who has write access (only GitHub can), when the comment is not a decision-marker comment by an author with write access, or when that author's access could not be looked up; tracker
old: none (new)
note: the only way to mark an acceptance criterion met. The mark goes in the item's `acceptance` note (`- AC-<n> [v1] · <date> · <sha> · <check> · sha256:<hex of the criterion text>`), never in the body. Older rows without `[v1]` hold the criterion text and are still read. `--proof` splits on the first `:`, so the check may contain colons; it must be the same command as a `check` that `rota proof show` prints, and the sha matches a row's sha as a prefix either way (7 characters or more). Two checks are the same command when their text is equal with whitespace collapsed, or when their words are equal however they were quoted (`'go' 'test'` is `go test`, `echo 'a b'` is not `echo a b`). A check with shell syntax outside quotes (an operator, an expansion, a glob) matches only its own text. The latest matching row decides, so a FAIL recorded after a PASS refuses until a re-run records the PASS again. The marks and the proof rows count only from the current user or an author with push access (#4983); the refusal names the authors left out, and a rewrite of the note touches only the counted parts. `--decision <comment>` (an id or a `#issuecomment-<id>` URL) is the alternative to `--proof`: it writes the mark as `- AC-<n> [v1] · <date> · decision · <comment id> · sha256:<hex>` and the criterion counts as met while that comment stays a decision-marker comment by an author with write access. Re-passing a criterion replaces its mark; `changed` is false when nothing differs.
note: `<key>` names the item (`M01-B07` is B07; `#7`, `B7`, a tracker key such as `PROJ-123` and an umbrella's `web:7` also work); the issue backend is required because item notes live there. A body captured without ids is numbered (`AC-1`, `AC-2`, … in order, existing ids kept) in the same call, after the proof check passes. `rota item create` numbers new bodies on the issue backend.
note: the `acceptance` note kind is reserved: `rota item note show` reads it, `rota item note add` and `rm` exit 2.
note: acceptance marking reads fresh notes, merges the mark and writes the note under one per-item lock in the repository's shared git state directory (or `.rota` outside git). Overlapping invocations, including linked worktrees, preserve unrelated marks. Coordination is local to the repository on this machine; it does not serialize writers on other machines. Tracker I/O holds the lock; a wait exceeding 10 seconds fails without writing a stale snapshot.

### rota plan check
rota plan check <key>
repo: none
data: {"key": string, "ok": bool, "criteria": [string], "uncovered": [string], "orphans": [string], "unknown": [{"task": string, "ids": [string]}], "noVerify": [string], "warnings": [string]}
exit: 0 when `ok`, warnings or not; 1 when any list is non-empty or no acceptance id is found, and under the file backend (data `{"blockedBy": "backend", "changed": false}`); 2 when <key> is malformed or a slice key; 3 when the plan or item doesn't exist; tracker
old: none (new)
note: read-only; never writes and never exits 4. Holds the plan's Tasks against the item's `## Acceptance` ids (unnumbered lines are read as `rota plan pass` would number them). The ids come from the issue body only, as for `plan pass` and the done and merge gates; a design note's `## Acceptance` is not read. With none in the body, `ok` is false and the error names `rota item section set`, which moves them there. A plan with no task bullet gets an error naming the accepted shape, which `--help` (`data.details`) also states. A task is a top-level `- **T<n>**` bullet; its `Serves: AC-1, AC-2` sub-bullet names the criteria it delivers and its `Verify:` sub-bullet (inline text or nested bullets, not a `_(placeholder)_`) the check. `uncovered`: criteria no task serves; `orphans`: tasks with no `Serves:` id; `unknown`: tasks naming an id the item lacks; `noVerify`: tasks without a Verify step. Decision comments (#927) are filtered through the same author write-access rule as `plan pass` and the gate; a failed permission lookup leaves that comment out and `data.warnings` and text output name it (`decision author access could not be checked, so these decisions are left out: comment <id> by "<author>": <error>`), so a decision is never dropped silently. When no trust source exists (for example, GitLab, Jira, Linear and It's a Plan), every decision comment is kept and `data.warnings` and text output say `decision trust check skipped: this tracker cannot report who has write access`. The kept comments are numbered `D1`, `D2` oldest first and, when any remain, three keys appear: `decisions` (each as `D<n>: <first 60 characters>`, also printed as text lines), `uncoveredDecisions` (decisions no task cites in a `Honors: D1, D2` sub-bullet, a placeholder skipped) and `unknownDecisions` (`{task, ids}` for a cited id the item lacks); a non-empty list of either fails with exit 1. An item with no kept decision comment has none of the three keys and the same exit code as before, unless a task cites a `D<n>` anyway, which lists as unknown. `warnings` (#922) are advisory size findings that never affect `ok` or the exit code, each also printed as a `warn: ` text line: one when the Tasks section holds more than `plan.maxTasks` top-level tasks (default 3), and one per task whose `Files:` line (inline list or nested bullets, placeholders skipped) names more than `plan.maxFilesPerTask` paths (default 5); `0` turns that warning off. Both keys are non-negative integers, which `config set` enforces; a hand-edited bad value fails the check with exit 1. `<key>` resolves as for `plan pass`. `/rota-work` runs it before dispatch and stops on exit 1, but only on the issue backend and for a plan with at least one `Serves:` line; legacy plans and file-mode projects skip it.

note: fenced code examples in `## Tasks` are excluded from task, Serves, Honors, Verify and Files interpretation, including size warnings and `validate-docs`. Backtick and tilde fences may be nested under task bullets, and a closing fence may be longer than its opener. The stored Markdown and raw section body remain unchanged.

### rota plan validate-docs
rota plan validate-docs <key>
repo: none
data: {"key": string, "valid": bool, "mismatches": [{"path": string, "targetRepo"?: string, "issue": string, "suggestion"?: string}]}
exit: 2 when <key> is malformed; 3 when the plan file doesn't exist; 5 when the plan file cannot be read (including a directory at its path); backend (file-only); 70 when the plan has no parseable frontmatter (old 2)
old: hv-plan-validate-docs <key>
shim: empty stdout gives `valid: true, mismatches: []`. Otherwise it parses each `  - <path>` block: `target repo: <r>` becomes `targetRepo`, the issue line becomes `issue`, and `suggested alternative: <x>` becomes `suggestion`. Text mode prints the old stdout unchanged.
note: a classifier, not a check: mismatches exit 0 with `valid: false` and no `warnings`, because they block nothing and exit 1 would only break `set -e` callers.

### rota plan rename-check
rota plan rename-check <old> [-- <pathspec>…]
repo: none
data: {"files": []string}
exit: implied only. No match, a non-git directory and git failures all give `files: []`, as the old helper swallowed them.
old: hv-plan-rename-check <old> [<pathspec>…]    (pathspecs after `--` are the old trailing scope args; runs in the -C/cwd directory, not the project root)
shim: splits stdout lines into `files`.
note: `<old>` stays a git-grep basic regex, as before. Pathspecs follow the literal `--` that the conventions already define, which keeps them out of flag parsing.

### rota plan uncertain
rota plan uncertain <ID>
repo: none
data: {"id": string, "type": "B"|"F"|"T", "uncertain": bool, "reasons": []string}
exit: 1 when certain (`uncertain: false`, `reasons: []`); 3 when the item doesn't exist or BACKLOG.md is missing; tracker; 70 when the backend config is invalid (old 1)
old: hv-uncertain <ID>
shim: maps old rc 0 → 0, 1 → 1, 2 → 3 (or 5 when stderr says backend unavailable), 3 → 5, 4 → 6. stdout lines become `reasons`: `no detail file`, `multiple open-question signals`, `no concrete identifiers (unknown surface)`. Non-Major items return certain with no reasons.
note: `uncertain` is the passing answer (exit 0), because it is the case callers branch on, so rota-work keeps `if rota plan uncertain`.

### rota design add
rota design add <ID> --title <text>
repo: none
data: {"id": string, "type": "B"|"F"|"T", "changed": true}
exit: 2 when <ID> isn't `[BFT]\d{2,}` (issue mode `[BFT]\d+`; S01 and M01 are rejected) or --title is missing,; 3 when (issue mode) the item doesn't exist; 4 when the design already exists; tracker
old: hv-design-add <ID> "<title>"
shim: stdout (the ID) becomes `id`.

### rota design list
rota design list
repo: none
data: {"designs": [{"id": string, "title": string, "status": string, "created": string}]}
exit: backend (file-only)
old: hv-design-list
shim: wraps the JSON array as `designs`. `status` defaults to `draft`, and `id` falls back to the filename stem.

### rota design show
rota design show <ID>
repo: none
data: {"id": string, "type": "B"|"F"|"T", "body": string}
exit: 2 when <ID> is malformed; 3 when the design doesn't exist; tracker
old: hv-design-show <ID>
shim: stdout becomes `body`. Text mode prints the stored body verbatim, so skills can still grep `^status:`.

### rota design put
rota design put <ID> --body-file <path|->
repo: none
data: {"id": string, "type": "B"|"F"|"T", "changed": bool}
exit: 2 when <ID> is malformed, --body-file is missing or unreadable, or the body is blank (nothing written); 3 when the design doesn't exist (hint: rota design add); tracker
old: hv-design-put <ID> --body-file <path|->
shim: `changed` compares `hv-design-show <ID>` before and after.
note: every design verb takes `[BFT]\d{2,}` in file mode and `[BFT]\d+` or an umbrella's `<repo>:<N>` in issue mode, which tightens old `put` in file mode. The body is stored whole with no validation, as before.
note: issue-mode design creation, replacement, removal and Store callback updates share one canonical item-note lock. The slot opens fresh after acquisition, so multipart writes cannot interleave with another participating mutation, including aliases and linked worktrees. Separate clones and external tracker edits remain outside that lock.

### rota design rm
rota design rm <ID>
repo: none
data: {"id": string, "type": "B"|"F"|"T", "changed": true}
exit: 3 when the design doesn't exist (a second `rm` fails, as smoke 31/58 expect); tracker
old: hv-design-rm <ID>

### rota design amend
rota design amend <ID> --section <heading> --mode <append|replace> --body-file <path|->
repo: none
data: {"id": string, "type": "B"|"F"|"T", "section": string, "mode": string, "changed": bool}
exit: 2 when <ID> is malformed, --section is missing, --mode isn't append|replace or --body-file is missing or unreadable; 3 when the design or the `## <section>` heading doesn't exist; backend (file-only)
old: hv-design-amend <ID> --section "<heading>" (--append|--replace) "<body text>"    (--mode picks the flag; the old text argument is the body file's contents)
shim: reads the body file (or stdin for `-`) into the text argument. `changed` compares the design body before and after.
note: `--append TEXT` becomes `--mode` plus `--body-file`, per rule 3. Trailing newlines are stripped and both modes keep the old block format, as before.

### rota spike add
rota spike add <name> --question <text>
repo: scoped    (global --repo names the sub-repo that holds the branch; required at an umbrella root)
data: {"name": string, "branch": string, "changed": true}
exit: 2 when <name> isn't `[a-z0-9][a-z0-9-]*`, --question is missing, or the umbrella root is used without --repo; 4 when the spike file or branch `spike/<name>` already exists (the file check runs first, so no branch is created); 5 when git fails
old: hv-spike-add [--repo <repo>] <name> "<question>"    (--repo goes first; it now arrives as the global flag)
shim: prints `spike/<name>` as `branch`.
note: spikes are files under both backends, so the verb has no `backend` exit.

### rota spike finish
rota spike finish <name>
repo: none
data: {"name": string, "status": "done", "changed": bool}
exit: 2 when <name> is malformed; 3 when the spike doesn't exist; 70 when its frontmatter has no `status` field (old 1)
old: hv-spike-finish <name>
shim: `changed` is false when the spike already had `status: done`. The old helper rewrote `finished:` on every call, and the new verb leaves an existing `finished:` date alone.
note: the repeat call is a no-op, unlike old, to fit the conventions' idempotent rule. The branch is left untouched.

### rota spike list
rota spike list
repo: none
data: {"spikes": [{"name": string, "branch": string, "repo"?: string, "status": string, "created": string, "branchExists": bool}]}
exit: implied only
old: hv-spike-list
shim: wraps the JSON array as `spikes`, and `repo` is dropped when the old value is "". `status` defaults to `open`.

### rota spike show
rota spike show <name>
repo: none
data: {"name": string, "body": string}
exit: 2 when <name> isn't `[a-z0-9][a-z0-9-]*`; 3 when the spike doesn't exist
old: hv-spike-show <name>
shim: stdout becomes `body`.
note: there is no `spike put` or `spike rm`, because `finish` ends the lifecycle.

### rota proof add
rota proof add <ID> --check <text> --result <PASS|FAIL> --evidence <text> [--sha <commit>]
repo: none    (an umbrella-issue item is addressed as `<repo>:<ID>`, as in shared definitions)
data: {"id": string, "type": "B"|"F"|"T", "check": string, "result": "PASS"|"FAIL", "sha": string, "evidence": string, "changed": bool}
exit: 2 when --check, --result or --evidence is missing or empty, or --result isn't exactly PASS or FAIL, or, without --sha in an umbrella, when the working directory is in no registered sub-repo, or in another one than a `<repo>:` qualified item names; 3 when the item doesn't exist; tracker
old: hv-proof-add <ID> --check "<check>" --result <result> --evidence "<evidence>" [--sha <sha>]
shim: echoes the flags into `data`. `sha` is the passed value, or `git log -1 --format=%h` (else `-`), the same default as the helper. `changed` is false when the old helper wrote nothing: the latest row for the same check and sha is identical (result, evidence), and the date is ignored. An identical row further back was withdrawn by a later result, so a re-run PASS after a FAIL is a new row and restores the proof. The shim compares `hv-proof-show --count` before and after.
note: `data.sha`, `check` and `evidence` carry the whitespace-collapsed values that were stored.
note: in an umbrella the default `sha` is the HEAD of the registered sub-repo checkout (a Layout B worktree included) that the working directory is in. An explicit --sha works from any directory.

### rota proof record
rota proof record <ID> [--base <ref>] -- <cmd>...
repo: none    (an umbrella-issue item is addressed as `<repo>:<ID>`, as in shared definitions)
data: {"id": string, "type": "B"|"F"|"T", "check": string, "result": "PASS"|"FAIL", "sha": string, "evidence": string, "exitCode": number, "niced": bool, "changed": bool, "cwd": string, "log"?: string, "logPath"?: string, "outputTail"?: string}
exit: 0 when the command exited 0; 1 when it exited non-zero (the FAIL row is still written, and `data` is the same shape); 2 when `--` or the command is missing, or, in an umbrella, when the working directory is in no registered sub-repo, or in another one than a `<repo>:` qualified item names (nothing runs); 3 when the item doesn't exist (checked before the command runs, so nothing runs for an unknown item) or `{files}` is used and no base resolves; tracker
old: none (new in the proof family)
note: runs the command in the project root (in an umbrella: the top of the sub-repo checkout the working directory is in, which also gives `sha`, the `{files}` diff and the test lock) and records what ran, so a row cannot be invented. `check` is the command as run: one argument is a shell line as typed, several are joined by spaces, each single-quoted only when it holds a character the shell could read as syntax (rows from older versions quote every word and still match). `{files}` expands as in `rota test run` (changed files against `--base`, default the base branch, each single-quoted), so an empty expansion shows in `check`. `result` is PASS for exit 0, else FAIL. `sha` is HEAD. `evidence` is `exit=<code> output-sha256=<hex>`, the hash over the combined stdout and stderr.
note: PASS and FAIL both retain those exact output bytes in a mode-0600 `proof-record-*.log` file under the gitignored project temp root (`.rota/tmp/` in the main checkout). The absolute path is printed on stderr and returned as `data.log`; the path is not part of the proof row or its deduplication. A log-write failure adds a warning on stderr and in the JSON envelope, omits `data.log`, and leaves the verdict and row unchanged. Successful command output is not echoed. FAIL keeps its existing diagnostic tail (last 20 lines, trimmed) as text and `data.outputTail`, and the legacy `data.logPath` alias when a log was written. `data.cwd` and the text `cwd:` line name the command's working directory.
note: (#1815) the command runs holding a slot of the test lock (`rota test run` describes it) and at lowered priority, `nice -n 10` and `ionice -c3` when `ionice` is on PATH, which its descendants inherit; `niced` says whether it was wrapped (no `nice` on PATH: false). A niced run's evidence ends in ` niced=true`. The command's environment carries `ROTA_TEST_LOCK_HELD=1`, so a `rota test run` inside it does not wait behind its own slot.
note: dedup is `proof add`'s: a row equal to the latest row for its check (the same command, as `plan pass` compares it) and sha is not added and `changed` is false; a PASS after a FAIL is added. A re-run whose output differs (a timestamp, say) is a new row.
note: `rota proof add` is unchanged and stays for rows no command backs (docs-only changes).

### rota proof show
rota proof show <ID> [--count]
repo: none
data: {"id": string, "type": "B"|"F"|"T", "count": number, "rows": [{"date": string, "check": string, "result": "PASS"|"FAIL", "sha": string, "evidence": string}]}
exit: 3 when the item doesn't exist in issue mode (old 1); tracker
old: hv-proof-show <ID> [--count]
shim: `rows` splits each `- date · check · RESULT · sha · evidence` line on the first four ` · ` separators, so the rest of the line is the evidence. `count` is `len(rows)`, and 0 when stdout is empty. Text mode with `--count` prints only the integer, as before, and `--json` ignores `--count`.
note: `--count` stays as a text-mode flag, because hv-complete's gate reads it through `hvlib_backend.py` until A4 ports that to `data.count`.
note: in file mode an unknown ID or missing detail file stays a lenient `count: 0`, as old; only issue mode exits 3.

### rota debug counter init
rota debug counter init <bugId>
repo: scoped
data: {"session": string, "bugId": string, "changed": bool}; failure data on exit 4 is the Iron Law shape (B3)
exit: 4 when the item has 3 or more failed fixes since its last reset (B3, the Iron Law; checked before the state file is touched); 5 when not in a git repository (old 1)
old: hv-debug-counter init <bugId>
shim: `session` is the current branch with `/` replaced by `-`, plus `@<repo>` in an umbrella's sub-repo; `changed` is false when `.rota/debug/<session>.json` already existed, which keeps init idempotent.
note: init and record-attempt resolve issue identities as B3 specifies; unknown or invalid items exit 3, ambiguous umbrella references exit 2, and tracker errors propagate. New sessions store the canonical ID in `bug_id`.
note: the tree lists one `debug counter` verb, but its eight actions take different arguments and return different data, so each gets its own entry.
note: in an umbrella every `debug counter` verb and `debug verdict` read the branch from the sub-repo checkout (a Layout B worktree included) that the working directory is in; where the verb is scoped, `--repo` names the sub-repo from elsewhere. The state file stays under the umbrella's `.rota/debug/`. An umbrella root that is not a git repository exits 5.
note: the state file keeps its old snake_case keys, so `rota` and the old helper can share it during the port.

### rota debug counter record-attempt
rota debug counter record-attempt --hypothesis <text> --commit <hash>
repo: scoped
data: {"attempt": number, "changed": true}; failure data on exit 4 is the Iron Law shape (B3)
exit: 2 when --hypothesis or --commit is missing; 3 when the session has no state file (hint: rota debug counter init); 4 when the session's item has 3 or more failed fixes since its last reset (B3, the Iron Law; nothing is recorded); 5 when not in a git repository
old: hv-debug-counter record-attempt --hypothesis "<text>" --commit <hash>
shim: stdout (the attempt number) becomes `attempt`.

### rota debug counter fail
rota debug counter fail
repo: none
data: {"failedFixes": number, "changed": true}
exit: 3 when the session has no state file; 4 when there is no attempt or the last attempt isn't `pending`; 5 when not in a git repository
old: hv-debug-counter fail
shim: stdout (the new count) becomes `failedFixes`.
note: `failedFixes` here is the branch session's count, not the item's: it never halts anything.

### rota debug counter pass
rota debug counter pass
repo: none
data: {"attempt": number, "changed": true}
exit: 3 when the session has no state file; 4 when there is no attempt or the last attempt isn't `pending`; 5 when not in a git repository
old: hv-debug-counter pass
shim: `attempt` is the `n` of the last attempt, read from the state file after the call.

### rota debug counter show
rota debug counter show
repo: none
data: {"session": string, "bugId": string, "startedAt": string, "failedFixes": number, "attempts": [{"n": number, "startedAt": string, "hypothesis": string, "commit": string, "outcome": string, "endedAt"?: string}]}
exit: 3 when the session has no state file (old: silent rc 1); 5 when not in a git repository
old: hv-debug-counter show
shim: parses the raw file JSON and renames keys to camelCase. Text mode prints the state file verbatim (snake_case), as before.
note: a state file written by an older `rota` may hold `hypothesis_cycles`. It loads, `data` leaves it out and nothing reads it. The `inc-cycle` verb that wrote it is gone (#4420).

### rota debug counter summary
rota debug counter summary
repo: none
data: {"bugId": string, "failedFixes": number, "markdown": string}
exit: 1 when there are no attempts (read-only verb, `markdown` empty); 2 when its `bug_id` is ambiguous; 3 when the session has no state file or its `bug_id` names no item; 5 when not in a git repository
old: hv-debug-counter summary
shim: stdout becomes `markdown`. `bugId` is read from the state file. A state file with no attempts exits 1 with the same data and empty `markdown`.
note: `failedFixes`, and the count in `markdown`, are the item's count from the verdict store, the one the Iron Law refusal reports ([verdict-refusals.md](verdict-refusals.md)): it spans branches and starts again at `debug reset`. Only `debug verdict` FAIL records count: `counter fail` records none. The note says the bug is halted only at 3 or more; below that it gives the count and says the item is not halted. The attempt list is the branch session's. The verb writes nothing. When the tracker cannot be read, it counts under the stored `bug_id`, warns on stderr and exits 0. A state file with no `bug_id` names no item and reports its own `failed_fixes`.

### rota debug counter clear
rota debug counter clear
repo: none
data: {"changed": bool}
exit: 5 when not in a git repository
old: hv-debug-counter clear
shim: `changed` is false when no state file existed. `clear` stays idempotent.
note: initialization, attempt updates and clear share the session state-file lock. Clear waits for an active writer before removing the file; an attempt update that finds no session under the lock exits 3 with the init hint and leaves the file absent.

### rota debug session put
rota debug session put <slug> --body-file <path|->
repo: none
data: {"slug": string, "changed": true}
exit: 2 when <slug> isn't `[A-Za-z0-9][A-Za-z0-9_-]*` (a `/` or `..` is refused) or --body-file is missing or unreadable
old: none (new in #925)
note: the file is `.rota/debug/<slug>.md`, per-developer and gitignored. `put` replaces it whole and stores the body with no validation; /rota-debug writes the headings Symptom, Hypotheses (each `open`, `eliminated` or `confirmed`), Evidence and Current focus. The Iron Law counter keeps `<session>.json` in the same directory and is untouched; the four `session` verbs only see `.md` files. `put` also writes `.rota/debug/.gitignore` (`*`) when missing, so sessions stay out of `git status` in a project whose root `.gitignore` predates the `.rota/debug/` line; an existing file is left alone.

### rota debug session show
rota debug session show <slug>
repo: none
data: {"slug": string, "body": string}
exit: 2 when <slug> is malformed; 3 when the session doesn't exist
old: none (new in #925)

### rota debug session list
rota debug session list
repo: none
data: {"sessions": [string]}
exit: 2 when given an argument
old: none (new in #925)
note: slugs sorted; a missing `.rota/debug/` is an empty list. Every file listed is an open session, since resolution removes it.

### rota debug session rm
rota debug session rm <slug>
repo: none
data: {"slug": string, "changed": true}
exit: 2 when <slug> is malformed; 3 when the session doesn't exist
old: none (new in #925)
