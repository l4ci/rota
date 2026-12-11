#!/usr/bin/env bash
# Doc lints: checks on repository files, not on rota's behaviour. They need no
# smoke state, so test/gate.sh runs this beside the Go tests instead of inside
# the sequential smoke run (#79). It is the one place the gate, the fast tier and
# CI run validate-skills (#4736). Each check works in its own temp dir.
#
# Usage: bash test/doclint.sh
# Env:   ROTA_BIN=<abs path> lints verbs against that binary instead of building one.
set -euo pipefail

# Keep standalone doclint runs as clean as the gate and fast tier.
export PYTHONDONTWRITEBYTECODE=1

REPO="$(cd "$(dirname "$0")/.." && pwd)"
TESTDIR="$REPO/test"
. "$TESTDIR/lib.sh"

TMP="$(mktemp -d)" || exit 1
# Under the gate (#2499) the rota binary is built in the gate's bin dir under the
# project temp root; this run removes its own subdir.
BIN_TMP="$TMP"
[ -z "${ROTA_GATE_BIN:-}" ] || BIN_TMP="$(mktemp -d "$ROTA_GATE_BIN/doclint.XXXXXX")" || exit 1
trap 'rm -rf "$TMP" "$BIN_TMP"' EXIT
SK='SKILL''.md'

# validate-skills.py reads relative links through `rota skills links`, so every
# run of it below needs a binary; build one here.
if [ -z "${ROTA_BIN:-}" ]; then
  build_rota "$BIN_TMP/rota" || fail "go build ./cmd/rota failed"
  ROTA_BIN="$BIN_TMP/rota"
fi
export ROTA_BIN

echo "doclint: skills and references pass the validator; the prose lint catches drift (#173)"

# ── skills and references pass the validator ────────────────────────────────
OUT="$(python3 "$TESTDIR/validate-skills.py" --root "$REPO" 2>&1)" || fail "validate-skills fails on the repo: $OUT"
pass "skills and references pass the doclint"

# ── skill lists are generated from docs/skills ──────────────────────────────
OUT="$(python3 "$REPO/scripts/skills-docs.py" --check 2>&1)" || fail "skill lists are stale or the skill pages are invalid: $OUT"
pass "skill lists are generated from docs/skills"

SG="$TMP/skillsgen"
fixture_copy "$SG" docs skills scripts README.md
sed -i 's/^summary: Build the next item.*/summary: Build something else entirely./' "$SG/docs/skills/rota-work.md"
RC=0; OUT="$(python3 "$SG/scripts/skills-docs.py" --check --root "$SG" 2>&1)" || RC=$?
[ "$RC" = 1 ] && grep -qF "docs/skills/README.md" <<<"$OUT" \
  || fail "skills-docs --check missed an edited summary (rc $RC): $OUT"
pass "skills-docs --check fails when a skill page changes without regenerating"

# ── site-sync publishes llms.txt raw and rejects dead links (#2220) ──
SS="$TMP/site"; mkdir -p "$SS"
# CI keeps LFS media as pointers. General docs checks use a source-only copy;
# site_sync_test.py supplies tiny MP4s for the published-episode checks below.
SSR="$TMP/siterepo"
fixture_copy "$SSR" docs skills scripts llms.txt
OUT="$(python3 "$SSR/scripts/site-sync.py" "$SS" 2>&1)" || fail "site-sync fails on the repo (llms.txt links to no page?): $OUT"
if grep -qF "page unreachable" <<<"$OUT"; then fail "docs navigation leaves unreachable pages: $OUT"; fi
cmp -s "$REPO/llms.txt" "$SS/rota/llms.txt" \
  || fail "site-sync did not publish llms.txt raw under rota/"
[ ! -e "$SS/rota/install.md" ] || fail "site-sync published install.md to the site"
sed 's#/rota/docs/getting-started/#/rota/docs/no-such-page/#' "$REPO/llms.txt" > "$SSR/llms.txt"
RC=0; OUT="$(python3 "$SSR/scripts/site-sync.py" "$TMP/site" 2>&1)" || RC=$?
[ "$RC" != 0 ] && grep -qF "no-such-page" <<<"$OUT" || fail "site-sync accepted an llms.txt link to no docs page (rc $RC): $OUT"
pass "site-sync publishes llms.txt raw (and not install.md) and fails on a link to no docs page"

