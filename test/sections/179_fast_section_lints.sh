# lint-trigger: test/fast.sh test/gate.sh
echo "section lints are tagged, and the fast tier queues each tagged lint for its trigger paths (#3771)"

fast_plan() { FAST_DRY_RUN=1 bash "$TESTDIR/fast.sh" "$@"; }

# Every lint section declares where it runs: `# lint-trigger: <glob>...`. fast.sh reads
# that tag, so a new lint needs its tag and nothing else. Drift check: each tagged
# section must be queued for a path its own globs match.
TAGGED="$(grep -l '^# lint-trigger: ' "$TESTDIR"/sections/*.sh || true)"
[ -n "$TAGGED" ] || fail "no section carries a '# lint-trigger:' tag"
for lint in 71_no_pipe_grep_q.sh 164_no_pipe_head_in_sections.sh; do
  grep -q '^# lint-trigger: ' "$TESTDIR/sections/$lint" || fail "$lint must carry a '# lint-trigger:' tag"
done

for lf in $TAGGED; do
  name="$(basename "$lf")"
  read -r -a globs <<<"$(sed -n 's/^# lint-trigger: //p' "$lf")"
  [ "${#globs[@]}" -gt 0 ] || fail "$name: empty lint-trigger tag"
  for g in "${globs[@]}"; do
    sample="${g//\*/probe}"
    OUT=$(fast_plan "$sample")
    grep -qx "plan: section test/sections/$name" <<<"$OUT" \
      || fail "$name is tagged for '$g' but fast.sh does not queue it for '$sample': $OUT"
  done
done

OUT=$(fast_plan test/sections/120_fast_mapping.sh)
[ "$(grep -c "164_" <<<"$OUT")" = 1 ] || fail "section 164 must be queued once for a section change: $OUT"
[ "$(grep -c "71_" <<<"$OUT")" = 1 ] || fail "section 71 must be queued once for a section change: $OUT"

OUT=$(fast_plan test/sections/164_no_pipe_head_in_sections.sh)
[ "$(grep -c "164_" <<<"$OUT")" = 1 ] || fail "section 164 changed itself must be listed once: $OUT"

OUT=$(fast_plan test/lib.sh)
if grep -q "164_" <<<"$OUT"; then fail "164 scans only test/sections, so lib.sh must not queue it: $OUT"; fi
grep -q "71_" <<<"$OUT" || fail "lib.sh must still queue section 71: $OUT"

OUT=$(fast_plan docs/foo.md)
if grep -q "plan: section" <<<"$OUT"; then fail "a docs-only change must queue no lint: $OUT"; fi

# #3956: doclint runs these scripts, so a change to one must queue the docs check
# (validate-skills + doclint). AC-1: the six paths named in the ticket; AC-3: every
# script test/doclint.sh runs has a fast-tier mapping, read from doclint itself.
for p in scripts/skills-docs.py scripts/site-sync.py test/lint-verbs.py test/lint-sections.py test/check-doc-stamps.py test/evals/triggers.json; do
  OUT=$(fast_plan "$p")
  grep -qx "plan: docs" <<<"$OUT" || fail "$p is run by doclint but fast.sh does not queue docs for it: $OUT"
done
# Extract every script doclint runs or sources from its code (comment lines skipped):
# $TESTDIR/ -> test/, <any repo-root var>/scripts|test/ -> that path. Shell harness
# files (lib, fast, gate, py-tests, doclint) and rota-bin.sh are infra rows or are only
# copied into fixtures, so they are not docs triggers.
DOCLINT_SCRIPTS="$(grep -vE '^[[:space:]]*#' "$TESTDIR/doclint.sh" \
  | grep -oE '\$\{?(TESTDIR|[A-Z]+)\}?/[A-Za-z0-9_./-]+\.(py|sh)' \
  | sed -E 's#^\$\{?TESTDIR\}?/#test/#; s#^\$\{?[A-Z]+\}?/##' \
  | grep -E '^(scripts|test)/' \
  | grep -vE '^test/(lib|fast|gate|py-tests|doclint)\.sh$|^scripts/rota-bin\.sh$' | sort -u)"
[ -n "$DOCLINT_SCRIPTS" ] || fail "found no scripts in test/doclint.sh"
for p in $DOCLINT_SCRIPTS; do
  [ -e "$REPO/$p" ] || continue
  OUT=$(fast_plan "$p")
  grep -qx "plan: docs" <<<"$OUT" || fail "doclint runs $p but fast.sh has no docs mapping for it: $OUT"
done

# #4735: whichever script defines the lane list, a change to it plans the docs check.
LANE_DEF="$(cd "$REPO" && grep -l '^LANES = ' scripts/*.py)" || fail "no script under scripts/ defines LANES"
OUT=$(fast_plan "$LANE_DEF")
grep -qx "plan: docs" <<<"$OUT" || fail "$LANE_DEF defines the lane list but a change to it plans no docs check: $OUT"

# #4476: each gate input plans a check that exercises it.
for row in \
  'test/grep-gate.sh|infra' \
  'test/gofmt.sh|section test/sections/120_fast_mapping.sh' \
  'test/shard-weights.txt|infra' \
  'test/fixtures/rota-flaky.golden|infra' \
  'test/smoke.sh|infra'; do
  p="${row%|*}" want="${row#*|}"
  OUT=$(fast_plan "$p")
  grep -qx "plan: $want" <<<"$OUT" || fail "$p should plan '$want': $OUT"
done
# #4740: a test library edit plans the section that tests it, besides infra.
for row in \
  'test/lib/isolate.sh|116_test_isolation.sh' \
  'test/lib/gate-lock.sh|107_gate_lock.sh' \
  'test/lib/gate-lock-race.py|107_gate_lock.sh' \
  'test/lib/forge_state.sh|176_shared_forge_fakes.sh' \
  'test/lib/fake_store.sh|190_fake_store_reader.sh' \
  'test/lib/common.sh|178_json_helpers.sh'; do
  p="${row%|*}" want="${row#*|}"
  OUT=$(fast_plan "$p")
  grep -qx "plan: section test/sections/$want" <<<"$OUT" || fail "$p should plan section $want: $OUT"
  grep -qx "plan: infra" <<<"$OUT" || fail "$p should still plan infra: $OUT"
done
# scripts/rota-bin.sh has no table row: its test is a tree scan, which always runs.
SCANS="$(cd "$REPO" && go run ./test/treescan -list)" || fail "treescan -list failed"
grep -qE '[(|]TestRotaBinHelper[|)]' <<<"$SCANS" \
  || fail "the tree scan must run TestRotaBinHelper, the test of scripts/rota-bin.sh: $SCANS"

# Every script test/gate.sh runs or sources must map to a fast-tier check beyond
# the tree scans, read from gate.sh itself (comment lines skipped).
GATE_SCRIPTS="$(grep -vE '^[[:space:]]*#' "$TESTDIR/gate.sh" \
  | grep -oE '(test|scripts)/[A-Za-z0-9_./-]+\.(py|sh)' | sort -u)"
for p in test/grep-gate.sh test/gofmt.sh; do
  grep -qxF "$p" <<<"$GATE_SCRIPTS" || fail "could not read $p out of test/gate.sh: $GATE_SCRIPTS"
done
for p in $GATE_SCRIPTS; do
  [ -f "$REPO/$p" ] || continue
  OUT=$(fast_plan "$p")
  grep -qvx "plan: tree-scans" <<<"$OUT" || fail "the gate runs $p but fast.sh maps it to no check: $OUT"
done

pass "every tagged section lint is queued for its trigger paths; dedupe and docs-only cost hold; gate inputs have a fast check"
