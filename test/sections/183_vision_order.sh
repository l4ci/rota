echo "vision smoke reset survives an earlier milestone fixture (#5461)"

# 01_status leaves M01.md and M07.md in the runner's shared project. Run the
# real sections in one sandbox, using the binary the outer runner built.
VISION_ORDER_LOG="$(mktemp)"
VISION_ORDER_RC=0
SECTION_LIST="test/sections/01_status.sh
test/sections/12_vision.sh" bash "$TESTDIR/runner.sh" > "$VISION_ORDER_LOG" 2>&1 || VISION_ORDER_RC=$?
if [ "$VISION_ORDER_RC" -ne 0 ]; then
  cat "$VISION_ORDER_LOG"
  fail "vision after status exited $VISION_ORDER_RC"
fi
grep -q 'All smoke tests passed' "$VISION_ORDER_LOG" || fail "vision order run did not finish"
rm -f "$VISION_ORDER_LOG"
pass "vision passes after a section that leaves M01.md in the same sandbox"