# A compact sidebar may reach pages through Reference; a genuinely orphaned
# page still warns. Restore llms.txt after the dead-link fixture above.
cp "$REPO/llms.txt" "$SSR/llms.txt"
printf '# Orphan fixture\n\nNo page links here.\n' > "$SSR/docs/orphan-fixture.md"
OUT="$(python3 "$SSR/scripts/site-sync.py" "$TMP/site" 2>&1)" || fail "site-sync orphan fixture failed: $OUT"
grep -qF "page unreachable from docs navigation: /rota/docs/orphan-fixture/" <<<"$OUT" \
  || fail "site-sync missed an unreachable page: $OUT"
pass "site-sync accepts reference catalogs and still reports orphan pages"

# ── site-sync reports a bad lane with skills-docs' message, not a traceback (#2422) ──
SSL="$TMP/sitelane"; mkdir -p "$TMP/sitelane-out"
fixture_copy "$SSL" docs skills scripts llms.txt
sed -i 's/^lane: .*/lane: nowhere/' "$SSL/docs/skills/rota-work.md"
RC=0; OUT="$(python3 "$SSL/scripts/site-sync.py" "$TMP/sitelane-out" 2>&1)" || RC=$?
[ "$RC" != 0 ] && grep -qF "docs/skills/rota-work.md: lane 'nowhere' is not one of" <<<"$OUT" && ! grep -qF "Traceback" <<<"$OUT" \
  || fail "site-sync did not exit with the lane message on a bad lane (rc $RC): $OUT"
pass "site-sync exits with skills-docs' lane message on a bad lane"

# ── site-sync reports a page missing a required key with the validator's message (#2823) ──
SSK="$TMP/sitekey"; mkdir -p "$TMP/sitekey-out"
fixture_copy "$SSK" docs skills scripts llms.txt
sed -i '/^order: /d' "$SSK/docs/skills/rota-work.md"
RC=0; OUT="$(python3 "$SSK/scripts/site-sync.py" "$TMP/sitekey-out" 2>&1)" || RC=$?
[ "$RC" != 0 ] && grep -qF "docs/skills/rota-work.md: missing required key 'order'" <<<"$OUT" && ! grep -qF "Traceback" <<<"$OUT" \
  || fail "site-sync did not exit with the validator message on a page missing order (rc $RC): $OUT"
pass "site-sync exits with skills-docs' message on a skill page missing a required key"

# ── Python harness tests come from one list (#3420) ──
# test/py-tests.txt is the one registration: test/py-tests.sh runs it, test/gate.sh
# and test/fast.sh both call that runner, and `--check` fails on a test/*_test.py
# that is not listed (or a listed file that is gone).
bash "$TESTDIR/py-tests.sh" --check || fail "test/py-tests.txt does not match test/*_test.py"
grep -q 'py-tests\.sh' "$TESTDIR/gate.sh" || fail "test/gate.sh does not run test/py-tests.sh"
grep -q 'py-tests\.sh' "$TESTDIR/fast.sh" || fail "test/fast.sh does not run test/py-tests.sh"
PY="$TMP/pytests"
mkdir -p "$PY/test"
cp "$TESTDIR/py-tests.sh" "$TESTDIR/py-tests.txt" "$PY/test/"
for t in $(grep -v '^#' "$TESTDIR/py-tests.txt"); do : > "$PY/test/$t"; done
: > "$PY/test/new_harness_test.py"
RC=0; OUT="$(bash "$PY/test/py-tests.sh" --check 2>&1)" || RC=$?
[ "$RC" != 0 ] && grep -qF "test/new_harness_test.py is not listed in test/py-tests.txt" <<<"$OUT" \
  || fail "py-tests --check missed an unlisted test file (rc $RC): $OUT"
rm "$PY/test/new_harness_test.py"
echo "gone_test.py" >> "$PY/test/py-tests.txt"
RC=0; OUT="$(bash "$PY/test/py-tests.sh" --check 2>&1)" || RC=$?
[ "$RC" != 0 ] && grep -qF "gone_test.py is listed in test/py-tests.txt but missing" <<<"$OUT" \
  || fail "py-tests --check missed a listed file that is gone (rc $RC): $OUT"
pass "the Python harness tests share one list, and --check fails on an unlisted or missing file"

# ── site-sync generates the published video catalog (#2538) ──

