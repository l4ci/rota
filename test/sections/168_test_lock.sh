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
# Every wait is also bounded (TL_WAIT seconds), since smoke shards have no timeout and a
# lock bug must fail the gate, not hang it. The commands stop waiting when the fixture
# dir is gone, so a failed section leaves no loop behind.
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
TL_WAIT=60
# tl_until <what> <command...>: poll until the command succeeds; fail after TL_WAIT s.
# The commands under test are released first, so the failure leaves none waiting.
tl_until() {
  local what="$1" end=$((SECONDS + TL_WAIT)); shift
  until "$@"; do
    if [ "$SECONDS" -ge "$end" ]; then
      : > "$TMP_TL/release"; : > "$TMP_TL/abort"
      fail "timed out after ${TL_WAIT}s waiting for $what: $(cat "$TMP_TL"/*.err 2>/dev/null)"
    fi
    sleep 0.1
  done
}
exited() { ! kill -0 "$1" 2>/dev/null; }
held_or_exited() { [ -d "$TMP_TL/held" ] || exited "$FIRST"; }
waiting_or_exited() { says_waiting "$TMP_TL/second.err" || exited "$SECOND"; }
both_inside() { [ "$(ls "$TMP_TL/both" | wc -l)" -ge 2 ]; }
# A run that queues, or exits before both are inside, ends the test.slots 2 wait. The exit
# check comes first: a run only passes after both markers exist.
pair_settled() {
  says_waiting "$TMP_TL/a.err" "$TMP_TL/b.err" && return 0
  { exited "$A" || exited "$B"; } && return 0
  both_inside
}

# Pin one slot: `rota init` in an earlier section seeds the shared smoke HOME's global
# test.slots to the roster size (#4092), so the default is not 1 here.
printf '{"test":{"slots":1,"fast":["sh %s/hold.sh"]}}\n' "$TMP_TL" > "$TLP/.rota/config.json"
tlrun test run fast >/dev/null 2>"$TMP_TL/first.err" &
FIRST=$!
tl_until "the first run to take the test lock" held_or_exited
[ -d "$TMP_TL/held" ] || fail "the first run never took the test lock: $(cat "$TMP_TL/first.err")"
tlrun test run fast >/dev/null 2>"$TMP_TL/second.err" &
SECOND=$!
tl_until "the second run to say it waits" waiting_or_exited
: > "$TMP_TL/release"
tl_until "the first run to exit" exited "$FIRST"
tl_until "the second run to exit" exited "$SECOND"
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
# A run that queues or dies early would leave the other inside forever: abort it, then
# fail below.
tl_until "two runs inside the test lock" pair_settled
both_inside && ! says_waiting "$TMP_TL/a.err" "$TMP_TL/b.err" || : > "$TMP_TL/abort"
tl_until "run a to exit" exited "$A"
tl_until "run b to exit" exited "$B"
RC_A=0; wait "$A" || RC_A=$?
RC_B=0; wait "$B" || RC_B=$?
[ ! -s "$TMP_TL/a.err" ] && [ ! -s "$TMP_TL/b.err" ] || fail "test.slots 2 should not make either run wait: $(cat "$TMP_TL/a.err" "$TMP_TL/b.err")"
[ "$RC_A" = "0" ] && [ "$RC_B" = "0" ] || fail "both runs should pass under test.slots 2, got $RC_A and $RC_B"
pass "test.slots 2 lets two runs hold the lock together"

# The verb the gate uses: the command runs holding a slot and its exit status comes back.
RC=0; tlrun test lock -- sh -c 'exit 7' >/dev/null 2>&1 || RC=$?
[ "$RC" = "7" ] || fail "test lock should return the command's exit status, got $RC"
pass "rota test lock returns the command's exit status"
