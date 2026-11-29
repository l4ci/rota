echo "test lock: a second heavy run waits for the first (#1815)"

TMP_TL="$(mktemp -d "$TMP/testlock.XXXXXX")"
TLP="$TMP_TL/proj"
mkdir -p "$TLP/.rota"
(
  cd "$TLP" && git init -q -b main . && git config user.email t@t && git config user.name t \
    && echo seed > seed.txt && git add seed.txt && git commit -q -m seed
) || fail "test-lock fixture repo setup failed"
# The gate runs this suite inside its own lock slot and marks it held; the fixture is a
# different repo, but strip the mark so these runs queue the way a developer's do.
tlrun() { ( cd "$TLP" && env -u ROTA_TEST_LOCK_HELD "$ROTA_BIN" "$@" ); }

# No assertion here depends on how fast a run starts (#4534): the test commands signal
# through marker files, and each wait ends on a marker or on the awaited run exiting.
# The commands also stop waiting when the fixture dir is gone, so a failed section
# leaves no loop behind.
#
# hold.sh: the first run to arrive marks that it runs (so it holds the lock) and keeps
# it until released; a later run passes straight through.
cat > "$TMP_TL/hold.sh" <<EOF
mkdir "$TMP_TL/held" 2>/dev/null || exit 0
while [ -d "$TMP_TL" ] && [ ! -e "$TMP_TL/release" ]; do sleep 0.1; done
EOF
# both.sh: each run marks itself and stays until two runs are inside at once.
mkdir "$TMP_TL/both"
cat > "$TMP_TL/both.sh" <<EOF
: > "$TMP_TL/both/\$\$"
while [ -d "$TMP_TL" ] && [ ! -e "$TMP_TL/abort" ]; do
  [ "\$(ls "$TMP_TL/both" | wc -l)" -ge 2 ] && exit 0
  sleep 0.1
done
exit 1
EOF
says_waiting() { grep -q 'waiting for the test lock' "$@"; }

# Pin one slot: `rota init` in an earlier section seeds the shared smoke HOME's global
# test.slots to the roster size (#4092), so the default is not 1 here.
printf '{"test":{"slots":1,"fast":["sh %s/hold.sh"]}}\n' "$TMP_TL" > "$TLP/.rota/config.json"
tlrun test run fast >/dev/null 2>"$TMP_TL/first.err" &
FIRST=$!
while [ ! -d "$TMP_TL/held" ] && kill -0 "$FIRST" 2>/dev/null; do sleep 0.1; done
[ -d "$TMP_TL/held" ] || fail "the first run never took the test lock: $(cat "$TMP_TL/first.err")"
tlrun test run fast >/dev/null 2>"$TMP_TL/second.err" &
SECOND=$!
while ! says_waiting "$TMP_TL/second.err" && kill -0 "$SECOND" 2>/dev/null; do sleep 0.1; done
: > "$TMP_TL/release"
wait "$FIRST" || fail "the first run should pass"
RC=0; wait "$SECOND" || RC=$?
[ "$RC" = "0" ] || fail "the waiting run should pass once it gets the slot, got $RC"
grep -q 'waiting for the test lock (held by [0-9]* test run)' "$TMP_TL/second.err" \
  || fail "the second run should say it waits for the test lock: $(cat "$TMP_TL/second.err")"
[ ! -s "$TMP_TL/first.err" ] || fail "the first run held a free lock and should print nothing: $(cat "$TMP_TL/first.err")"
pass "a second rota test run waits and says so on stderr"

# test.slots 2: two runs hold the lock at once, neither waits.
printf '{"test":{"slots":2,"fast":["sh %s/both.sh"]}}\n' "$TMP_TL" > "$TLP/.rota/config.json"
tlrun test run fast >/dev/null 2>"$TMP_TL/a.err" &
A=$!
tlrun test run fast >/dev/null 2>"$TMP_TL/b.err" &
B=$!
# A run that queues would leave the other inside forever: release it, then fail below.
while { kill -0 "$A" 2>/dev/null || kill -0 "$B" 2>/dev/null; } \
  && ! says_waiting "$TMP_TL/a.err" "$TMP_TL/b.err"; do sleep 0.1; done
if says_waiting "$TMP_TL/a.err" "$TMP_TL/b.err"; then : > "$TMP_TL/abort"; fi
RC_A=0; wait "$A" || RC_A=$?
RC_B=0; wait "$B" || RC_B=$?
[ ! -s "$TMP_TL/a.err" ] && [ ! -s "$TMP_TL/b.err" ] || fail "test.slots 2 should not make either run wait: $(cat "$TMP_TL/a.err" "$TMP_TL/b.err")"
[ "$RC_A" = "0" ] && [ "$RC_B" = "0" ] || fail "both runs should pass under test.slots 2, got $RC_A and $RC_B"
pass "test.slots 2 lets two runs hold the lock together"

# The verb the gate uses: the command runs holding a slot and its exit status comes back.
RC=0; tlrun test lock -- sh -c 'exit 7' >/dev/null 2>&1 || RC=$?
[ "$RC" = "7" ] || fail "test lock should return the command's exit status, got $RC"
pass "rota test lock returns the command's exit status"
