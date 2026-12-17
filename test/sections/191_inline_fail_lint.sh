#!/usr/bin/env bash
# #5621: an inline echo-FAIL-then-exit form bypasses fail(), so the runner
# reads the exit as a harness error instead of a smoke assertion. The section
# convention scan refuses the inline form.
echo "Section 191: inline FAIL exits are refused"
TMP_IF="$(mktemp -d)"
# Fixtures are built from parts so this file does not hold the inline form itself.
W=FAI
mkdir "$TMP_IF/bad" "$TMP_IF/bad2" "$TMP_IF/good"
printf '%s\n' "[ -f x ] || { echo \"${W}L: no x\"; exit 1; }" > "$TMP_IF/bad/x.sh"
printf '%s\n' "[ -f x ] || { echo \"[${W}L] no x\"; exit 1; }" > "$TMP_IF/bad2/x.sh"
printf '%s\n' '[ -f x ] || fail "no x"' "# was { echo \"${W}L: x\"; exit 1; }" \
  "echo \"iron law: ship refuses after ${W}L\"" > "$TMP_IF/good/x.sh"
for d in bad bad2; do
  rc=0
  (check_section_conventions "$TMP_IF/$d") >/dev/null 2>&1 || rc=$?
  [ "$rc" -ne 0 ] || fail "convention scan accepted an inline FAIL exit ($d)"
done
rc=0
(check_section_conventions "$TMP_IF/good") >/dev/null 2>&1 || rc=$?
[ "$rc" -eq 0 ] || fail "convention scan rejected fail() or a comment/narration mentioning FAIL (rc=$rc)"
pass "convention scan refuses an inline FAIL exit"

# fail() exits with the runner's assertion code, not a bare 1.
rc=0
( ROTA_SMOKE_ASSERTION_EXIT=77; fail "x" ) >/dev/null 2>&1 || rc=$?
[ "$rc" -eq 77 ] || fail "fail() ignored ROTA_SMOKE_ASSERTION_EXIT (rc=$rc)"
pass "fail() honours ROTA_SMOKE_ASSERTION_EXIT"

rm -rf "$TMP_IF"
