echo "Section 182: split a partial-slice plan task and assign its child beside the parent (#5371)"
# From section-template.sh; gh and tmux are fixture processes only.
TMP_PS="$(mktemp -d)"
PSPROJ="$TMP_PS/proj"
mkdir -p "$PSPROJ/.rota" "$TMP_PS/tmux"
git init -q --bare "$TMP_PS/origin.git"
(
  cd "$PSPROJ" && git init -q -b main && git config user.email t@t && git config user.name t \
    && echo seed > seed.txt && git add seed.txt && git commit -q -m seed \
    && git remote add origin "$TMP_PS/origin.git" && git push -q origin main
) || fail "plan split fixture repo setup"
printf 'stub worker contract\n' > "$TMP_PS/contract.md"
printf '{"issues":{"source":"github"},"round":{"dispatch":"tmux","brief":"%s","roster":["ben","dana"]}}\n' "$TMP_PS/contract.md" > "$PSPROJ/.rota/config.json"
printf 'Welcome to Claude Code\n' > "$TMP_PS/tmux/pane"
: > "$TMP_PS/tmux/log"
PSHOLD=$$
PSFAKES="$TESTDIR/fakes:$ROTA_POISON_BIN:$PATH"
psplit() { ( cd "$PSPROJ" && PATH="$PSFAKES" ROTA_ROUND_HOLDER_PID="$PSHOLD" FAKE_TMUX="$TMP_PS/tmux" FAKE_TRACKER_DB="$TMP_PS/db.json" "$ROTA_BIN" --json "$@" ); }

printf '## Acceptance\n\n- [ ] AC-1: records parse\n- [ ] AC-2: records print\n' > "$TMP_PS/body.md"
psplit item create --kind tasks --title "Export records" --body-file "$TMP_PS/body.md" >/dev/null || fail "create parent"
psplit issues label 1 --add partial-slice >/dev/null || fail "label parent"
psplit plan add 1 --title "Export plan" >/dev/null || fail "add parent plan"
cat > "$TMP_PS/plan.md" <<'PLAN'
## Tasks

- **T1** — Parse export records
  - Serves: AC-1
  - Verify: go test ./internal/export
- **T2** — Print export records
  - Serves: AC-2
  - Verify: go test ./internal/print
PLAN
psplit plan put 1 --body-file "$TMP_PS/plan.md" >/dev/null || fail "put parent plan"
psplit round start --holder-pid "$PSHOLD" --scope open --slots 2 >/dev/null || fail "start round"
psplit round assign 1 --agent ben >/dev/null || fail "assign parent"
OUT=$(psplit plan split 1 --task T1) || vfail
PSCHILD=$(jget data.id <<<"$OUT")
[ "$PSCHILD" = 2 ] || fail "one new child expected: $OUT"
OUT=$(FAKE_TRACKER_DB="$TMP_PS/db.json" "$TESTDIR/fakes/gh" issue view "$PSCHILD" --json body) || fail "read child body"
grep -q 'records parse' <<<"$OUT" || fail "child lacks task criterion: $OUT"
if grep -q 'records print' <<<"$OUT"; then fail "child includes another task's criterion: $OUT"; fi
OUT=$(psplit plan show 1) || vfail
grep -q 'do not build in this issue' <<<"$OUT" || fail "parent plan lacks delegation: $OUT"
psplit plan check 1 >/dev/null || fail "split must preserve parent plan coverage"
OUT=$(psplit round assign "$PSCHILD" --agent dana) || vfail
[ "$(jget data.agent <<<"$OUT")" = dana ] || fail "child assignment: $OUT"
python3 - "$PSPROJ/.rota/workers.json" <<'PY' || fail "parent and child must hold distinct slots"
import json, sys
slots = {s["name"]: str(s.get("task", "")).lstrip("#") for s in json.load(open(sys.argv[1]))["slots"]}
assert slots == {"ben": "1", "dana": "2"}, slots
PY
pass "child is assignable while another slot holds the parent"

OUT=$(psplit plan split 1 --task T1) || vfail
[ "$(jget data.id <<<"$OUT")" = "$PSCHILD" ] && [ "$(jget data.changed <<<"$OUT")" = false ] || fail "split retry must reuse child: $OUT"
rc=0; OUT=$(psplit item claim "$PSCHILD" --as third@87 2>&1) || rc=$?
[ "$rc" = 4 ] || fail "a third holder must still be refused: $rc $OUT"
OUT=$(FAKE_TRACKER_DB="$TMP_PS/db.json" "$TESTDIR/fakes/gh" issue view 1 --json body) || fail "read parent body"
grep -q 'Split tasks' <<<"$OUT" || fail "parent issue lacks split record: $OUT"
pass "parent records the split, retries reuse it, and claims remain one per issue"
rm -rf "$TMP_PS"
