echo "config set"

CFG_TMP=$(mktemp -d)
(
  cd "$CFG_TMP"
  mkdir -p .rota

  # --- Fresh config: nested key, boolean JSON value ---
  echo '{}' > .rota/config.json
  OUT=$(hvj config set ship.review true) || { fail "simple set"; }
  [ "$(echo "$OUT" | jget data.changed)" = "true" ] || { fail "first set should report changed: $OUT"; }
  [ "$(echo "$OUT" | jget data.value)" = "true" ] || { fail "set should echo the stored value: $OUT"; }
  echo "$OUT" | jget data.previous >/dev/null && { fail "previous must be absent for an unset key: $OUT"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d == {'ship':{'review':True}}, d" || { fail "ship.review true"; }

  # --- A machine key goes to config.local.json unless --project (#1786) ---
  OUT=$(hvj config set round.slots 2) || { fail "machine key set"; }
  [ "$(echo "$OUT" | jget data.scope)" = "local" ] || { fail "a machine key should write the local layer: $OUT"; }
  python3 -c "import json; d=json.load(open('.rota/config.local.json')); assert d == {'round':{'slots':2}}, d" || { fail "round.slots in config.local.json"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert 'round' not in d, d" || { fail "a machine key reached config.json"; }
  rm .rota/config.local.json

  # --- Nested dotted path (creates intermediate dicts) ---
  hvj config set --project orchestrator.model opus >/dev/null 2>&1 || { fail "nested set"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d['orchestrator']['model']=='opus', d" || { fail "nested orchestrator.model"; }

  # --- Idempotency: set same value twice, file unchanged, changed false ---
  before=$(cat .rota/config.json)
  OUT=$(hvj config set --project orchestrator.model opus 2>/dev/null) || { fail "re-set"; }
  after=$(cat .rota/config.json)
  [ "$before" = "$after" ] || { fail "idempotent re-set changed file"; }
  [ "$(echo "$OUT" | jget data.changed)" = "false" ] || { fail "idempotent re-set should report changed false: $OUT"; }
  [ "$(echo "$OUT" | jget data.previous)" = "opus" ] || { fail "re-set should report previous: $OUT"; }

  # --- Preserves other keys ---
  hvj config set learn.verify true >/dev/null || { fail "add new section"; }
  python3 -c "
import json
d = json.load(open('.rota/config.json'))
assert d['ship']['review'] is True, d
assert d['orchestrator']['model'] == 'opus', d
assert d['learn']['verify'] is True, d
" || { fail "preservation"; }

  # --- JSON value types: number, false, array, string ---
  hvj config set --project round.slots 42 >/dev/null 2>&1 || { fail "number"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d['round']['slots'] == 42 and isinstance(d['round']['slots'], int)" || { fail "int parsing"; }

  OUT=$(hvj config set ship.review false) || { fail "false"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d['ship']['review'] is False" || { fail "false parsing"; }
  [ "$(echo "$OUT" | jget data.previous)" = "true" ] || { fail "false should report previous true: $OUT"; }

  hvj config set --project round.accounts '["a","b"]' >/dev/null 2>&1 || { fail "array"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d['round']['accounts'] == ['a','b'], d" || { fail "array parsing"; }

  # --- Bare identifier falls back to string ---
  hvj config set autonomy.level auto >/dev/null || { fail "string fallback"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d['autonomy']['level'] == 'auto'" || { fail "string-auto"; }

  # --- A string that looks like JSON needs shell quoting to stay a string ---
  hvj config set --project round.commands.claude '"true"' >/dev/null 2>&1 || { fail "quoted string"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d['round']['commands']['claude'] == 'true', d" || { fail "quoted string value"; }

  # --- Empty string is a valid value ---
  hvj config set --project round.commands.claude '' >/dev/null 2>&1 || { fail "empty value"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d['round']['commands']['claude'] == '', d" || { fail "empty value stored"; }

  # --- Bad inputs exit 2 and leave the file alone ---
  before=$(cat .rota/config.json)
  rc=0; "$ROTA_BIN" config set >/dev/null 2>&1 || rc=$?
  [ "$rc" = 2 ] || { fail "missing args should exit 2, got $rc"; }
  rc=0; "$ROTA_BIN" config set ship.review >/dev/null 2>&1 || rc=$?
  [ "$rc" = 2 ] || { fail "missing value should exit 2, got $rc"; }
  rc=0; "$ROTA_BIN" config set "" "x" >/dev/null 2>&1 || rc=$?
  [ "$rc" = 2 ] || { fail "empty key should exit 2, got $rc"; }
  rc=0; "$ROTA_BIN" config set ".foo" "x" >/dev/null 2>&1 || rc=$?
  [ "$rc" = 2 ] || { fail "leading dot should exit 2, got $rc"; }
  rc=0; "$ROTA_BIN" config set "foo." "x" >/dev/null 2>&1 || rc=$?
  [ "$rc" = 2 ] || { fail "trailing dot should exit 2, got $rc"; }
  # A key outside the schema is rejected (maintainer decision; old accepted any key).
  rc=0; "$ROTA_BIN" config set version 17 >/dev/null 2>&1 || rc=$?
  [ "$rc" = 2 ] || { fail "key outside the schema should exit 2, got $rc"; }
  rc=0; "$ROTA_BIN" config set no.such.key 1 >/dev/null 2>&1 || rc=$?
  [ "$rc" = 2 ] || { fail "unknown dotted key should exit 2, got $rc"; }
  [ "$before" = "$(cat .rota/config.json)" ] || { fail "rejected sets changed the file"; }

  # --- Missing config.json: verb creates it ---
  rm -f .rota/config.json
  hvj config set autonomy.level auto >/dev/null || { fail "missing file"; }
  python3 -c "import json; d=json.load(open('.rota/config.json')); assert d == {'autonomy':{'level':'auto'},'rota':{'version':'0.21.0'}}" || { fail "missing file content (an autonomy.level set also stamps rota.version, #1488)"; }

  # --- A config that is not a JSON object is refused (5), file untouched ---
  echo '[1]' > .rota/config.json
  rc=0; "$ROTA_BIN" config set autonomy.level auto >/dev/null 2>&1 || rc=$?
  [ "$rc" = 5 ] || { fail "non-object config should exit 5, got $rc"; }
  [ "$(cat .rota/config.json)" = "[1]" ] || { fail "non-object config was rewritten"; }
) || fail "config set assertions"
rm -rf "$CFG_TMP"
pass "config set nested / idempotent / typed values / preservation / errors / autocreate"

echo "F78: config check reports the new keys stale on an older config"
CFG_F78="$(mktemp -d)"
mkdir -p "$CFG_F78/.rota"
python3 - "$CFG_F78/.rota/config.json" <<'PYEOF'
import json, sys
# A pre-F78 config: complete for its era, missing the test.* keys rota init now writes.
# The round.* keys it lacks are machine keys, never required (#1786).
json.dump({
    "orchestrator": {"model": "opus"},
    "work": {"isolation": "branch", "mergeStrategy": "direct"},
    "refactor": {"confirmBeforeExecute": True, "verifyCommands": []},
    "learn": {"verify": True, "promoteThreshold": 3},
    "ship": {"review": True, "secondOpinion": False, "qa": False},
    "qa": {"gate": "advisory", "afterWork": False},
    "autonomy": {"level": "off"},
    "docs": {"path": "docs", "autoCreate": False, "afterWork": False},
    "git": {"baseBranch": ""},
    "umbrella": {"enabled": False},
    "issues": {"providers": {"github": True, "gitlab": True}},
    "rota": {"version": "4.5.0"},
}, open(sys.argv[1], "w"))
PYEOF
rc=0; VERDICT=$( cd "$CFG_F78" && hvj config check 2>/dev/null ) || rc=$?
[ "$rc" = 1 ] || fail "F78: config check on a pre-F78 config should exit 1, got $rc"
[ "$(echo "$VERDICT" | jget data.status)" = "stale" ] \
  || fail "F78: expected stale on a pre-F78 config, got '$VERDICT'"
echo "$VERDICT" | python3 -c '
import json, sys
missing = json.load(sys.stdin)["data"]["missing"]
for want in ("test.fast", "test.full"):
    assert want in missing, (want, missing)
assert "round.dispatch" not in missing, missing
' || fail "F78: stale verdict omits test.fast or test.full, or names a machine key: '$VERDICT'"
# A fully populated config is up to date and exits 0.
python3 - "$CFG_F78/.rota/config.json" <<'PYEOF'
import json, sys
p = sys.argv[1]
cfg = json.load(open(p))
cfg.setdefault("round", {}).update({"dispatch": "subagent", "slots": 3,
                                   "accounts": []})
cfg["ship"]["uat"] = False
cfg["test"] = {"fast": [], "full": [], "e2e": []}
json.dump(cfg, open(p, "w"))
PYEOF
rc=0; VERDICT=$( cd "$CFG_F78" && hvj config check 2>/dev/null ) || rc=$?
[ "$rc" = 0 ] || fail "F78: config check on a complete config should exit 0, got $rc: $VERDICT"
[ "$(echo "$VERDICT" | jget data.upToDate)" = "true" ] || fail "F78: expected upToDate: $VERDICT"
# No config.json at all is fresh, and a broken one is corrupt; both exit 1.
rm "$CFG_F78/.rota/config.json"
rc=0; VERDICT=$( cd "$CFG_F78" && hvj config check 2>/dev/null ) || rc=$?
[ "$rc" = 1 ] && [ "$(echo "$VERDICT" | jget data.status)" = "fresh" ] \
  || fail "F78: a missing config should be fresh (exit 1), got $rc: $VERDICT"
echo '{not json' > "$CFG_F78/.rota/config.json"
rc=0; VERDICT=$( cd "$CFG_F78" && hvj config check 2>/dev/null ) || rc=$?
[ "$rc" = 1 ] && [ "$(echo "$VERDICT" | jget data.status)" = "corrupt" ] \
  || fail "F78: an unparseable config should be corrupt (exit 1), got $rc: $VERDICT"
rm -rf "$CFG_F78"
pass 'F78: pre-F78 configs report stale so `rota init` backfills the new keys'
