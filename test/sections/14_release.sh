echo "release version"
# Case 1: .claude-plugin/plugin.json (priority candidate)
DV1="$(mktemp -d)"
(
  cd "$DV1"
  mkdir -p .rota .claude-plugin
  printf '{"version":"1.0.0"}\n' > .claude-plugin/plugin.json
  OUT=$(hvj release version) || vfail
  [ "$(echo "$OUT" | jget data.version)" = "1.0.0" ] || { fail "version wrong: $OUT"; }
  [ "$(echo "$OUT" | jget data.kind)" = "plugin-json" ] || { fail "kind wrong: $OUT"; }
  [ "$(echo "$OUT" | jget data.file)" = ".claude-plugin/plugin.json" ] || { fail "file wrong: $OUT"; }
  # --level and --to compute next read-only
  OUT=$(hvj release version --level minor) || vfail
  [ "$(echo "$OUT" | jget data.next)" = "1.1.0" ] || { fail "next for --level minor wrong: $OUT"; }
  OUT=$(hvj release version --to 3.0.0) || vfail
  [ "$(echo "$OUT" | jget data.next)" = "3.0.0" ] || { fail "next for --to wrong: $OUT"; }
  grep -q '"1.0.0"' .claude-plugin/plugin.json || { fail "version --level wrote the file"; }
  rc=0; hvj release version --to 1.0.0 >/dev/null 2>&1 || rc=$?
  [ "$rc" = "1" ] || { fail "--to not greater expected exit 1, got $rc"; }
  rc=0; hvj release version --level huge >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "bad --level expected exit 2, got $rc"; }
)
pass "release version detects plugin.json and computes next read-only"

# Case 2: config override via .rota/config.json
(
  cd "$DV1"
  printf '{"release":{"versionFile":"package.json"}}\n' > .rota/config.json
  printf '{"version":"2.5.0"}\n' > package.json
  OUT=$(hvj release version) || vfail
  [ "$(echo "$OUT" | jget data.file)" = "package.json" ] || { fail "file wrong: $OUT"; }
  [ "$(echo "$OUT" | jget data.version)" = "2.5.0" ] || { fail "version wrong: $OUT"; }
)
pass "release version respects release.versionFile config override"
rm -rf "$DV1"

# Case 3: pyproject.toml
DV2="$(mktemp -d)"
(
  cd "$DV2"
  mkdir -p .rota
  printf '[project]\nversion = "0.1.2"\n' > pyproject.toml
  OUT=$(hvj release version) || vfail
  [ "$(echo "$OUT" | jget data.kind)" = "pyproject" ] || { fail "kind wrong: $OUT"; }
  [ "$(echo "$OUT" | jget data.version)" = "0.1.2" ] || { fail "version wrong: $OUT"; }
)
rm -rf "$DV2"
pass "release version detects pyproject.toml"

# Case 4: Cargo.toml
DV3="$(mktemp -d)"
(
  cd "$DV3"
  mkdir -p .rota
  printf '[package]\nversion = "3.4.5"\n' > Cargo.toml
  OUT=$(hvj release version) || vfail
  [ "$(echo "$OUT" | jget data.kind)" = "cargo" ] || { fail "kind wrong: $OUT"; }
  [ "$(echo "$OUT" | jget data.version)" = "3.4.5" ] || { fail "version wrong: $OUT"; }
)
rm -rf "$DV3"
pass "release version detects Cargo.toml"

# Case 5: plain VERSION file
DV4="$(mktemp -d)"
(
  cd "$DV4"
  mkdir -p .rota
  printf '9.9.9\n' > VERSION
  OUT=$(hvj release version) || vfail
  [ "$(echo "$OUT" | jget data.kind)" = "plain" ] || { fail "kind wrong: $OUT"; }
  [ "$(echo "$OUT" | jget data.version)" = "9.9.9" ] || { fail "version wrong: $OUT"; }
)
rm -rf "$DV4"
pass "release version detects plain VERSION file"

# Case 6: no version files -> resolution failure (exit 3)
DV5="$(mktemp -d)"
(
  cd "$DV5"
  mkdir -p .rota
  rc=0
  OUT=$(hvj release version 2>/dev/null) || rc=$?
  [ "$rc" = "3" ] || { fail "expected exit 3, got $rc"; }
  [ "$(echo "$OUT" | jget ok)" = "false" ] || { fail "expected ok:false envelope: $OUT"; }
  echo "$OUT" | jget error.message | grep "no version file detected" >/dev/null || { fail "error message missing: $OUT"; }
)
rm -rf "$DV5"
pass "release version exits 3 with no version files"

