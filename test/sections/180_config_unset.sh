echo "T180: config unset removes a key in each scope and show reads the default again"

CU="$(mktemp -d)"
mkdir -p "$CU/.rota" "$CU/gcfg"
printf '{}\n' > "$CU/.rota/config.json"
export ROTA_CONFIG_DIR="$CU/gcfg"

# cu <args>: run rota in the fixture project and print the envelope.
cu() { ( cd "$CU" && hvj "$@" ); }
# cushow: value and source of qa.gate, joined by a space.
cushow() {
  local o; o=$(cu config show qa.gate)
  echo "$(echo "$o" | jget 'data.entries[0].value') $(echo "$o" | jget 'data.entries[0].source')"
}

for scope in project local global; do
  case "$scope" in
    project) flag=--project ;;
    local) flag=--local ;;
    global) flag=--global ;;
  esac
  cu config set $flag qa.gate blocking >/dev/null || fail "T180: set $flag failed"
  [ "$(cushow)" = "blocking $scope" ] || fail "T180: $scope set not shown: $(cushow)"
  OUT=$(cu config unset $flag qa.gate) || fail "T180: unset $flag failed: $OUT"
  [ "$(echo "$OUT" | jget data.changed)" = "true" ] \
    || fail "T180: unset $flag should report changed: $OUT"
  [ "$(cushow)" = "advisory default" ] || fail "T180: $scope unset not back to default: $(cushow)"
  OUT=$(cu config unset $flag qa.gate) || fail "T180: repeat unset $flag failed: $OUT"
  [ "$(echo "$OUT" | jget data.changed)" = "false" ] \
    || fail "T180: repeat unset $flag should be a no-op: $OUT"
done

RC=0; cu config unset nope >/dev/null 2>&1 || RC=$?
[ "$RC" = "2" ] || fail "T180: unknown key should exit 2, got $RC"
unset ROTA_CONFIG_DIR
rm -rf "$CU"
pass "T180: config unset works in the project, local and global scopes"
