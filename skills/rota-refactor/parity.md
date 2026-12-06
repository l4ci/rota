# Parity lens

Loaded by Step 2 of `SKILL.md`. The explorer applies it in the same pass as the depth and less-code lenses, under the same 8 to 12 finding cap. A parity finding is a normal finding: it needs a concrete case and the Step 4 checks.

Most defects at a seam are drift: two sides implement the same rule and one side changed. Look for them where something varies across a seam:

- two adapters of one interface (an in-memory and a database store, two forge adapters);
- client and server code for the same rule;
- two routes, commands or codecs that accept the same kind of input.

## Method

1. **Name the seam.** List each pair or group that should behave alike. Skip a seam with one side.
2. **List the rules each side implements**, one line each with `file:line`: validation, check order, refusal and error codes, defaults, normalization, side effects.
3. **Compare.** A rule one side has and the other lacks, or applies in another order or with another code, is a mismatch.
4. **Report each mismatch as a finding**: both sides with line ranges, the rule, and one concrete input that one side accepts and the other refuses, or that gives different results. Name which side the callers and tests treat as the reference. If both differ on purpose, drop it.

Kind: **Parity**. The test is the concrete input. A finding without one is dropped.

Report every seam you reviewed, not only those with mismatches: the seam, the rules found on each side, then the mismatches (or `none`). Seams may span explorer slices: the run merges the per-slice rule lists and a parity explorer compares both sides.

Fix direction: usually one rule owner both sides call, so the fix keeps every rule from the list above under `## Behaviour to keep`.
