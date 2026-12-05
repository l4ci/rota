echo "fast.sh: maps changed files to checks (#381)"

fast_plan() { FAST_DRY_RUN=1 bash "$TESTDIR/fast.sh" "$@"; }
GOLD="internal/cli/testdata/golden/TestGlossaryWriteMatchGolden__alias_collision_refuses.json"

# A map trigger and its changed section must queue that section only once,
# regardless of which changed file is processed first (#4844).
for first in test/gofmt.sh test/sections/120_fast_mapping.sh; do
  if [ "$first" = test/gofmt.sh ]; then
    second=test/sections/120_fast_mapping.sh
  else
    second=test/gofmt.sh
  fi
  OUT=$(fast_plan "$first" "$second")
  [ "$(grep -cx 'plan: section test/sections/120_fast_mapping.sh' <<<"$OUT")" = 1 ] || fail "a mapped and changed section must be listed once ($first first): $OUT"
done

# Every fast section mapping row must point at an existing section and be
# exercised here. The table output is a test seam from fast.sh itself.
MAP=$(FAST_PRINT_SECTION_MAP=1 bash "$TESTDIR/fast.sh")
[ -n "$MAP" ] || fail "fast.sh should expose its section mapping table"
while IFS='|' read -r pattern section; do
  [ -n "$pattern" ] && [ -n "$section" ] || fail "invalid section mapping row: $pattern|$section"
  [ -f "$TESTDIR/sections/$section" ] || fail "mapped section does not exist: $section"
  MATCHES=$(compgen -G "$REPO/$pattern" || true)
  [ -n "$MATCHES" ] || fail "mapping pattern has no fixture path: $pattern"
  fixture="${MATCHES%%$'\n'*}"
  fixture="${fixture#"$REPO/"}"
  OUT=$(fast_plan "$fixture")
  grep -qx "plan: section test/sections/$section" <<<"$OUT" || fail "$pattern should select section $section using $fixture: $OUT"
done <<<"$MAP"

OUT=$(fast_plan internal/knowledge/instructions.go)
[ "$(head -1 <<<"$OUT")" = "plan: go ./internal/knowledge" ] || fail "a .go file should select its package first: $OUT"

OUT=$(fast_plan internal/knowledge/instructions_test.go)
[ "$OUT" = $'plan: go ./internal/knowledge\nplan: tree-scans' ] || fail "a _test.go file should select its package and tree scans: $OUT"

OUT=$(fast_plan "$GOLD")
[ "$OUT" = $'plan: go ./internal/cli\nplan: tree-scans' ] || fail "testdata should select its owning package and tree scans: $OUT"

OUT=$(fast_plan internal/knowledge/skills_block.md)
grep -qx "plan: go ./internal/knowledge" <<<"$OUT" || fail "a go:embed asset should select its package: $OUT"

OUT=$(fast_plan test/lib/project-tmp.sh test/fakes/fake_forge.py)
[ "$OUT" = $'plan: infra\nplan: tree-scans' ] || fail "test infra should select the infra check and tree scans: $OUT"

LINT="plan: section test/sections/71_no_pipe_grep_q.sh"
OUT=$(fast_plan test/sections/120_fast_mapping.sh)
grep -qx "$LINT" <<<"$OUT" || fail "a changed section should add the piped-grep lint: $OUT"
OUT=$(fast_plan test/runner.sh)
grep -qx "plan: infra" <<<"$OUT" || fail "runner.sh should still select infra: $OUT"
grep -qx "$LINT" <<<"$OUT" || fail "runner.sh should add the piped-grep lint: $OUT"
OUT=$(fast_plan test/lib.sh)
grep -qx "$LINT" <<<"$OUT" || fail "lib.sh should add the piped-grep lint: $OUT"
OUT=$(fast_plan test/sections/71_no_pipe_grep_q.sh)
[ "$(grep -cx "$LINT" <<<"$OUT")" = 1 ] || fail "section 71 changed itself must be listed once: $OUT"
OUT=$(fast_plan test/lib/project-tmp.sh docs/foo.md)
if grep -q "section" <<<"$OUT"; then fail "a file outside the lint paths must not add section 71: $OUT"; fi

OUT=$(fast_plan internal/no_such_pkg_dir/gone.go)
grep -qx "plan: go-all" <<<"$OUT" || fail "a .go file whose directory is gone should run everything: $OUT"

OUT=$(fast_plan notes/unmapped.txt)
[ "$OUT" = "plan: tree-scans" ] || fail "an unmapped file should still select tree scans: $OUT"
OUT=$(fast_plan)
[ "$OUT" = "plan: tree-scans" ] || fail "an empty change should still select tree scans: $OUT"
OUT=$(fast_plan docs/README.md)
grep -qx "plan: tree-scans" <<<"$OUT" || fail "a docs change should select tree scans: $OUT"
# #1303: shared packages pull in their dependents; config, doctor and host map to checks.
OUT=$(fast_plan internal/fsio/fsio.go)
for dep in ./internal/fsio ./internal/section ./internal/cli ./cmd/rota; do
  grep -qx "plan: go $dep" <<<"$OUT" || fail "an internal/fsio change should run $dep: $OUT"
done
OUT=$(fast_plan internal/section/section.go)
grep -qx "plan: go ./internal/acceptance" <<<"$OUT" || fail "an internal/section change should run its dependents: $OUT"

