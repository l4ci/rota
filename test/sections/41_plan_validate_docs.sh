echo "## plan validate-docs (F76 — doc-by-path mismatch check)"

PVD_TMP="$(mktemp -d)"
(
  cd "$PVD_TMP"
  mkdir -p .rota/plans
  echo '{"active":[]}' > .rota/status.json
  echo '{"docs":{"path":"docs"}}' > .rota/config.json

  # 1. Single-repo: doc home missing → warns, exit 0
  write_plan . M01-B07 <<'PLAN'
## Tasks

- **T1** — drop doc
  - Files: src/x.ts, docs/api/auth.md
  - Verify: build
PLAN
  OUT=$(hvj plan validate-docs M01-B07) || { fail "exit non-zero"; }
  [ "$(jget data.valid <<<"$OUT")" = "false" ] || { fail "expected valid false: $OUT"; }
  [ "$(jget 'data.mismatches[0].path' <<<"$OUT")" = "docs/api/auth.md" ] || { fail "missing doc path in mismatches: $OUT"; }
  FIELD=$(jget 'data.mismatches[0].issue' <<<"$OUT")
  grep -q "expected doc home" <<<"$FIELD" || { fail "missing 'expected doc home' phrase: $OUT"; }
  # Non-doc paths are silent.
  [ "$(jget data.mismatches <<<"$OUT" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))')" = "1" ] || { fail "non-doc path leaked into mismatches: $OUT"; }
  pass "T1: single-repo plan with missing doc home → warning"

  # 2. Single-repo: doc home exists → silent exit 0
  mkdir -p docs/api
  OUT=$(hvj plan validate-docs M01-B07) || { fail "exit non-zero with docs/ present"; }
  [ "$(jget data.valid <<<"$OUT")" = "true" ] || { fail "expected valid true, got: $OUT"; }
  [ "$(jget data.mismatches <<<"$OUT")" = "[]" ] || { fail "expected no mismatches, got: $OUT"; }
  pass "T2: single-repo plan with existing doc home → silent"

  # 3. Indented Files: bullet form is parsed
  rm -rf "$PVD_TMP/docs"
  write_plan . M01-B08 <<'PLAN'
## Tasks

- **T1** — indented form
  - Files:
    - src/web/index.ts
    - docs/howto/run.md
  - Verify: open
PLAN
  OUT=$(hvj plan validate-docs M01-B08) || { fail "exit non-zero on indented form"; }
  [ "$(jget 'data.mismatches[0].path' <<<"$OUT")" = "docs/howto/run.md" ] || { fail "indented Files: bullet not parsed: $OUT"; }
  pass "T3: indented 'Files:' bullet form is parsed"

  # 4. Stub placeholder is ignored (no false positive)
  write_plan . M01-B09 <<'PLAN'
## Tasks

- **T1** — unfilled stub
  - Files: _(paths the orchestrator will touch or create)_
  - Verify: _(command or manual check that proves T1 done)_
PLAN
  OUT=$(hvj plan validate-docs M01-B09) || { fail "exit non-zero on stub plan"; }
  [ "$(jget data.valid <<<"$OUT")" = "true" ] || { fail "stub placeholder triggered a false positive: $OUT"; }
  pass "T4: stub '_(...)_' Files: placeholder ignored"

  # 5. Missing plan → exit 3 (resolution); a malformed key → exit 2
  rc=0; hvj plan validate-docs M09-B99 >/dev/null 2>&1 || rc=$?
  [ "$rc" = "3" ] || { fail "missing plan should exit 3, got $rc"; }
  rc=0; hvj plan validate-docs NOPE-X >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "malformed key should exit 2, got $rc"; }
  pass "T5: missing plan exits 3, malformed key exits 2"
)
rm -rf "$PVD_TMP"
pass "## plan validate-docs single-repo cases"

# Umbrella mode: sibling <repo>-docs suggestion
PVDU_TMP="$(mktemp -d)"
(
  cd "$PVDU_TMP"
  mkdir -p .rota/plans
  echo '{"active":[]}' > .rota/status.json
  echo '{"docs":{"path":"docs"}}' > .rota/config.json
  cat > .rota/repos.json <<EOF
{"repos":[{"name":"runlog","path":"runlog"},{"name":"runlog-docs","path":"runlog-docs"}]}
EOF
  umbrella_fixture . runlog runlog-docs

  # Plan tagged with sub-repo that has no docs/, sibling -docs is registered
  write_plan . M01-B07 'runlog' <<'PLAN'
## Tasks

- **T1** — cross-repo doc
  - Files: docs/NN-architecture.md, src/api.ts
  - Verify: tests
PLAN
  OUT=$(hvj plan validate-docs M01-B07) || { fail "exit non-zero"; }
  [ "$(jget 'data.mismatches[0].targetRepo' <<<"$OUT")" = "runlog" ] || { fail "missing targetRepo runlog: $OUT"; }
  FIELD=$(jget 'data.mismatches[0].suggestion' <<<"$OUT")
  grep -q "sibling sub-repo 'runlog-docs'" <<<"$FIELD" || {
    fail "missing sibling -docs suggestion: $OUT"
  }
  pass "U1: umbrella sub-repo missing docs/ → suggests sibling <repo>-docs"

  # Umbrella-relative form (path begins with sub-repo name) is normalized.
  write_plan . M01-B08 'runlog' <<'PLAN'
## Tasks

- **T1** — umbrella-relative path form
  - Files: runlog/docs/NN-compliance.md
  - Verify: tests
PLAN
  OUT=$(hvj plan validate-docs M01-B08) || vfail
  [ "$(jget 'data.mismatches[0].path' <<<"$OUT")" = "runlog/docs/NN-compliance.md" ] || {
    fail "umbrella-relative path not recognized: $OUT"
  }
  FIELD=$(jget 'data.mismatches[0].suggestion' <<<"$OUT")
  grep -q "sibling sub-repo 'runlog-docs'" <<<"$FIELD" || {
    fail "sibling suggestion missing on umbrella-relative form"
  }
  pass "U2: umbrella-relative path '<repo>/docs/x.md' is normalized and flagged"

  # Multi-repo plan: validates against each named repo
  mkdir -p runlog-docs/docs
  write_plan . M01-F09 'runlog, runlog-docs' <<'PLAN'
## Tasks

- **T1** — multi-repo touch
  - Files: docs/x.md
  - Verify: build
PLAN
  OUT=$(hvj plan validate-docs M01-F09) || vfail
  [ "$(jget 'data.mismatches[0].targetRepo' <<<"$OUT")" = "runlog" ] || {
    fail "should warn runlog (no docs/): $OUT"
  }
  if [ -n "$(jget 'data.mismatches[1]' <<<"$OUT" 2>/dev/null)" ]; then
    fail "should NOT warn runlog-docs (has docs/): $OUT"
  fi
  pass "U3: multi-repo plan validates each repo independently"

  # Unregistered repo tag → issue-level warning
  write_plan . M01-T01 'ghost' <<'PLAN'
## Tasks

- **T1** — unregistered
  - Files: docs/x.md
  - Verify: nope
PLAN
  OUT=$(hvj plan validate-docs M01-T01) || vfail
  FIELD=$(jget 'data.mismatches[0].issue' <<<"$OUT")
  grep -q "sub-repo 'ghost' is not registered" <<<"$FIELD" || {
    fail "unregistered repo should be flagged: $OUT"
  }
  pass "U4: plan tagged with unregistered sub-repo is flagged"
)
rm -rf "$PVDU_TMP"
pass "## plan validate-docs umbrella cases"
