echo "projects remove drops one entry; plain and --json output carry no ANSI (#543)"

GP="$(mktemp -d "$TMP/prm.XXXXXX")"
OLD_XDG=$XDG_CONFIG_HOME
OLD_XDG_STATE=$XDG_STATE_HOME
export XDG_CONFIG_HOME="$GP/xdg"
# The registry lives in the state dir: isolate it too, or entries other
# sections registered earlier in a serial run inflate the count.
export XDG_STATE_HOME="$GP/xdgstate"
mkdir -p "$GP/alpha" "$GP/beta"
gpv() { ( cd "$1" && shift && "$ROTA_BIN" --json "$@" 2>/dev/null ); }
gpv "$GP/alpha" init --no-blocks >/dev/null || fail "init alpha failed"
gpv "$GP/beta" init --no-blocks >/dev/null || fail "init beta failed"

# Legacy temp entries remain visible until an explicit cleanup/remove.
mkdir -p "$XDG_STATE_HOME/rota"
python3 - "$XDG_STATE_HOME/rota/projects.json" "$GP" <<'PYREG'
import json, os, sys
with open(sys.argv[1], 'w') as f:
    json.dump({'projects': [{'path': os.path.realpath(os.path.join(sys.argv[2], n)), 'name': n,
                             'lastSeen': '2026-01-01T00:00:00Z'} for n in ('alpha', 'beta')]}, f)
PYREG

OUT=$(gpv "$GP" projects remove "$GP/alpha") || fail "projects remove failed: $OUT"
[ "$(echo "$OUT" | jget data.changed)" = "true" ] || fail "remove should change: $OUT"
[ "$(echo "$OUT" | jget 'data.removed[0].name')" = "alpha" ] || fail "remove should name the entry: $OUT"
[ -d "$GP/alpha/.rota" ] || fail "remove must leave the directory alone"
OUT=$(gpv "$GP" projects) || fail "projects failed: $OUT"
[ "$(echo "$OUT" | jget 'data.projects' | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))')" = "1" ] || fail "one entry should remain: $OUT"

OUT=$(gpv "$GP" projects remove "$GP/alpha") || fail "second remove should be a noop, not a failure: $OUT"
[ "$(echo "$OUT" | jget data.changed)" = "false" ] || fail "second remove should not change: $OUT"
case "$(cd "$GP" && "$ROTA_BIN" projects remove "$GP/alpha" 2>/dev/null)" in "noop: not registered: "*) ;; *) fail "text mode should say noop" ;; esac

rc=0; ( cd "$GP" && "$ROTA_BIN" projects remove >/dev/null 2>&1 ) || rc=$?
[ "$rc" = 2 ] || fail "remove without a directory should exit 2, got $rc"

# Output never depends on the terminal: plain and --json carry no ESC byte.
ESC=$(printf '\033')
case "$( "$ROTA_BIN" version )" in *"$ESC"*) fail "plain version output carries an ESC byte" ;; esac
case "$( "$ROTA_BIN" --json version )" in *"$ESC"*) fail "version --json output carries an ESC byte" ;; esac
export XDG_CONFIG_HOME="$OLD_XDG"
export XDG_STATE_HOME="$OLD_XDG_STATE"
pass "projects remove drops one entry and noops on an unknown one; plain and --json output carry no ANSI"