# Shared test helpers must select the real repository callers from the report.
OUT=$(fast_plan internal/gittest/gittest.go)
for dep in ./internal/worker ./internal/cli ./cmd/rota; do
  grep -qx "plan: go $dep" <<<"$OUT" || fail "a gittest change should select test consumer $dep: $OUT"
done
OUT=$(fast_plan internal/testiso/tripwire.go)
for dep in ./internal/host ./internal/worker ./internal/cli ./cmd/rota; do
  grep -qx "plan: go $dep" <<<"$OUT" || fail "a testiso change should select test consumer $dep: $OUT"
done

OUT=$(fast_plan internal/config/keys.go)
grep -qx "plan: frozen-config" <<<"$OUT" || fail "a config change should run TestFrozenConfig: $OUT"
OUT=$(fast_plan internal/knowledge/instructions.go)
if grep -q "frozen-config" <<<"$OUT"; then fail "a non-config change must not run TestFrozenConfig: $OUT"; fi

OUT=$(fast_plan internal/doctor/doctor.go)
grep -qx "plan: section test/sections/83_doctor.sh" <<<"$OUT" || fail "a doctor change should run section 83: $OUT"
OUT=$(fast_plan internal/host/herdr.go)
grep -qx "plan: section test/sections/51_herdr_dispatch.sh" <<<"$OUT" || fail "a host change should run section 51: $OUT"
OUT=$(fast_plan internal/worker/dispatch.go)
grep -qx "plan: section test/sections/51_herdr_dispatch.sh" <<<"$OUT" || fail "worker/dispatch.go should run section 51: $OUT"
OUT=$(fast_plan internal/worker/other.go)
if grep -q "section" <<<"$OUT"; then fail "other worker files must not run section 51: $OUT"; fi
pass "fast.sh adds dependents of shared packages, the frozen config test and doctor/host smoke sections"

pass "fast.sh selects package, testdata, embed and infra checks; tree scans always run"

# #2628: use a real graph to cover internal/external tests and their transitive
# imports. A production importer of a test-only consumer must stay unselected.
FAST_GRAPH=$(mktemp -d)
mkdir -p "$FAST_GRAPH/test"
cp "$TESTDIR/fast.sh" "$FAST_GRAPH/test/fast.sh"
printf 'module example.com/fast\n\ngo 1.22\n' > "$FAST_GRAPH/go.mod"
for pkg in leaf bridge directinternal directexternal transinternal transexternal production unrelated testclient; do
  mkdir -p "$FAST_GRAPH/$pkg"
  printf 'package %s\n' "$pkg" > "$FAST_GRAPH/$pkg/$pkg.go"
done
cat > "$FAST_GRAPH/bridge/bridge.go" <<'EOF'
package bridge
import _ "example.com/fast/leaf"
EOF
cat > "$FAST_GRAPH/production/production.go" <<'EOF'
package production
import _ "example.com/fast/bridge"
EOF
cat > "$FAST_GRAPH/testclient/testclient.go" <<'EOF'
package testclient
import _ "example.com/fast/directinternal"
EOF
for pkg in directinternal directexternal transinternal transexternal; do
  case "$pkg" in *external) test_pkg="${pkg}_test" ;; *) test_pkg="$pkg" ;; esac
  case "$pkg" in direct*) helper=leaf ;; *) helper=bridge ;; esac
  printf 'package %s\nimport _ "example.com/fast/%s"\n' "$test_pkg" "$helper" > "$FAST_GRAPH/$pkg/${pkg}_test.go"
done
printf 'package leaf\n' > "$FAST_GRAPH/leaf/leaf_test.go"

OUT=$(GOWORK=off FAST_DRY_RUN=1 bash "$FAST_GRAPH/test/fast.sh" leaf/leaf.go)
[ "${OUT%%$'\n'*}" = "plan: go ./leaf" ] || fail "a source change should select its package first: $OUT"
EXPECTED=$(cat <<'EOF'
plan: go ./bridge
plan: go ./directexternal
plan: go ./directinternal
plan: go ./leaf
plan: go ./production
plan: go ./transexternal
plan: go ./transinternal
plan: tree-scans
EOF
)
[ "$(sort <<<"$OUT")" = "$EXPECTED" ] || fail "a helper change should select exactly its production and test consumers: $OUT"

OUT=$(GOWORK=off FAST_DRY_RUN=1 bash "$FAST_GRAPH/test/fast.sh" leaf/leaf_test.go)
[ "$OUT" = $'plan: go ./leaf\nplan: tree-scans' ] || fail "a test-file-only change should select its package and tree scans: $OUT"
rm -rf "$FAST_GRAPH"
pass "fast.sh selects exact runnable owners of direct/transitive test imports without propagating test-only edges"

# #672: the gofmt check CI runs fails the gate and the fast tier on an unformatted file.
GF=$(mktemp -d)/bad.go
printf 'package x\nfunc  f( ) {}\n' > "$GF"
if bash "$TESTDIR/gofmt.sh" "$GF" >/dev/null 2>&1; then fail "gofmt.sh must exit 1 on an unformatted file"; fi
printf 'package x\n\nfunc f() {}\n' > "$GF"
bash "$TESTDIR/gofmt.sh" "$GF" || fail "gofmt.sh must pass a formatted file"
rm -rf "$(dirname "$GF")"
pass "gofmt.sh fails an unformatted Go file and passes a formatted one"
