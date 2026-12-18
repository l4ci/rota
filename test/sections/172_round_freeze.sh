#!/usr/bin/env bash
echo "Section 172: round freeze repair designation and audited manual recovery (#2170)"
TMP_FREEZE="$(mktemp -d "$TMP/freeze.XXXXXX")"
(
  cd "$TMP_FREEZE"
  git init -q -b main
  git -c user.name=test -c user.email=test@test commit -q --allow-empty -m seed
  mkdir -p .rota .git/rota
  printf '%s\n' ".rota/" > .gitignore
  git add .gitignore
  git -c user.name=test -c user.email=test@test commit -q -m ignore-runtime
  printf '%s\n' '{"forge":{"provider":"local"},"test":{"full":["true"]}}' > .rota/config.json
  printf '%s\n' '{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","prs":["7"],"checks":["false"]}' > .git/rota/freeze.json
  OUT=$("$ROTA_BIN" --json round freeze --repair-issue 99) || vfail
  [ "$(jget data.freeze.repairIssue <<<"$OUT")" = 99 ] || fail "repair designation missing: $OUT"
  OUT=$("$ROTA_BIN" --json round freeze) || vfail
  [ "$(jget data.freeze.active <<<"$OUT")" = true ] || fail "repair designation cleared freeze: $OUT"
  rc=0; OUT=$("$ROTA_BIN" --json round freeze --clear 2>&1) || rc=$?
  [ "$rc" -eq 2 ] || fail "manual clear without reason should exit 2: $OUT"
  OUT=$("$ROTA_BIN" --json round freeze --clear --reason 'obsolete check') || vfail
  OUT=$("$ROTA_BIN" --json round freeze) || vfail
  [ "$(jget data.freeze.active <<<"$OUT")" = false ] || fail "manual clear did not persist: $OUT"
  grep -q 'obsolete check' .rota/gate-audit.jsonl || fail "manual clear missing audit reason"
  printf '%s\n' '{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","prs":["7"],"checks":["false"]}' > .git/rota/freeze.json
  OUT=$("$ROTA_BIN" --json round freeze --verify) || vfail
  OUT=$("$ROTA_BIN" --json round freeze) || vfail
  [ "$(jget data.freeze.active <<<"$OUT")" = false ] || fail "green verification did not clear freeze: $OUT"
  [ "$(jget data.freeze.clearedSHA <<<"$OUT")" = "$(git rev-parse HEAD)" ] || fail "clearance SHA missing: $OUT"
  # The on-demand base check records a green tree and clears recovery state.
  "$ROTA_BIN" config set test.baseEvery 5 >/dev/null
  printf '%s\n' '{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","checks":["false"]}' > .git/rota/freeze.json
  OUT=$("$ROTA_BIN" --json round verify-base --base main) || vfail
  [ "$(jget data.verdict <<<"$OUT")" = green ] || fail "base check did not run green: $OUT"
  [ "$(jget data.count <<<"$OUT")" = 0 ] || fail "empty landing history should count zero: $OUT"
  [ "$(jget data.commit <<<"$OUT")" = "$(git rev-parse main)" ] || fail "base check verified wrong commit: $OUT"
  grep -q 'verify-base' .git/rota/verified-base.json || fail "base verifier provenance missing"
  grep -q 'base-check' .rota/ledger.jsonl || fail "green base check missing ledger row"
  OUT=$("$ROTA_BIN" --json round freeze) || vfail
  [ "$(jget data.freeze.active <<<"$OUT")" = false ] || fail "base check did not clear freeze: $OUT"
  printf '%s\n' '{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","checks":["false"]}' > .git/rota/freeze.json
  OUT=$("$ROTA_BIN" --json round verify-base --base main) || vfail
  [ "$(jget data.verdict <<<"$OUT")" = reused ] || fail "verified tree was not reused: $OUT"
  OUT=$("$ROTA_BIN" --json round freeze) || vfail
  [ "$(jget data.freeze.active <<<"$OUT")" = false ] || fail "reused verification left freeze active: $OUT"
  cp .git/rota/verified-base.json "$TMP_FREEZE/verified-before.json"
  "$ROTA_BIN" config set test.full '["false"]' >/dev/null
  git add -f .rota/config.json
  git commit -q -m 'introduce failing verification configuration'
  rc=0; OUT=$("$ROTA_BIN" --json round verify-base --base main) || rc=$?
  [ "$rc" -eq 1 ] && [ "$(jget data.verdict <<<"$OUT")" = red ] || fail "red base check needs exit 1 and verdict: rc=$rc $OUT"
  cmp .git/rota/verified-base.json "$TMP_FREEZE/verified-before.json" || fail "red base check changed verification evidence"
  [ -n "$(jget data.culprit <<<"$OUT")" ] && [ "$(jget data.culprit <<<"$OUT")" != null ] || fail "persistent red did not identify a culprit: $OUT"
  OUT=$("$ROTA_BIN" --json round freeze) || vfail
  [ "$(jget data.freeze.active <<<"$OUT")" = true ] || fail "persistent red did not freeze landings: $OUT"
  OUT=$("$ROTA_BIN" --json round summary --round 0) || vfail
  [ "$(jget data.escapes <<<"$OUT")" = 1 ] || fail "escape missing from round summary: $OUT"
  OUT=$("$ROTA_BIN" --json round freeze --clear --reason 'accept known base failure') || vfail
  [ "$(jget data.freeze.baseCheckOverride <<<"$OUT")" = true ] || fail "manual clear did not persist the periodic override: $OUT"
  rc=0; OUT=$("$ROTA_BIN" --json round verify-base --base main) || rc=$?
  [ "$rc" -eq 1 ] || fail "explicit red recheck should still report red: $OUT"
  OUT=$("$ROTA_BIN" --json round freeze) || vfail
  [ "$(jget data.freeze.active <<<"$OUT")" = false ] && [ "$(jget data.freeze.baseCheckOverride <<<"$OUT")" = true ] || fail "red recheck revoked manual clear: $OUT"
  OUT=$("$ROTA_BIN" --json round summary --round 0) || vfail
  [ "$(jget data.escapes <<<"$OUT")" = 1 ] || fail "repeat culprit inflated escape count: $OUT"
  "$ROTA_BIN" config set test.full '["true"]' >/dev/null
  git add -f .rota/config.json
  git commit -q -m 'repair verification configuration'
  OUT=$("$ROTA_BIN" --json round verify-base --base main) || vfail
  OUT=$("$ROTA_BIN" --json round freeze) || vfail
  [ "$(jget data.freeze.active <<<"$OUT")" = false ] || fail "verified recovery left the base frozen: $OUT"
  [ "$(jget data.freeze.baseCheckOverride <<<"$OUT")" != true ] || fail "verified recovery kept manual override: $OUT"
  "$ROTA_BIN" config set test.fullWhere ci >/dev/null
  OUT=$("$ROTA_BIN" --json round verify-base --base main) || vfail
  [ "$(jget data.verdict <<<"$OUT")" = skipped ] || fail "CI base check should skip: $OUT"
  "$ROTA_BIN" config set test.fullWhere local >/dev/null
  "$ROTA_BIN" config set test.full '[]' >/dev/null
  OUT=$("$ROTA_BIN" round verify-base --base main) || vfail
  [[ "$OUT" == *'BASE-CHECK skipped — test.full empty'* ]] || fail "empty test.full skip reason was not truthful: $OUT"
)
rm -rf "$TMP_FREEZE"
pass "freeze repair designation, audited recovery and green/reused/red/CI base checks"
