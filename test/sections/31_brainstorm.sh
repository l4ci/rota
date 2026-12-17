echo "## design add / show / rm / list (brainstorm family)"

DSN_TMP="$(mktemp -d)"
(
  cd "$DSN_TMP"
  mkdir -p .rota

  # 1. design add positive — exit 0, data.id is F00, file lands with id frontmatter
  OUT=$(hvj design add F00 --title "smoke design") || { fail "design add F00 exited non-zero"; }
  [ -f .rota/designs/F00.md ] || { fail ".rota/designs/F00.md not created"; }
  grep -q "^id: F00$" .rota/designs/F00.md || { fail "frontmatter missing id: F00"; }
  grep -q "^title: smoke design$" .rota/designs/F00.md || { fail "frontmatter missing title"; }

  # 3. design add rejects milestone-shape ID — exit 2
  rc=0; hvj design add M01 --title "x" >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "M01 should be rejected with exit 2, got $rc"; }

  # 5. design show positive — exit 0, body carries the id frontmatter (text mode prints it verbatim)
  OUT=$("$ROTA_BIN" design show F00) || { fail "design show F00 exited non-zero"; }
  grep -q "^id: F00$" <<<"$OUT" || { fail "design show did not print id: F00"; }
  OUT=$(hvj design show F00 | jget data.body) || { fail "design show --json exited non-zero"; }
  grep -q "^id: F00$" <<<"$OUT" || { fail "design show data.body missing id: F00"; }

  # 6. design show miss — exit 3
  rc=0; hvj design show F99 >/dev/null 2>&1 || rc=$?
  [ "$rc" = "3" ] || { fail "design show F99 (missing) should exit 3, got $rc"; }

  # 7. design list non-empty — one F00 entry
  OUT=$(hvj design list) || { fail "design list exited non-zero"; }
  python3 -c "
import json, sys
data = json.load(sys.stdin)['data']['designs']
assert isinstance(data, list), f'expected list, got {type(data).__name__}'
assert len(data) == 1, f'expected 1 entry, got {len(data)}: {data}'
assert data[0]['id'] == 'F00', f'id wrong: {data[0]}'
assert data[0]['title'] == 'smoke design', f'title wrong: {data[0]}'
assert data[0]['status'] == 'draft', f'status wrong: {data[0]}'
" <<<"$OUT" || { fail "design list JSON shape wrong"; }

  # 8. design rm positive — exit 0, file removed
  hvj design rm F00 >/dev/null || { fail "design rm F00 exited non-zero"; }
  [ ! -f .rota/designs/F00.md ] || { fail ".rota/designs/F00.md still present after rm"; }

  # 10. design list empty after rm — designs is []
  OUT=$(hvj design list) || { fail "design list (empty) exited non-zero"; }
  [ "$(jget data.designs <<<"$OUT")" = "[]" ] || { fail "design list did not report [] after rm: '$OUT'"; }
) || fail "design family assertions"
rm -rf "$DSN_TMP"
pass "design add / show / rm / list: writer + resolve + lookup contracts hold under happy + error paths"

echo "## design amend (T110 — section amend via shared artifact-amend lib)"

AMD_TMP="$(mktemp -d)"
(
  cd "$AMD_TMP"
  mkdir -p .rota

  hvj design add F00 --title "amend smoke" >/dev/null || { fail "seeding design failed"; }

  # a. replace on an existing section — exit 0; new text shows, old placeholder gone, other section untouched
  printf 'Ship the amend helper.\n' > body-replace.md
  OUT=$(hvj design amend F00 --section Goal --mode replace --body-file body-replace.md) \
    || { fail "design amend --mode replace exited non-zero"; }
  [ "$(jget data.changed <<<"$OUT")" = "true" ] || { fail "amend replace should report changed: '$OUT'"; }
  OUT=$("$ROTA_BIN" design show F00) || { fail "show after replace exited non-zero"; }
  grep -q "Ship the amend helper." <<<"$OUT" || { fail "replaced Goal text missing"; }
  if grep -q "one sentence — what shipping" <<<"$OUT"; then fail "old Goal placeholder still present after replace"; fi
  grep -q "the chosen shape, the moving parts" <<<"$OUT" || { fail "Design section was clobbered by Goal replace"; }

  # b. append to a section — exit 0; both prior content and appended text present; next heading intact
  printf 'And keep it atomic.\n' > body-append.md
  hvj design amend F00 --section Goal --mode append --body-file body-append.md >/dev/null \
    || { fail "design amend --mode append exited non-zero"; }
  OUT=$("$ROTA_BIN" design show F00) || { fail "show after append exited non-zero"; }
  grep -q "Ship the amend helper." <<<"$OUT" || { fail "prior Goal content lost after append"; }
  grep -q "And keep it atomic." <<<"$OUT" || { fail "appended Goal text missing"; }
  grep -q "^## Design$" <<<"$OUT" || { fail "## Design heading not intact after append"; }

  # c. non-existent section — exit 3
  rc=0; hvj design amend F00 --section Nope --mode replace --body-file body-replace.md >/dev/null 2>&1 || rc=$?
  [ "$rc" = "3" ] || { fail "amend bogus section should exit 3, got $rc"; }

  # d. missing design ID (no file) — exit 3
  rc=0; hvj design amend F99 --section Goal --mode replace --body-file body-replace.md >/dev/null 2>&1 || rc=$?
  [ "$rc" = "3" ] || { fail "amend missing design should exit 3, got $rc"; }

  # e. bad ID shape — exit 2
  rc=0; hvj design amend S01 --section Goal --mode replace --body-file body-replace.md >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "bad ID shape S01 should exit 2, got $rc"; }
) || fail "design amend assertions"
rm -rf "$AMD_TMP"
pass "design amend: replace/append section contracts hold; rejects bad section, missing design, bad ID"