# ── the chain lint can fail (#1897) ─────────────────────────────────────────
# A line that tells a model to run a manual-only skill must fail the validator, even
# with "ask the user" or "never" nearby and in a shared reference file; a line that
# tells the user to type it passes.
CL="$TMP/chain"
fixture_copy "$CL" skills docs README.md CHANGELOG.md
printf 'Ask the user, then invoke `rota-decide` and never skip it.\n' > "$CL/skills/references/chain.md"
RC=0; OUT="$(python3 "$TESTDIR/validate-skills.py" --root "$CL" 2>&1)" || RC=$?
[ "$RC" = 1 ] && grep -qF "skills/references/chain.md:1: chains into flagged skill rota-decide" <<<"$OUT" \
  || fail "chain lint missed a chaining line (rc $RC): $OUT"
printf 'When a rule needs recording, tell the user to type `/rota-decide`.\n' > "$CL/skills/references/chain.md"
RC=0; OUT="$(python3 "$TESTDIR/validate-skills.py" --root "$CL" 2>&1)" || RC=$?
[ "$RC" = 0 ] || fail "chain lint rejected an explicit offer (rc $RC): $OUT"
pass "the chain lint fails a line that runs a flagged skill, in shared references too, and passes an explicit offer"

# A link inside a fence is not a link (#2417): the validator takes link detection
# from `rota skills links`, so a fenced `](x.md)` neither satisfies "every sibling is
# linked" nor counts as a broken sibling link.
FL="$TMP/fence"
fixture_copy "$FL" skills docs README.md CHANGELOG.md
printf 'Extracted detail for the fence fixture.\n' > "$FL/skills/rota-work/fence-only.md"
printf '\n```\n[fenced](fence-only.md) [gone](gone.md)\n```\n' >> "$FL/skills/rota-work/$SK"
RC=0; OUT="$(python3 "$TESTDIR/validate-skills.py" --root "$FL" --no-prose 2>&1)" || RC=$?
[ "$RC" = 1 ] && grep -qF "fence-only.md: not linked from" <<<"$OUT" && ! grep -qF "gone.md" <<<"$OUT" \
  || fail "a fenced link counted as a link in the validator (rc $RC): $OUT"
pass "the validator ignores links inside a fence"

# A minimal skill tree has no authoring-conventions.md: the flagged-list check skips it
# (section 94 lints such a fixture). It stays strict when the file exists (below).
rm -f "$CL/skills/references/chain.md" "$CL/skills/references/authoring-conventions.md"
RC=0; OUT="$(python3 "$TESTDIR/validate-skills.py" --root "$CL" --no-prose 2>&1)" || RC=$?
grep -qF "authoring-conventions.md: no 'The set is" <<<"$OUT" \
  && fail "flagged-list check failed a tree without authoring-conventions.md (rc $RC): $OUT"
pass "the flagged-list check skips a tree without authoring-conventions.md"

# ── the behavioural eval case files are well-formed (#279) ──────────────────
# Offline only: no model call. Live runs are `python3 test/evals/run.py triggers|scenarios`.
OUT="$(python3 "$TESTDIR/evals/run.py" --check 2>&1)" || fail "eval case files are malformed: $OUT"
pass "eval case files cover every skill's triggers and 3+ scenarios for work, ship and capture"
OUT="$(python3 -m unittest discover -s "$TESTDIR/evals" -p 'test_*.py' 2>&1)" || fail "offline eval runner tests failed: $OUT"
pass "eval runner rejects failed calls and invalid routes without aborting the batch"

# ── the prose lint can fail ─────────────────────────────────────────────────
# Drop a pinned phrase from a copy of the real skills and the validator names
# the file; a deleted target file is reported, not skipped.
PL="$TMP/prose"
fixture_copy "$PL" skills docs README.md CHANGELOG.md
OUT="$(python3 "$TESTDIR/validate-skills.py" --root "$PL" 2>&1)" || fail "prose lint fails on a copy of the repo: $OUT"
sed -i 's/rota status handoff/rota status hand-off/' "$PL/skills/rota-work/no-argument-mode.md"
RC=0; OUT="$(python3 "$TESTDIR/validate-skills.py" --root "$PL" 2>&1)" || RC=$?
[ "$RC" = 1 ] && grep -qF "skills/rota-work/no-argument-mode.md: must call rota status handoff" <<<"$OUT" \
  || fail "prose lint missed a dropped phrase (rc $RC): $OUT"