echo "release bump"
# Case 1: package.json patch bump
BV1="$(mktemp -d)"
(
  cd "$BV1"
  mkdir -p .rota
  printf '{"version":"1.0.0"}\n' > package.json
  OUT=$(hvj release bump --level patch) || vfail
  [ "$(echo "$OUT" | jget data.to)" = "1.0.1" ] || { fail "expected 1.0.1: $OUT"; }
  [ "$(echo "$OUT" | jget data.from)" = "1.0.0" ] || { fail "from wrong: $OUT"; }
  [ "$(echo "$OUT" | jget data.kind)" = "package-json" ] || { fail "kind wrong: $OUT"; }
  [ "$(echo "$OUT" | jget data.changed)" = "true" ] || { fail "changed not true: $OUT"; }
  grep -q '"version": "1.0.1"' package.json || { fail "file not updated"; }
)
pass "release bump bumps package.json patch"

# Case 2: minor and major bumps
(
  cd "$BV1"
  NEW=$(hvj release bump --level minor | jget data.to) || vfail
  [ "$NEW" = "1.1.0" ] || { fail "expected 1.1.0, got $NEW"; }
  NEW=$(hvj release bump --level major | jget data.to) || vfail
  [ "$NEW" = "2.0.0" ] || { fail "expected 2.0.0, got $NEW"; }
)
pass "release bump bumps minor and major"

# Case 3: explicit version bump; a lower version is refused (exit 4)
(
  cd "$BV1"
  NEW=$(hvj release bump --to 5.0.0 | jget data.to) || vfail
  [ "$NEW" = "5.0.0" ] || { fail "expected 5.0.0, got $NEW"; }
  rc=0
  OUT=$(hvj release bump --to 1.0.0 2>/dev/null) || rc=$?
  [ "$rc" = "4" ] || { fail "expected exit 4 for lower version, got $rc"; }
  [ "$(echo "$OUT" | jget data.changed)" = "false" ] || { fail "refusal data wrong: $OUT"; }
  grep -q '"version": "5.0.0"' package.json || { fail "refused bump touched the file"; }
  rc=0; hvj release bump >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "bump without --level/--to expected exit 2, got $rc"; }
  rc=0; hvj release bump --level patch --to 9.9.9 >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "bump with both flags expected exit 2, got $rc"; }
)
rm -rf "$BV1"
pass "release bump explicit version: allows higher, refuses lower"

# Case 4: pyproject.toml, only bumps [project] version, not [tool.foo]
BV2="$(mktemp -d)"
(
  cd "$BV2"
  mkdir -p .rota
  printf '[project]\nversion = "0.1.0"\nname = "x"\n\n[tool.foo]\nversion = "9.9.9"\n' > pyproject.toml
  NEW=$(hvj release bump --level patch --file pyproject.toml | jget data.to) || vfail
  [ "$NEW" = "0.1.1" ] || { fail "expected 0.1.1, got $NEW"; }
  grep -q 'version = "0.1.1"' pyproject.toml || { fail "[project] version not updated"; }
  grep -q 'version = "9.9.9"' pyproject.toml || { fail "[tool.foo] version was modified"; }
)
rm -rf "$BV2"
pass "release bump bumps only [project] in pyproject.toml"

# Case 5: Cargo.toml major bump
BV3="$(mktemp -d)"
(
  cd "$BV3"
  mkdir -p .rota
  printf '[package]\nversion = "1.2.3"\n' > Cargo.toml
  OUT=$(hvj release bump --level major --file Cargo.toml) || vfail
  [ "$(echo "$OUT" | jget data.to)" = "2.0.0" ] || { fail "expected 2.0.0: $OUT"; }
  [ "$(echo "$OUT" | jget data.kind)" = "cargo" ] || { fail "kind wrong: $OUT"; }
)
rm -rf "$BV3"
pass "release bump bumps Cargo.toml major"

# Case 6: plain VERSION file minor bump
BV4="$(mktemp -d)"
(
  cd "$BV4"
  mkdir -p .rota
  printf '0.0.1\n' > VERSION
  NEW=$(hvj release bump --level minor --file VERSION | jget data.to) || vfail
  [ "$NEW" = "0.1.0" ] || { fail "expected 0.1.0, got $NEW"; }
  CONTENT=$(cat VERSION)
  [ "$CONTENT" = "0.1.0" ] || { fail "plain file content wrong: '$CONTENT'"; }
)
rm -rf "$BV4"
pass "release bump bumps plain VERSION file"