echo "## /rota-plan integration with --design pointer"

PLN_TMP="$(mktemp -d)"
(
  cd "$PLN_TMP"
  mkdir -p .rota

  # Seed a design artifact via the writer verb
  hvj design add F00 --title "design for F00" >/dev/null || { fail "seeding design failed"; }

  # 11. plan add --design writes a plan with design: frontmatter pointer
  KEY=$(hvj plan add M01-F00 --title "plan for F00" --design F00 | jget data.key) || { fail "plan add --design exited non-zero"; }
  [ "$KEY" = "M01-F00" ] || { fail "plan key wrong: '$KEY'"; }
  PLAN=".rota/plans/M01-F00.md"
  [ -f "$PLAN" ] || { fail "plan file not created"; }
  grep -q "^design: \.rota/designs/F00\.md$" "$PLAN" || { fail "plan frontmatter missing design pointer"; }

  # 12. plan add --design rejects a design that does not exist — exit 3
  rc=0; hvj plan add M01-B99 --title "x" --design B98 >/dev/null 2>&1 || rc=$?
  [ "$rc" = "3" ] || { fail "missing design file should exit 3, got $rc"; }
) || fail "/rota-plan --design integration assertions"
rm -rf "$PLN_TMP"
pass "plan add --design records design pointer in frontmatter; rejects a missing design"


echo "## brainstorm.edgeProbe (opt-in edge and prohibition probe in Step 3)"

(
  SKILL="$REPO/skills/rota-brainstorm/SKILL.md"
  STEP3=$(awk '/^## Step 3 /{f=1;next} /^## Step 4 /{f=0} f' "$SKILL")
  PROBE=$(cat "$REPO/skills/rota-brainstorm/edge-probe.md")

  # a. the key is a bool defaulting to false
  OUT=$("$ROTA_BIN" config show brainstorm.edgeProbe) || { fail "config show brainstorm.edgeProbe exited non-zero"; }
  grep -q "brainstorm.edgeProbe = false" <<<"$OUT" || { fail "brainstorm.edgeProbe should default to false: '$OUT'"; }

  # b. off state: Step 3 gates the probe on the key and says the default leaves brainstorm unchanged
  grep -q "brainstorm.edgeProbe" <<<"$STEP3" || { fail "Step 3 does not name brainstorm.edgeProbe"; }
  grep -qi "off.*unchanged\|unchanged.*off\|false.*unchanged" <<<"$STEP3" || { fail "Step 3 does not say the probe is skipped when the key is false"; }

  grep -q "edge-probe.md" <<<"$STEP3" || { fail "Step 3 does not link edge-probe.md"; }

  # c. on state: all eight categories, covered/dismissed record, the one prohibition question, negative AC
  for cat in boundary empty ordering idempotency concurrency encoding precision adjacency; do
    grep -qi "$cat" <<<"$PROBE" || { fail "edge-probe.md misses category '$cat'"; }
  done
  grep -q 'covered: <how>' <<<"$PROBE" || { fail "edge-probe.md lacks the 'covered: <how>' record"; }
  grep -q 'dismissed: <reason>' <<<"$PROBE" || { fail "edge-probe.md lacks the 'dismissed: <reason>' record"; }
  grep -q 'What must this never do?' <<<"$PROBE" || { fail "edge-probe.md lacks the prohibition question"; }
  grep -qi "prohibition" <<<"$PROBE" || { fail "edge-probe.md does not turn answers into prohibition AC"; }

  # d. one draft, one approval; skipped when the issue body already has ## Acceptance
  grep -qi "no extra approval" <<<"$PROBE" || { fail "edge-probe.md does not say the probe adds no approval step"; }
  grep -q '## Acceptance' <<<"$PROBE" || { fail "edge-probe.md does not skip the probe when ## Acceptance exists"; }

  # e. docs describe the key
  grep -q "brainstorm.edgeProbe" "$REPO/docs/usage/brainstorm.md" || { fail "docs/usage/brainstorm.md misses brainstorm.edgeProbe"; }
  grep -q "brainstorm.edgeProbe" "$REPO/docs/usage/configuration.md" || { fail "docs/usage/configuration.md misses brainstorm.edgeProbe"; }
) || fail "brainstorm.edgeProbe assertions"
pass "brainstorm.edgeProbe: bool default false; Step 3 probe text for off and on; docs describe the key"