rm -f "$PL/skills/references/manual-gates.md"
RC=0; OUT="$(python3 "$TESTDIR/validate-skills.py" --root "$PL" 2>&1)" || RC=$?
[ "$RC" = 1 ] && grep -qF "skills/references/manual-gates.md: prose rule target is missing" <<<"$OUT" \
  || fail "prose lint skipped a missing target file (rc $RC): $OUT"
pass "the prose lint names a skill that lost a pinned phrase and a missing target file"

# ── a decoy under .worktrees/ is invisible to validate-skills (#79) ─────────
VS="$TMP/vs"
mkdir -p "$VS"
fixture_copy "$VS" skills docs README.md CHANGELOG.md
mkdir -p "$VS/test" "$VS/scripts"; cp "$TESTDIR/validate-skills.py" "$VS/test/"; cp "$REPO/scripts/fmlite.py" "$REPO/scripts/rota-bin.sh" "$VS/scripts/"
BASE_OUT="$(cd "$VS" && python3 test/validate-skills.py 2>&1)" || fail "validate-skills fixture does not pass on its own: $BASE_OUT"
# A decoy skill that would fail every check, and a duplicate of a real one.
mkdir -p "$VS/.worktrees/x/skills/rota-decoy" "$VS/.worktrees/x/skills/rota-plan"
printf 'no frontmatter, banner or references\n' > "$VS/.worktrees/x/skills/rota-decoy/$SK"
cp "$VS/skills/rota-plan/$SK" "$VS/.worktrees/x/skills/rota-plan/$SK"
DECOY_OUT="$(cd "$VS" && python3 test/validate-skills.py 2>&1)" || fail "validate-skills picked up .worktrees/: $DECOY_OUT"
[ "$BASE_OUT" = "$DECOY_OUT" ] || fail "validate-skills output changed with a decoy: '$BASE_OUT' vs '$DECOY_OUT'"
pass "a decoy SKILL.md/CLAUDE.md under .worktrees/ is invisible to validate-skills"

# ── census: the validator does not walk the project tree recursively ────────
# validate-skills globs `skills/rota-*/SKILL.md` (one level). A recursive walk of the
# project root would find nested checkouts; fail on one. No exemptions.
WALK='rglob\(|os\.walk\(|os\.scandir\(|recursive ?= ?True|glob\([^)]*\*\*|find +(\.|\./|"\$PWD"|\$PWD|"\$\(pwd\)"|\$\(pwd\))( |$)'
# The pattern must bite: each of these walks has to trip it.
for SAMPLE in 'Path(".").rglob("SKILL.md")' 'os.walk(".")' 'os.scandir(root)' 'glob.glob("**/SKILL.md", recursive=True)' \
              'glob.glob(f"{d}/**/x")' 'find . -name SKILL.md' 'find "$PWD" -type f' 'find $PWD -type f'; do
  grep -qE "$WALK" <<<"$SAMPLE" || fail "census pattern does not catch: $SAMPLE"
done
for SAMPLE in 'find "$root/cmd" -newer "$bin"' 'sorted(Path(".").glob("skills/rota-*/SKILL.md"))'; do
  if grep -qE "$WALK" <<<"$SAMPLE"; then fail "census pattern flags an anchored lookup: $SAMPLE"; fi
done
HITS="$(cd "$REPO" && grep -nE "$WALK" test/validate-skills.py 2>/dev/null || true)"
[ -z "$HITS" ] || fail "recursive tree walk found, it would pick up .worktrees/ checkouts; prune them or anchor the walk: $HITS"
pass "the validator does not walk the project tree recursively"

# ── every `rota <group> <verb>` the skill and the docs name exists ──────────
# test/lint-verbs.py resolves a verb when `rota <words> --help` descends the
# tree (see its header). The lint must also be able to fail.
# Decision shape is a merge gate, including historical entries. Missing dates
# are notices so existing undated boundaries remain usable.
OUT="$("$ROTA_BIN" -C "$REPO" decisions check 2>&1)" || fail "DECISIONS.md is malformed: $OUT"
pass "DECISIONS.md entries pass the shared shape check"
DC="$TMP/decisions"; mkdir -p "$DC/.rota"
printf '# Decisions\n\n## Testing\n\n### Broken boundary\n\nRule only.\n' > "$DC/.rota/DECISIONS.md"
rc=0; OUT="$("$ROTA_BIN" -C "$DC" decisions check 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "Testing :: Broken boundary: missing why" <<<"$OUT" \
  || fail "decisions check did not fail a broken entry (rc $rc): $OUT"