echo "release notes --from commits"
CL1="$(mktemp -d)"
(
  cd "$CL1"
  mkdir -p .rota
  git init -q
  git config user.email t@t && git config user.name t
  git checkout -q -b main 2>/dev/null || git branch -m main
  # Seed an initial empty commit so the --since anchor works reliably
  git commit --allow-empty -q -m "chore: init"
  git tag v_cl1_base
  git commit --allow-empty -q -m "feat: new widget"
  git commit --allow-empty -q -m "fix: null pointer"
  git commit --allow-empty -q -m "refactor: clean up internals"
  git commit --allow-empty -q -m "chore: bump deps"
  git commit --allow-empty -q -m "docs: update readme"
  git commit --allow-empty -q -m "test: add unit test"
  git commit --allow-empty -q -m "perf: speed up parser"
  git commit --allow-empty -q -m "plain commit no prefix"

  OUT=$(hvj release notes --from commits --since v_cl1_base) || vfail
  MD=$(echo "$OUT" | jget data.markdown)
  [ "$(echo "$OUT" | jget data.empty)" = "false" ] || { fail "empty should be false: $OUT"; }
  for h in New Fixed Performance Changed Documentation Other Stats; do
    grep -q "^### $h" <<<"$MD" || { fail "### $h missing"; }
  done
  if grep -q "^## " <<<"$MD"; then fail "headings must be normalised to ###"; fi
  if grep -qx "### Test" <<<"$MD"; then fail "### Test heading should be absent"; fi
)
pass "release notes --from commits emits expected sections, skips test commits"

# Breaking change detection
(
  cd "$CL1"
  git commit --allow-empty -q -m "feat: breaking change" -m "BREAKING CHANGE: api removed"
  MD=$(hvj release notes --from commits --since v_cl1_base | jget data.markdown) || vfail
  grep -q "^### Breaking" <<<"$MD" || { fail "### Breaking missing"; }
)
pass "release notes --from commits emits ### Breaking for BREAKING CHANGE body"

# Empty range -> exit 0, empty markdown
(
  cd "$CL1"
  git tag v_cl1_tip
  rc=0
  OUT=$(hvj release notes --from commits --since v_cl1_tip 2>/dev/null) || rc=$?
  [ "$rc" = "0" ] || { fail "expected exit 0 on empty range, got $rc"; }
  [ "$(echo "$OUT" | jget data.empty)" = "true" ] || { fail "expected empty true: $OUT"; }
  [ -z "$(echo "$OUT" | jget data.markdown)" ] || { fail "expected empty markdown: $OUT"; }
  rc=0; hvj release notes --from commits --since no_such_ref >/dev/null 2>&1 || rc=$?
  [ "$rc" = "3" ] || { fail "unresolvable --since expected exit 3, got $rc"; }
  rc=0; hvj release notes >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "missing --from expected exit 2, got $rc"; }
)
rm -rf "$CL1"
pass "release notes --from commits exits 0 with empty markdown on empty range"

echo "release changelog"
UC1="$(mktemp -d)"
TODAY=$(date +%Y-%m-%d)
(
  cd "$UC1"
  mkdir -p .rota
  printf '### Highlights\n\n- thing 1\n' > notes.md
  OUT=$(hvj release changelog 1.0.0 --body-file notes.md) || vfail
  [ "$(echo "$OUT" | jget data.changed)" = "true" ] || { fail "changed not true: $OUT"; }
  [ "$(echo "$OUT" | jget data.path)" = "CHANGELOG.md" ] || { fail "path wrong: $OUT"; }
  [ -f CHANGELOG.md ] || { fail "CHANGELOG.md not created"; }
  head -1 CHANGELOG.md | grep "^# Changelog" >/dev/null || { fail "missing # Changelog header"; }
  grep -q "^## v1.0.0 — $TODAY" CHANGELOG.md || { fail "missing v1.0.0 section with today's date"; }
)
pass "release changelog creates CHANGELOG.md with correct header and date"

# Second version appears above first; body read from stdin
(
  cd "$UC1"
  printf '### Notes\n\n- thing 2\n' | hvj release changelog 1.1.0 --body-file - >/dev/null
  LINE110=$(grep -n "^## v1.1.0" CHANGELOG.md | cut -d: -f1)
  LINE100=$(grep -n "^## v1.0.0" CHANGELOG.md | cut -d: -f1)
  [ "$LINE110" -lt "$LINE100" ] || { fail "v1.1.0 ($LINE110) not above v1.0.0 ($LINE100)"; }
)
pass "release changelog prepends newer version above older one"

