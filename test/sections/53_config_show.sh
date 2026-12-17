echo "T118: config show reports value + source layer from one defaults table"

CS="$(mktemp -d)"
mkdir -p "$CS/.rota"
printf '{"round":{"dispatch":"tmux"},"autonomy":{"level":"auto"}}\n' > "$CS/.rota/config.json"
printf '{"autonomy":{"level":"off"}}\n' > "$CS/.rota/config.local.json"

# show [<key>…]: run in the fixture project and print the envelope.
show() { ( cd "$CS" && hvj config show "$@" ); }

OUT=$(show round.dispatch) || vfail
[ "$(echo "$OUT" | jget 'data.entries[0].value')" = "tmux" ] \
  || fail "T118: project value not reported: $OUT"
[ "$(echo "$OUT" | jget 'data.entries[0].source')" = "project" ] \
  || fail "T118: project value not reported as source project: $OUT"
OUT=$(show autonomy.level) || vfail
[ "$(echo "$OUT" | jget 'data.entries[0].value')" = "off" ] \
  || fail "T118: config.local.json should win: $OUT"
[ "$(echo "$OUT" | jget 'data.entries[0].source')" = "local" ] \
  || fail "T118: config.local.json should report source local: $OUT"
OUT=$(show qa.gate) || vfail
[ "$(echo "$OUT" | jget 'data.entries[0].value')" = "advisory" ] \
  || fail "T118: unset key should report the default: $OUT"
[ "$(echo "$OUT" | jget 'data.entries[0].source')" = "default" ] \
  || fail "T118: unset key should report source default: $OUT"
OUT=$(show round.accounts) || vfail
[ "$(echo "$OUT" | jget 'data.entries[0].value')" = "[]" ] \
  || fail "T118: array default not returned as a JSON array: $OUT"
[ "$(echo "$OUT" | jget 'data.entries[0].source')" = "default" ] \
  || fail "T118: array default should report source default: $OUT"
[ "$(echo "$OUT" | jget 'data.entries[0].key')" = "round.accounts" ] \
  || fail "T118: entry should name its key: $OUT"
pass "T118: config show resolves local > project > default"

# Schema check derives from the same table: dropping one required key names it.
printf '{}\n' > "$CS/.rota/config.json"
RC=0; V=$( cd "$CS" && hvj config check 2>/dev/null ) || RC=$?
[ "$RC" = "1" ] || fail "T118: config check on an empty config should exit 1, got $RC"
[ "$(echo "$V" | jget data.status)" = "stale" ] \
  || fail "T118: config check on an empty config should be stale: $V"
echo "$V" | python3 -c '
import json, sys
missing = json.load(sys.stdin)["data"]["missing"]
for want in ("learn.promoteThreshold", "docs.path"):
    assert want in missing, (want, missing)
assert "round.dispatch" not in missing, ("machine key required", missing)
for k in missing:
    assert not k.startswith("release."), ("non-required key leaked", k)
' || fail "T118: config check missing list should name required table keys, got: $V"
pass "T118: config check names the required keys of the same table"

# `config edit` and the config screen are gone: `edit` is an unknown command (exit 2), and
# plain `config show` carries no ANSI.
printf '{}\n' > "$CS/.rota/config.json"
RC=0; ERR=$( cd "$CS" && "$ROTA_BIN" config edit 2>&1 ) || RC=$?
[ "$RC" = "2" ] || fail "config edit should exit 2, got $RC: $ERR"
case "$ERR" in *"unknown command"*) ;; *) fail "config edit should be an unknown command: $ERR" ;; esac
RC=0; ERR=$( cd "$CS" && "$ROTA_BIN" --json config edit 2>&1 ) || RC=$?
[ "$RC" = "2" ] || fail "config edit --json should exit 2, got $RC: $ERR"
case "$( cd "$CS" && "$ROTA_BIN" config show )" in *"$(printf '\033')"*) fail "plain config show carries an ESC byte" ;; esac
[ "$(cat "$CS/.rota/config.json")" = "{}" ] || fail "a refused config edit wrote config.json"
pass "config edit is an unknown command (exit 2) and writes nothing; plain show carries no ANSI"

# Tier rows carry the effective model and its source (profile, explicit, default, harness default).
printf '{"round":{"profile":"budget","tiers":{"claude":{"heavy":"fable"}}}}\n' > "$CS/.rota/config.json"
rm -f "$CS/.rota/config.local.json"
OUT=$(show round.tiers.claude.light) || vfail
[ "$(echo "$OUT" | jget 'data.entries[0].effective')" = "haiku" ] && [ "$(echo "$OUT" | jget 'data.entries[0].effectiveSource')" = "profile" ] \
  || fail "T118: budget light should be haiku from the profile: $OUT"
OUT=$(show round.tiers.claude.heavy) || vfail
[ "$(echo "$OUT" | jget 'data.entries[0].effective')" = "fable" ] && [ "$(echo "$OUT" | jget 'data.entries[0].effectiveSource')" = "explicit" ] \
  || fail "T118: an explicit heavy should beat the profile: $OUT"
OUT=$(show round.tiers.opencode.light) || vfail
[ "$(echo "$OUT" | jget 'data.entries[0].effective')" = "opencode/claude-haiku-5-5" ] && [ "$(echo "$OUT" | jget 'data.entries[0].effectiveSource')" = "default" ] \
  || fail "T118: an unset opencode tier should report its shipped default: $OUT"
case "$( cd "$CS" && "$ROTA_BIN" config show round.tiers.claude.standard )" in *"effective haiku (profile)"*) ;; *) fail "T118: text line lacks the effective model" ;; esac
pass "T118: config show reports each tier's effective model and source"

rm -rf "$CS"