cat > "$DC/.rota/DECISIONS.md" <<'EOF'
# Decisions

## Testing

### Undated boundary

Keep the gate.

*Why.* Catch drift.

**Forbids.** Broken entries.

**Permits.** Undated history.
EOF
rc=0; OUT="$("$ROTA_BIN" -C "$DC" decisions check 2>&1)" || rc=$?
[ "$rc" = 0 ] && grep -qF "notice: Testing :: Undated boundary: missing date" <<<"$OUT" \
  || fail "an undated decision should only warn (rc $rc): $OUT"
pass "decisions check fails malformed entries and only warns for missing dates"

LINT="$TESTDIR/lint-verbs.py"
# lint_tree <root> runs the lint over every tracked skill and doc page of <root>,
# by repo-relative path: that is how its exception list names a file (#4741).
lint_tree() {
  (
    cd "$1" || exit 2
    pages=()
    while IFS= read -r -d '' p; do pages+=("$p"); done < <(git ls-files -z -- 'skills/*.md' 'docs/*.md')
    [ "${#pages[@]}" -gt 0 ] || { echo "no tracked skill or doc page under $1"; exit 2; }
    exec python3 "$LINT" "$ROTA_BIN" "${pages[@]}"
  )
}
rc=0; OUT="$(lint_tree "$REPO" 2>&1)" || rc=$?
[ "$rc" = "0" ] || fail "verbs named in a skill or doc page that do not exist: $OUT"
case "$OUT" in *"RESOLVED "*) ;; *) fail "the verb lint resolved nothing: $OUT" ;; esac
# A made-up verb in any tracked page is caught, at any depth. An exception covers
# its own file and exact words only.
VT="$TMP/verbtree"; mkdir -p "$VT/skills/rota-x" "$VT/docs/reference" "$VT/docs/a/b"
git -C "$VT" init -q
printf 'Run `rota round skillish`.\n' > "$VT/skills/rota-x/ref.md"
printf 'Run `rota round deepish`.\n' > "$VT/docs/a/b/deep.md"
printf '`rota issues list` was removed. Run `rota issues lizt`.\n' > "$VT/docs/reference/rota-issues.md"
printf 'Run `rota issues list`.\n' > "$VT/docs/other.md"
git -C "$VT" add skills docs
rc=0; BAD="$(lint_tree "$VT" 2>&1)" || rc=$?
[ "$rc" = "1" ] \
  && grep -q '^MISSING skills/rota-x/ref.md:1: rota round skillish' <<<"$BAD" \
  && grep -q '^MISSING docs/a/b/deep.md:1: rota round deepish' <<<"$BAD" \
  && grep -q '^MISSING docs/reference/rota-issues.md:1: rota issues lizt' <<<"$BAD" \
  && grep -q '^MISSING docs/other.md:1: rota issues list' <<<"$BAD" \
  && ! grep -q '^MISSING docs/reference/rota-issues.md:1: rota issues list' <<<"$BAD" \
  || fail "the lint should reject made-up verbs in every page and honour only the exact exception: rc=$rc $BAD"
# An exception that matches no mention is stale and fails by name (#4835), but only
# when the lint was given the file it names: a partial run flags nothing for other files.
ST="$TMP/staletree"; mkdir -p "$ST/docs/reference"
git -C "$ST" init -q
printf 'Run `rota issues lizt`.\n' > "$ST/docs/reference/rota-issues.md"
printf 'Run `rota issues list`.\n' > "$ST/docs/other.md"
git -C "$ST" add docs
rc=0; BAD="$(cd "$ST" && python3 "$LINT" "$ROTA_BIN" docs/reference/rota-issues.md 2>&1)" || rc=$?
[ "$rc" = "1" ] \
  && grep -q '^STALE ALLOWED docs/reference/rota-issues.md: rota issues list' <<<"$BAD" \
  && ! grep -q 'STALE ALLOWED docs/usage/issue-backend.md' <<<"$BAD" \
  || fail "the lint should name an ALLOWED entry that matched no mention, and only for a file it was given: rc=$rc $BAD"
