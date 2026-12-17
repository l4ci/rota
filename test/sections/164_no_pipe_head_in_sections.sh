echo "no section reads a first line through a pipe into head under pipefail (#1242)"
# lint-trigger: test/sections/*
# The runner enforces this rule before every subset; exercise the shared check
# against fixtures so its rejection does not depend on selecting this section.
TMP_HEAD="$(mktemp -d)"
mkdir -p "$TMP_HEAD/bad" "$TMP_HEAD/good"
for head_cmd in 'head -1' 'head -n1' 'head -n 1'; do
  printf '%s\n' 'printf "%s\n" "$X" | '"$head_cmd" > "$TMP_HEAD/bad/x.sh"
  rc=0
  OUT=$(check_section_conventions "$TMP_HEAD/bad" 2>&1) || rc=$?
  [ "$rc" -ne 0 ] || fail "section conventions accepted printf piped into $head_cmd"
  case "$OUT" in *"x.sh:1:"*) ;; *) fail "pipeline diagnostic must name the source line: $OUT" ;; esac
done
printf '# %s\n' 'printf "%s\n" "$X" | '"$head_cmd" > "$TMP_HEAD/good/x.sh"
cat >> "$TMP_HEAD/good/x.sh" <<'GOOD'
FIRST=${X%%$'\n'*}
GOOD
check_section_conventions "$TMP_HEAD/good" || fail "section conventions rejected comments or first-line expansion"
rm -rf "$TMP_HEAD"
pass "section conventions reject printf piped into head -1 and accept first-line expansion"
