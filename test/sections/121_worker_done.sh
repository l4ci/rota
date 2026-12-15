echo "worker done: refuses a finished slot without a test.fast proof row (#394)"

TMP_WD="$(mktemp -d "$TMP/workerdone.XXXXXX")"
WDP="$TMP_WD/proj"
mkdir -p "$WDP/.rota"
printf '# Backlog\n\n## Bugs\n\n- **[B07] [Major] Parser drops foo.** Small.\n' > "$WDP/.rota/BACKLOG.md"
# This fixture has a local bare origin and no PR. Pin the code forge so done's
# open-PR discovery does not assume GitHub for the unrecognized remote URL.
echo '{"forge":{"provider":"local"},"test":{"fast":["echo fast"]}}' > "$WDP/.rota/config.json"
(
  cd "$WDP" && git init -q -b feat/x . && git config user.email t@t && git config user.name t \
    && echo seed > seed.txt && git add seed.txt .rota/BACKLOG.md .rota/config.json && git commit -q -m seed
) || fail "worker-done fixture repo setup failed"
# done also wants the branch pushed (#1529): the PR is opened before it.
( git init -q --bare "$TMP_WD/origin.git" && cd "$WDP" && git remote add origin "$TMP_WD/origin.git" && git push -q origin feat/x ) \
    || fail "worker-done fixture origin setup failed"
echo '{"slots":[{"name":"ben","branch":"feat/x","task":"B07","state":"busy"}]}' > "$WDP/.rota/workers.json"
# done refuses a dirty tree (#1529): keep untracked .rota state (registry, proof rows) out of it.
echo '.rota/*' >> "$WDP/.git/info/exclude"
wdrun() { ( cd "$WDP" && "$ROTA_BIN" --json "$@" 2>/dev/null ); }

RC=0; OUT=$(wdrun worker done ben) || RC=$?
[ "$RC" = "4" ] && [ "$(echo "$OUT" | jget data.changed)" = "false" ] || fail "no proof row should exit 4: rc=$RC $OUT"
pass "a slot without a test.fast proof row is refused, exit 4"

wdrun proof record B07 -- "echo fast" > /dev/null || fail "proof record failed"
( cd "$WDP" && git commit -q --allow-empty -m more && git push -q origin feat/x )
RC=0; wdrun worker done ben > /dev/null || RC=$?
[ "$RC" = "4" ] || fail "a PASS row at an older sha should exit 4: rc=$RC"
pass "a PASS row at an older sha does not count"

wdrun proof record B07 -- "echo fast" > /dev/null || fail "proof record at HEAD failed"
RC=0; OUT=$(wdrun worker done ben) || RC=$?
[ "$RC" = "0" ] && [ "$(echo "$OUT" | jget data.changed)" = "true" ] || fail "a PASS row at HEAD should exit 0: rc=$RC $OUT"
[ "$(slot_field "$WDP/.rota/workers.json" ben state)" = "done" ] || fail "slot ben should be recorded done"
pass "a PASS row at HEAD marks the slot done"

echo '{"forge":{"provider":"local"}}' > "$WDP/.rota/config.json"
( cd "$WDP" && git commit -q -am "unset test.fast" && git push -q origin feat/x )
echo '{"slots":[{"name":"ben","branch":"feat/x","task":"B07","state":"busy"}]}' > "$WDP/.rota/workers.json"
RC=0; OUT=$(wdrun worker done ben) || RC=$?
[ "$RC" = "0" ] && [ "$(echo "$OUT" | jget data.proofSkipped)" = "true" ] || fail "unset test.fast should skip the proof half: rc=$RC $OUT"
pass "an unset test.fast skips the proof half"

# A relay written after the worker's last test run and before done (#964): the
# slot's inbox holds it, done refuses until the worker has read it.
echo '{"forge":{"provider":"local"},"test":{"fast":["echo fast"]}}' > "$WDP/.rota/config.json"
( cd "$WDP" && git commit -q -am "set test.fast" && git push -q origin feat/x )
python3 - "$WDP/.rota/workers.json" <<'PYEOF'
import json, sys
p = sys.argv[1]
d = {"slots": [{"name": "ben", "branch": "feat/x", "task": "B07", "state": "busy",
                "inbox": [{"seq": 1, "round": 3, "ts": "2026-10-20T09:00:00Z", "kind": "review",
                           "text": "REVIEW https://github.com/o/r/pull/9 (1 items)\n> please rename x"}]}]}
json.dump(d, open(p, "w"))
PYEOF
( cd "$WDP" && "$ROTA_BIN" proof record B07 -- "echo fast" >/dev/null ) || fail "proof record at HEAD failed"
RC=0; OUT=$(wdrun worker done ben) || RC=$?
[ "$RC" = "4" ] && [ "$(echo "$OUT" | jget data.unread)" = "1" ] && [ "$(echo "$OUT" | jget data.changed)" = "false" ] \
  || fail "done with unread mail should exit 4 with data.unread 1: rc=$RC $OUT"
[ "$(slot_field "$WDP/.rota/workers.json" ben state)" = "busy" ] || fail "a refused done must leave slot ben busy"
pass "worker done refuses while the inbox holds unread mail"

RC=0; OUT=$(wdrun worker inbox ben) || RC=$?
[ "$RC" = "0" ] && [ "$(echo "$OUT" | jget data.unread)" = "1" ] && grep -q 'please rename x' <<<"$OUT" \
  || fail "worker inbox should list the unread relay: rc=$RC $OUT"
RC=0; OUT=$(wdrun worker inbox ben --ack --upto 1) || RC=$?
[ "$RC" = "0" ] && [ "$(echo "$OUT" | jget data.acked)" = "1" ] || fail "worker inbox --ack should mark the relay read: rc=$RC $OUT"
OUT=$(wdrun worker inbox ben) || vfail
[ "$(echo "$OUT" | jget data.unread)" = "0" ] || fail "an acknowledged relay should not list again: $OUT"
pass "worker inbox lists unread relays and --ack marks them read"

RC=0; OUT=$(wdrun worker done ben) || RC=$?
[ "$RC" = "0" ] && [ "$(echo "$OUT" | jget data.changed)" = "true" ] || fail "done after --ack should succeed: rc=$RC $OUT"
pass "worker done succeeds once the inbox is read"