rc=0; BAD="$(cd "$ST" && python3 "$LINT" "$ROTA_BIN" docs/other.md 2>&1)" || rc=$?
[ "$rc" = "1" ] && ! grep -q '^STALE' <<<"$BAD" \
  || fail "a partial run must not flag entries for files it was not given: rc=$rc $BAD"
VERBS="$(grep -o 'RESOLVED [0-9]*' <<<"$OUT")"
# A doc naming a verb that is not there is caught.
printf 'Run `rota round waitt` and `rota worker gate <slot>`.\n' > "$TMP/bad.md"
rc=0; BAD="$(python3 "$LINT" "$ROTA_BIN" "$TMP/bad.md" 2>&1)" || rc=$?
[ "$rc" = "1" ] && grep -q 'MISSING .*rota round waitt' <<<"$BAD" || fail "the lint should reject a made-up verb: rc=$rc $BAD"
# The C10 verbs resolve for real, and a made-up neighbour is still caught.
printf 'Run `rota round reclaim ben`, `rota round return ben` and `rota round transfer 5 --to dana`.\n' > "$TMP/c10.md"
rc=0; GOOD="$(python3 "$LINT" "$ROTA_BIN" "$TMP/c10.md" 2>&1)" || rc=$?
[ "$rc" = "0" ] && grep -q 'RESOLVED 3' <<<"$GOOD" || fail "the C10 verbs should resolve: rc=$rc $GOOD"
printf 'Run `rota round reclaim ben` and `rota round bouncer`.\n' > "$TMP/c10b.md"
rc=0; BAD="$(python3 "$LINT" "$ROTA_BIN" "$TMP/c10b.md" 2>&1)" || rc=$?
[ "$rc" = "1" ] && grep -q 'MISSING .*rota round bouncer' <<<"$BAD" || fail "a made-up round verb should fail: rc=$rc $BAD"
pass "every rota verb in the tracked skill and doc pages resolves ($VERBS)"

# ── contract docs carry refs, STAMPS carries each doc's verified sha, no ref drifted since (#392, #1294) ──
# test/check-doc-stamps.py: `refs:` frontmatter on every docs/contributing/contract/*.md and one
# `<doc> <sha>` line per doc in docs/contributing/contract/STAMPS; a ref changed after the sha is
# drift: a WARN by default, a failure under --strict / ROTA_DOC_STAMPS=strict. A broken stamp
# always fails. All outcomes run against a throwaway repo so the real history never has to drift.
OUT="$(python3 "$TESTDIR/check-doc-stamps.py" 2>&1)" || fail "contract docs have a broken stamp: $OUT"
unset ROTA_DOC_STAMPS # the fixture cases below pin their own mode; the caller's must not leak in
SG="$TMP/stamps"; mkdir -p "$SG/docs/contributing/contract" "$SG/src"
git -C "$SG" init -q
git -C "$SG" config user.email t@t; git -C "$SG" config user.name t
echo one > "$SG/src/a.go"; echo one > "$SG/src/b.go"
git -C "$SG" add src; git -C "$SG" commit -qm base
SSHA="$(git -C "$SG" rev-parse HEAD)"
SDOC="$SG/docs/contributing/contract/ok.md"; SSTAMPS="$SG/docs/contributing/contract/STAMPS"
printf -- '---\nrefs:\n  - src/a.go\n---\n\n# doc\n' > "$SDOC"
printf 'ok.md %s\n' "$SSHA" > "$SSTAMPS"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 0 ] || fail "a stamped, unchanged doc should pass (rc $rc): $OUT"
echo two > "$SG/src/b.go"; echo two > "$SG/src/a.go"
git -C "$SG" add -A; git -C "$SG" commit -qm drift
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 0 ] && grep -qF "WARN docs/contributing/contract/ok.md: refs changed since verified-sha $SSHA: src/a.go" <<<"$OUT" && ! grep -qF "src/b.go" <<<"$OUT" \
  || fail "drift should warn about only the changed path and exit 0 (rc $rc): $OUT"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --strict 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "ok.md: refs changed since verified-sha $SSHA: src/a.go" <<<"$OUT" && ! grep -qF "WARN" <<<"$OUT" \
  || fail "--strict should fail on drift (rc $rc): $OUT"
