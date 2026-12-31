# Queue mode (`/rota-review --queue`, issue mode)

Works through every `needs-review` item's open PR / MR. Issue mode only (any `issues.source` but `file`; label lifecycle in `references/issue-mode.md`). The PRs are always the forge's, also when the issues live on Jira, Linear or It's a Plan. In file mode say *"`--queue` needs the issue backend; use `/rota-ship` and `rota ship merge` here"* and stop.

**Who merges.** Whoever runs the queue owns the merge: you, outside a round. Inside a round the orchestrator merges through `rota worker gate` (rota-orchestrate section 6) and workers never run `--queue`, so don't run it against round PRs.

```bash
rota review queue --json
```

`data.items` is `[{"id","number","title","prs":[{"number","title","branch","url","body"}]}]`. Empty: report *"Review queue is empty"* and stop. Per entry, in order:

1. **PRs.** None: report *"<ID> is `needs-review` but has no PR that closes it"* and skip (a closing keyword in the body, or on Jira, Linear and It's a Plan the key in the branch or title). Several: review each.
2. **Checkout.** `git status --short` must be clean, else stop. Check the PR out through the adapter: `rota tracker call -- pr checkout <n>` (GitHub) or `-- mr checkout <n>` (GitLab).
3. **Review.** Skip only when `rota review depth <branch> --json` reports `data.coverage.reuse` `true` at the checked-out head: every review the gate requires is already recorded there and none is a FAIL. A PASS proof row is verification evidence, not a reviewer verdict, and never skips; `rota verdict route` reads the review records. Go to Route. Otherwise run Steps 2-8 on the checked-out branch, dispatching only what `coverage` still names, scoped to `<base>...HEAD` (`<base>` from `rota git base`). The reviewer and the queue are read-only apart from the verbs below.
4. **Route** on `rota verdict route <branch> --for queue --json`, field `data.next`:
   - **`ask`** (PASS) — ask (header `"Merge"`, *"Merge PR <n> for <ID>?"*, options *Merge (Recommended)* / *Skip* / *Stop*). Merge with `rota ship pr-merge <n>` (in an umbrella `--repo <name>` is required; queue entries carry `repo` and qualified IDs): it merges and closes the linked items the host left open; `data.sha` and `data.closed` report the result. A Jira, Linear or It's a Plan issue stays open: the verb warns and names the `rota item complete` command; run it when the PR finishes the item. Pass the Merge answer along: `--confirm --confirm-note "<answer>"` (ignored unless `ship.mergeApproval` covers the PR). Exit 4 with `data.unproven`: nothing merged because an item has no proof; it is now `changes-requested`; report and move on. Exit 4 with `data.blockedBy: "verdict"`: the PR's branch has a recorded review or second-opinion FAIL; nothing changed; report and move on. Exit 4 with `data.blockedBy: "manual gate"` is the `merge-approval` gate (`ship.mergeApproval` requires a human for this merge; `data.paths` names the files that put it there): nothing changed. Ask the user, then re-run with `--confirm --confirm-note "<their answer>"`.
   - **`request-changes`** (CONCERNS / FAIL) — Post a short handoff with `rota item comment add <ID> --kind feedback --body-file <path>` before changing state: name the PR, verdict and reviewed sha, and link to the marked report on the PR for the findings. If report posting is still pending, include the findings in this handoff. `/rota-work` reads `feedback` comments when resuming a changes-requested item. Then run `rota item state <ID> --to changes-requested`. No merge, under any autonomy level.
5. **Return.** `git checkout <base>` before the next entry.

`rota verdict add` posts each marked report only on the PR when one exists, otherwise on linked items; do not hand-write another verdict comment. If `data.report` is `pending`, surface `data.reportReason` and retry with `rota verdict post <branch>` once the cause is resolved. Exit 3 (no verdict recorded), 5 or 6 (tracker unavailable or rate-limited) from any verb stops the queue with a report of what was done and what is left. Never retry.
