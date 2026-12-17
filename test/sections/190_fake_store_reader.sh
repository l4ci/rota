echo "Section 190: one reader for the fake tracker's store spells state_reason one way (#5619)"
# Sections read the fake store through fake_issue instead of their own python snippets.
. "$TESTDIR/lib/fake_store.sh"
TMP_FS="$(mktemp -d "$TMP/fs.XXXXXX")"
python3 - "$TMP_FS/db.json" <<'PYEOF'
import json, sys
def issue(n, state, reason, labels, ms=None, comments=()):
    return {"number": n, "title": "t", "body": "body %d" % n, "labels": labels, "milestone": ms,
            "state": state, "state_reason": reason, "closed_at": None, "assignees": ["a"],
            "comments": [{"id": k, "body": b} for k, b in enumerate(comments)]}
json.dump({"issues": [
    issue(1, "open", None, ["b", "a"], ["M01 — Alpha", 3], ["<!-- rota:claim x -->\nmore", "second"]),
    issue(2, "closed", "not planned", []),
    issue(3, "closed", "NOT_PLANNED", []),
    issue(4, "closed", "completed", []),
    issue(5, "closed", None, ["not-planned"]),
    issue(6, "closed", None, []),
]}, open(sys.argv[1], "w"))
PYEOF
DB="$TMP_FS/db.json"
r() { fake_issue "$DB" "$1" "$2"; }
[ "$(r 1 reason)" = "" ] || fail "an open issue has no reason: [$(r 1 reason)]"
for n in 2 3 5; do
  [ "$(r $n reason)" = "not_planned" ] || fail "issue $n: not planned must read not_planned, got [$(r $n reason)]"
done
for n in 4 6; do
  [ "$(r $n reason)" = "completed" ] || fail "issue $n: must read completed, got [$(r $n reason)]"
done
pass "state_reason has one spelling, whatever the store or the provider wrote"
[ "$(r 1 state)" = open ] && [ "$(r 1 labels)" = "a,b" ] && [ "$(r 1 body)" = "body 1" ] \
  || fail "state, labels or body misread"
[ "$(r 1 milestone)" = "M01 — Alpha" ] && [ -z "$(r 2 milestone)" ] || fail "milestone misread"
[ "$(r 1 assignees)" = 1 ] || fail "assignees misread"
[ "$(r 1 markers)" = "<!-- rota:claim x -->|second" ] || fail "markers misread: [$(r 1 markers)]"
[ "$(r 1 comments)" = "$(printf '<!-- rota:claim x -->\nmore\n=====\nsecond')" ] || fail "comments misread"
pass "fake_issue reads state, labels, body, milestone, assignees, comments and markers"
rm -rf "$TMP_FS"