rc=0; OUT="$(ROTA_DOC_STAMPS=strict python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 1 ] || fail "ROTA_DOC_STAMPS=strict should fail on drift (rc $rc): $OUT"
# --restamp refuses unpublished HEAD without changing STAMPS (#3160).
git -C "$SG" update-ref refs/remotes/origin/main "$SSHA"
cp "$SSTAMPS" "$TMP/stamps-before"
SHEAD="$(git -C "$SG" rev-parse HEAD)"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --restamp ok.md 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "$SHEAD" <<<"$OUT" && grep -qF "origin/main" <<<"$OUT" \
  && cmp -s "$TMP/stamps-before" "$SSTAMPS" \
  || fail "--restamp should refuse unpublished HEAD, name HEAD and base, and leave STAMPS alone (rc $rc): $OUT"
# Once published, --restamp clears the drift and touches only STAMPS, never the doc.
git -C "$SG" update-ref refs/remotes/origin/main "$SHEAD"
DOC_BEFORE="$(cat "$SDOC")"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --restamp ok.md 2>&1)" || rc=$?
[ "$rc" = 0 ] && [ "$DOC_BEFORE" = "$(cat "$SDOC")" ] && grep -qxF "ok.md $SHEAD" "$SSTAMPS" \
  || fail "--restamp should stamp HEAD and leave the doc alone (rc $rc): $OUT"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --strict 2>&1)" || rc=$?
[ "$rc" = 0 ] || fail "a restamped doc should pass --strict (rc $rc): $OUT"
# --base selects that origin branch, even when origin/main contains HEAD.
cp "$SSTAMPS" "$TMP/stamps-before"
git -C "$SG" update-ref refs/remotes/origin/release/next "$SSHA"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --base release/next --restamp ok.md 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "$SHEAD" <<<"$OUT" && grep -qF "origin/release/next" <<<"$OUT" \
  && cmp -s "$TMP/stamps-before" "$SSTAMPS" \
  || fail "--base should refuse HEAD absent from the selected origin branch (rc $rc): $OUT"
git -C "$SG" update-ref refs/remotes/origin/release/next "$SHEAD"
printf 'ok.md %s\n' "$SSHA" > "$SSTAMPS"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --base release/next --restamp ok.md 2>&1)" || rc=$?
[ "$rc" = 0 ] && grep -qxF "ok.md $SHEAD" "$SSTAMPS" \
  || fail "--base should stamp HEAD reachable from the selected origin branch (rc $rc): $OUT"
# A missing remote-tracking ref also fails closed, preserving the sidecar bytes.
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --base missing --restamp ok.md 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "$SHEAD" <<<"$OUT" && grep -qF "origin/missing" <<<"$OUT" \
  && cmp -s "$TMP/stamps-before" "$SSTAMPS" \
  || fail "a missing base should refuse restamping without writing STAMPS (rc $rc): $OUT"
# Reachable includes an ancestor of the remote tip, not just an equal HEAD.
git -C "$SG" commit -q --allow-empty -m "remote tip"
git -C "$SG" update-ref refs/remotes/origin/main HEAD
git -C "$SG" checkout -q --detach "$SHEAD"
printf 'ok.md %s\n' "$SSHA" > "$SSTAMPS"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --restamp ok.md 2>&1)" || rc=$?
[ "$rc" = 0 ] && grep -qxF "ok.md $SHEAD" "$SSTAMPS" \
  || fail "--restamp should stamp HEAD when it is behind origin/main (rc $rc): $OUT"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" --restamp nope.md 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "nope.md: not a contract doc" <<<"$OUT" || fail "--restamp of an unknown doc should fail (rc $rc): $OUT"
