echo "F02: debug counter Iron Law gate"

# ── fixture ─────────────────────────────────────────────────────────────────
TMP_DEBUG="$(mktemp -d)"

(
  cd "$TMP_DEBUG"
  git init -q
  git config user.email "test@test.com"
  git config user.name "Test"
  git commit -q --allow-empty -m "seed"
  git checkout -q -b rota/F02-smoke

  mkdir -p .rota

  SF=".rota/debug/rota-F02-smoke.json"
  # sget <field>: one field of the state file, via the contract-shaped `show` data
  sget() { hvj debug counter show | jget "data.$1"; }

  # ── (a) init creates the file with expected schema ───────────────────────
  OUT=$(hvj debug counter init F02) || { fail "init exited non-zero"; }
  [ "$(jget data.session <<<"$OUT")" = "rota-F02-smoke" ] || { fail "init session wrong: $OUT"; }
  [ "$(jget data.bugId <<<"$OUT")" = "F02" ] || { fail "init bugId wrong: $OUT"; }
  [ "$(jget data.changed <<<"$OUT")" = "true" ] || { fail "first init should report changed: $OUT"; }
  [ -f "$SF" ] || { fail "session file missing"; }
  python3 -c "
import json, sys
d = json.load(open('$SF'))
assert d['session'] == 'rota-F02-smoke', f\"session={d['session']}\"
assert d['bug_id'] == 'F02', f\"bug_id={d['bug_id']}\"
assert d['failed_fixes'] == 0, f\"failed_fixes={d['failed_fixes']}\"
assert d['attempts'] == [], f\"attempts={d['attempts']}\"
" || { fail "schema check"; }
  [ "$(sget session)" = "rota-F02-smoke" ] || { fail "show session wrong"; }
  [ "$(sget failedFixes)" = "0" ] || { fail "show failedFixes wrong"; }
  [ "$(sget attempts)" = "[]" ] || { fail "show attempts wrong"; }

  # ── (b) init is idempotent ────────────────────────────────────────────────
  started_before="$(sget startedAt)" || vfail
  OUT=$(hvj debug counter init F02) || { fail "repeat init exited non-zero"; }
  [ "$(jget data.changed <<<"$OUT")" = "false" ] || { fail "repeat init should report changed=false: $OUT"; }
  started_after="$(sget startedAt)" || vfail
  [ "$started_before" = "$started_after" ] || { fail "init not idempotent (timestamp changed)"; }

  # ── (c) record-attempt reports the attempt number and (d) fail marks outcome ───
  # Pattern: record → fail → record → fail → record → fail (one pending at a time)
  n1="$(hvj debug counter record-attempt --hypothesis "hyp-one" --commit "abc1111" | jget data.attempt)" || vfail
  [ "$n1" = "1" ] || { fail "first attempt number expected 1, got $n1"; }
  f1="$(hvj debug counter fail | jget data.failedFixes)" || vfail
  [ "$f1" = "1" ] || { fail "fail#1 expected 1, got $f1"; }
  [ "$(sget attempts[0].outcome)" = "failed" ] || { fail "attempt[0] not marked failed"; }
  [ -n "$(sget attempts[0].endedAt)" ] || { fail "attempt[0] has no endedAt"; }

  n2="$(hvj debug counter record-attempt --hypothesis "hyp-two" --commit "abc2222" | jget data.attempt)" || vfail
  [ "$n2" = "2" ] || { fail "second attempt number expected 2, got $n2"; }
  f2="$(hvj debug counter fail | jget data.failedFixes)" || vfail
  [ "$f2" = "2" ] || { fail "fail#2 expected 2, got $f2"; }

  n3="$(hvj debug counter record-attempt --hypothesis "hyp-three" --commit "abc3333" | jget data.attempt)" || vfail
  [ "$n3" = "3" ] || { fail "third attempt number expected 3, got $n3"; }
  f3="$(hvj debug counter fail | jget data.failedFixes)" || vfail
  [ "$f3" = "3" ] || { fail "fail#3 expected 3, got $f3"; }

  # verify attempts array has 3 entries all failed
  hvj debug counter show | python3 -c "
import json, sys
d = json.load(sys.stdin)['data']
assert len(d['attempts']) == 3, f\"expected 3 attempts, got {len(d['attempts'])}\"
assert all(a['outcome'] == 'failed' for a in d['attempts']), d['attempts']
assert d['failedFixes'] == 3, f\"failedFixes={d['failedFixes']}\"
" || { fail "attempts array or failedFixes wrong"; }

  # fail and pass need a pending attempt — exit 4, nothing changes
  rc=0; OUT=$(hvj debug counter fail 2>/dev/null) || rc=$?
  [ "$rc" = "4" ] || { fail "fail with no pending attempt should exit 4, got $rc"; }
  [ "$(jget data.changed <<<"$OUT")" = "false" ] || { fail "refused fail should report changed=false: $OUT"; }
  rc=0; hvj debug counter pass >/dev/null 2>&1 || rc=$?
  [ "$rc" = "4" ] || { fail "pass with no pending attempt should exit 4, got $rc"; }
  [ "$(sget failedFixes)" = "3" ] || { fail "refused fail changed failedFixes"; }

  # record-attempt needs both flags — exit 2
  rc=0; hvj debug counter record-attempt --hypothesis "no-commit" >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "record-attempt without --commit should exit 2, got $rc"; }

  # ── (e) summary renders markdown ─────────────────────────────────
  SUMMARY="$(hvj debug counter summary | jget data.markdown)" || vfail
  # counter fail records no verdict, so the item is not halted and the note says so
  grep -q "Fix attempts for \[F02\]" <<<"$SUMMARY" || { fail "summary missing header"; }
  grep -q "Failed fixes recorded for this item: 0\." <<<"$SUMMARY" || { fail "summary wrong item count"; }
  grep -q "abc1111" <<<"$SUMMARY" || { fail "summary missing commit abc1111"; }
  grep -q "abc2222" <<<"$SUMMARY" || { fail "summary missing commit abc2222"; }
  grep -q "abc3333" <<<"$SUMMARY" || { fail "summary missing commit abc3333"; }
  grep -q "hyp-one" <<<"$SUMMARY" || { fail "summary missing hypothesis hyp-one"; }
  grep -q "hyp-two" <<<"$SUMMARY" || { fail "summary missing hypothesis hyp-two"; }
  grep -q "hyp-three" <<<"$SUMMARY" || { fail "summary missing hypothesis hyp-three"; }
  grep -q "Next steps" <<<"$SUMMARY" || { fail "summary missing Next steps section"; }

  # ── (f) pass flow (clear + re-init to start fresh) ────────────────────────
  hvj debug counter clear >/dev/null || { fail "clear exited non-zero"; }
  [ ! -f "$SF" ] || { fail "clear did not remove file"; }

  hvj debug counter init F02 >/dev/null || { fail "re-init exited non-zero"; }
  # summary with no attempts is a read-only "no" — exit 1, empty markdown
  rc=0; OUT=$(hvj debug counter summary 2>/dev/null) || rc=$?
  [ "$rc" = "1" ] || { fail "summary with no attempts should exit 1, got $rc"; }
  [ -z "$(jget data.markdown <<<"$OUT")" ] || { fail "summary with no attempts should have empty markdown: $OUT"; }
  hvj debug counter record-attempt --hypothesis "clean-hyp" --commit "cccc000" >/dev/null || { fail "record-attempt failed"; }
  [ "$(hvj debug counter pass | jget data.attempt)" = "1" ] || { fail "pass should report attempt 1"; }
  [ "$(sget attempts[0].outcome)" = "passed" ] || { fail "pass outcome wrong"; }
  [ "$(sget failedFixes)" = "0" ] || { fail "failedFixes should be 0 for pass flow, got $(sget failedFixes)"; }

  # ── (g) clear removes file and is idempotent ──────────────────────────────
  OUT=$(hvj debug counter clear) || { fail "clear exited non-zero"; }
  [ "$(jget data.changed <<<"$OUT")" = "true" ] || { fail "clear of an existing session should report changed: $OUT"; }
  [ ! -f "$SF" ] || { fail "second clear left file"; }
  OUT=$(hvj debug counter clear) || { fail "clear must be idempotent (exit 0)"; }
  [ "$(jget data.changed <<<"$OUT")" = "false" ] || { fail "idempotent clear should report changed=false: $OUT"; }

  # ── (h) show exits 3 when no session exists ───────────────────────────────
  rc=0; hvj debug counter show >/dev/null 2>&1 || rc=$?
  [ "$rc" = "3" ] || { fail "show should exit 3 when no session, got $rc"; }
) || exit 1

rm -rf "$TMP_DEBUG"
pass "debug counter: init/idempotent/record-attempt/fail/pass/summary/clear/show all correct"