# Duplicate version -> exit 4, file untouched
(
  cd "$UC1"
  BEFORE=$(cat CHANGELOG.md)
  rc=0
  OUT=$(hvj release changelog 1.1.0 --body-file notes.md 2>/dev/null) || rc=$?
  [ "$rc" = "4" ] || { fail "expected exit 4 for duplicate version, got $rc"; }
  [ "$(echo "$OUT" | jget data.changed)" = "false" ] || { fail "refusal data wrong: $OUT"; }
  [ "$(cat CHANGELOG.md)" = "$BEFORE" ] || { fail "refused changelog was modified"; }
)
pass "release changelog refuses duplicate version"

# --path flag
(
  cd "$UC1"
  mkdir -p docs
  OUT=$(hvj release changelog 0.0.1 --body-file notes.md --path docs/CHANGELOG.md) || vfail
  [ "$(echo "$OUT" | jget data.path)" = "docs/CHANGELOG.md" ] || { fail "path wrong: $OUT"; }
  [ -f docs/CHANGELOG.md ] || { fail "docs/CHANGELOG.md not created"; }
)
pass "release changelog --path writes to custom path"

# Invalid version -> exit 2; missing notes file -> exit 3
(
  cd "$UC1"
  rc=0
  hvj release changelog 1.0 --body-file notes.md >/dev/null 2>&1 || rc=$?
  [ "$rc" = "2" ] || { fail "expected exit 2 for invalid version '1.0', got $rc"; }
  rc=0
  hvj release changelog 7.0.0 --body-file missing.md >/dev/null 2>&1 || rc=$?
  [ "$rc" = "3" ] || { fail "expected exit 3 for missing notes file, got $rc"; }
)
rm -rf "$UC1"
pass "release changelog rejects invalid version format and missing notes"

echo "release host"
DH1="$(mktemp -d)"
(
  cd "$DH1"
  mkdir -p .rota
  git init -q
  git config user.email t@t && git config user.name t

  # No origin -> none
  OUT=$(hvj release host | jget data.host) || vfail
  [ "$OUT" = "none" ] || { fail "expected 'none' with no origin, got '$OUT'"; }
)
pass "release host returns none with no origin"

(
  cd "$DH1"
  # SSH github.com -> github
  git remote add origin git@github.com:foo/bar.git
  OUT=$(hvj release host | jget data.host) || vfail
  [ "$OUT" = "github" ] || { fail "expected 'github' for git@github.com, got '$OUT'"; }

  # HTTPS github.com -> github
  git remote set-url origin https://github.com/foo/bar.git
  OUT=$(hvj release host | jget data.host) || vfail
  [ "$OUT" = "github" ] || { fail "expected 'github' for https://github.com, got '$OUT'"; }

  # gitlab.com -> gitlab
  git remote set-url origin git@gitlab.com:foo/bar.git
  OUT=$(hvj release host | jget data.host) || vfail
  [ "$OUT" = "gitlab" ] || { fail "expected 'gitlab', got '$OUT'"; }

  # self-hosted gitlab -> gitlab-self-hosted
  git remote set-url origin https://gitlab.example.com/foo/bar.git
  OUT=$(hvj release host | jget data.host) || vfail
  [ "$OUT" = "gitlab-self-hosted" ] || { fail "expected 'gitlab-self-hosted', got '$OUT'"; }

  # GitHub Enterprise -> github-enterprise
  git remote set-url origin https://github.example.com/foo/bar.git
  OUT=$(hvj release host | jget data.host) || vfail
  [ "$OUT" = "github-enterprise" ] || { fail "expected 'github-enterprise', got '$OUT'"; }

  # Bitbucket (unrecognised): release is a forge actor, so it refuses (#889)
  git remote set-url origin https://bitbucket.org/foo/bar.git
  rc=0; OUT=$(hvj release host) || rc=$?
  [ "$rc" = 4 ] && [ "$(printf '%s' "$OUT" | jget data.blockedBy)" = "forge" ] || { fail "expected exit 4 blockedBy forge for bitbucket.org, got $rc '$OUT'"; }
)
rm -rf "$DH1"
pass "release host classifies github/gitlab/github-enterprise/gitlab-self-hosted/none, refuses an unknown origin"