printf 'ok.md nothex\n' > "$SSTAMPS"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "malformed verified-sha" <<<"$OUT" || fail "a malformed sha should fail (rc $rc): $OUT"
printf 'ok.md %s\n' "0000000000000000000000000000000000000000" > "$SSTAMPS"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "not a known commit" <<<"$OUT" || fail "an unknown sha should fail (rc $rc): $OUT"
printf 'ok.md %s\n' "$SSHA" > "$SSTAMPS"
printf -- '---\nrefs:\n  - src/gone.go\n---\n' > "$SDOC"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "ref src/gone.go does not exist" <<<"$OUT" || fail "a missing ref path should fail (rc $rc): $OUT"
printf '# no frontmatter\n' > "$SDOC"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "no frontmatter" <<<"$OUT" || fail "an unstamped doc should fail (rc $rc): $OUT"
printf -- '---\nrefs:\n  - src/a.go\n---\n' > "$SDOC"
: > "$SSTAMPS"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "missing stamp" <<<"$OUT" || fail "a doc with no STAMPS line should fail (rc $rc): $OUT"
printf -- '---\nverified-sha: %s\nrefs:\n  - src/a.go\n---\n' "$SSHA" > "$SDOC"
printf 'ok.md %s\n' "$SSHA" > "$SSTAMPS"
rc=0; OUT="$(python3 "$TESTDIR/check-doc-stamps.py" --root "$SG" 2>&1)" || rc=$?
[ "$rc" = 1 ] && grep -qF "belongs in docs/contributing/contract/STAMPS" <<<"$OUT" || fail "a stamp left in the doc should fail (rc $rc): $OUT"
# #1294: two branches editing one doc's body in different places merge with no stamp conflict
printf -- '---\nrefs:\n  - src/a.go\n---\n\n# doc\n\nfirst\n\n'"$(printf 'x\n%.0s' 1 2 3 4 5 6)"'\nlast\n' > "$SDOC"
git -C "$SG" add -A; git -C "$SG" commit -qm "doc body"
BASE="$(git -C "$SG" rev-parse HEAD)"
git -C "$SG" checkout -q -b pr1 "$BASE"; sed -i 's/^first$/first edited/' "$SDOC"; git -C "$SG" commit -qam pr1
git -C "$SG" checkout -q -b pr2 "$BASE"; sed -i 's/^last$/last edited/' "$SDOC"; git -C "$SG" commit -qam pr2
rc=0; OUT="$(git -C "$SG" merge -q pr1 2>&1)" || rc=$?
[ "$rc" = 0 ] || fail "pr1 should merge (rc $rc): $OUT"
rc=0; OUT="$(git -C "$SG" merge -q pr2 2>&1)" || rc=$?
[ "$rc" = 0 ] || fail "two PRs on one contract doc should merge with no stamp conflict (rc $rc): $OUT"
pass "contract doc drift warns by default and fails under strict; --restamp requires HEAD reachable from the origin base; broken stamps fail by name; two PRs on one doc merge clean"

# ── the config reference page is generated from the schema (#541) ───────────
# internal/config/keys.go is the source; a hand edit or a stale page fails.
GEN="$TMP/config-options.md"
(cd "$REPO" && go run ./internal/config/genref "$GEN") || fail "go run ./internal/config/genref failed"
diff -u "$REPO/docs/reference/config-options.md" "$GEN" >"$TMP/config-options.diff" \
  || fail "docs/reference/config-options.md differs from the schema; run: go generate ./internal/config
$(head -20 "$TMP/config-options.diff")"
cp "$REPO/docs/reference/config-options.md" "$TMP/config-options.edited"
printf 'hand edit\n' >> "$TMP/config-options.edited"
if diff -q "$TMP/config-options.edited" "$GEN" >/dev/null; then fail "the config page drift check cannot fail"; fi
pass "docs/reference/config-options.md matches what the config schema generates"

# ── the tracker-label reference is generated from the registry (#2136) ─────
GEN="$TMP/labels.md"
(cd "$REPO" && go run ./internal/labels/genref "$GEN") || fail "go run ./internal/labels/genref failed"
diff -u "$REPO/docs/reference/labels.md" "$GEN" >"$TMP/labels.diff" \
  || fail "docs/reference/labels.md differs from the registry; run: go generate ./internal/labels
$(head -20 "$TMP/labels.diff")"
cp "$GEN" "$TMP/labels.edited"
printf 'hand edit\n' >> "$TMP/labels.edited"
if diff -q "$TMP/labels.edited" "$GEN" >/dev/null; then fail "the labels page drift check cannot fail"; fi
pass "docs/reference/labels.md matches the tracker-label registry"

# ── the video series drift check needs only Python and a rota binary (#2536) ─
. "$TESTDIR/videos-drift.sh"
OUT="$(python3 "$REPO/scripts/videos.py" --check --bin "$ROTA_BIN" 2>&1)" || fail "videos/ has stale episodes: $OUT"
pass "every video episode matches the current binary (scripts/videos.py --check)"

echo "All doclint checks passed."
