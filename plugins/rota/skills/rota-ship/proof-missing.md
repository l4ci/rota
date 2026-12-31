# Step 8 — proof missing and `--no-proof`

Loaded by `SKILL.md` Step 8 when `rota ship finish` (or `rota item complete`) exits 4 with `blockedBy: "proof missing"`.

No `## Proof` row. Record one row per check, by running it through the verb (the project's test or smoke command), then rerun `rota ship finish` (`rota item complete <ID>` on the step-by-step path):

```bash
rota proof record <ID> -- <command>
```

`rota proof add <ID> --check … --result PASS --evidence …` stays for a docs-only change with no command to run.

A `/rota-review` or second-opinion PASS is acceptance, not proof (it runs nothing), so it never becomes a row. If no executed check exists, ask: run the project's test command now and record it (Recommended) / close with `--no-proof` (the user's call, named in the Step 9 report) / leave the item open. Never pass `--no-proof` without that answer.

Step 9 report: if Step 8 left IDs open for lack of proof, append `Unproven (still open): <ID> …`; if the user chose `--no-proof`, append `Closed without proof: <ID> …`.

## Items left open until the PR lands

`data.items.leftOpen` have proof, but the branch did not close them, and a close on the base before the merge would claim code that has not landed. Leave them open and append `Open until the PR lands: <ID> …` to the report. After the merge: `rota item complete <ID> --commit <merge sha>`.
