TMP_LOOP="$(mktemp -d)"
(
  cd "$TMP_LOOP"
  git init -q
  mkdir -p .rota
  printf '# Knowledge\n' > .rota/KNOWLEDGE.md

# --- map frontmatter & map entries -------------------
mkdir -p .rota/map
cat > .rota/map/capture.md <<'EOF'
---
subsystem: capture
summary: Captures items into BACKLOG.md
touched: 2026-05-09
related-topics: [Skill Authoring]
---

## Purpose
One paragraph.
EOF
cat > .rota/map/plan.md <<'EOF'
---
subsystem: plan
summary: Plans before execution
touched: 2026-04-01
---
body
EOF
# malformed: no frontmatter
echo "no frontmatter here" > .rota/map/broken.md

# --- map query -----------------------------------------------------
out="$(hvj map query capture | jget data.text)" || vfail
[[ "$out" == *"## Purpose"* ]] || { fail "map query body missing"; }
out="$(hvj map query capture plan | jget data.text)" || vfail
[[ "$out" == *"## Purpose"* && "$out" == *"body"* ]] || { fail "map query multi"; }
out="$(hvj map query nonexistent | jget data.text)" || vfail
[[ -z "$out" ]] || { fail "map query missing should be empty, got: $out"; }
rc=0; hvj map query >/dev/null 2>&1 || rc=$?
[ "$rc" = 2 ] || { fail "map query with no name must exit 2, got $rc"; }
echo "ok map query"

# --- map stats -----------------------------------------------------
# Add an entry-point referencing this very file to test the file:line check
mkdir -p src
echo "line1" > src/sample.txt
echo "line2" >> src/sample.txt
cat > .rota/map/work.md <<'EOF'
---
subsystem: work
summary: Orchestrator-driven execution
touched: 2026-05-09
---

## Entry points
- src/sample.txt:2 — second line
- src/missing.txt:42 — broken ref
EOF
hvj map stats | python3 -c '
import json, sys
data = json.load(sys.stdin)["data"]
names = [s["name"] for s in data["subsystems"]]
assert "capture" in names, names
assert data["count"] == len(data["subsystems"]), data
work = next(s for s in data["subsystems"] if s["name"] == "work")
# work has 1 broken ref out of 2 entry points
assert work["brokenRefs"] == 1, work
assert work["entryPoints"] == 2, work
assert work["touched"] == "2026-05-09", work
assert "cap" not in data, data
' || { fail "map stats shape"; }
# --cap adds the advisory fields and never fails
hvj map stats --cap | python3 -c '
import json, sys
data = json.load(sys.stdin)["data"]
assert data["cap"] == 20 and data["overCap"] is False, data
' || { fail "map stats --cap shape"; }
echo "ok map stats"

# --- map index -----------------------------------------------------
[ -f CLAUDE.md ] || : > CLAUDE.md
OUT="$(hvj map index)" || vfail
[ "$(jget data.key <<<"$OUT")" = "map" ] || { fail "map index data.key: $OUT"; }
[ "$(jget data.changed <<<"$OUT")" = "true" ] || { fail "first map index must report changed: $OUT"; }
grep -q '<!-- rota-map-start -->' CLAUDE.md || { fail "map block not in CLAUDE.md"; }
grep -q '## Project Map' CLAUDE.md || { fail "heading missing"; }
grep -q '\*\*capture\*\* — Captures items into BACKLOG.md' CLAUDE.md || { fail "capture summary missing"; }
# Idempotence
sha1=$(sha1sum CLAUDE.md | cut -d' ' -f1)
OUT="$(hvj map index)" || vfail
sha2=$(sha1sum CLAUDE.md | cut -d' ' -f1)
[ "$sha1" = "$sha2" ] || { fail "map index not idempotent"; }
[ "$(jget data.status <<<"$OUT")" = "unchanged" ] || { fail "repeat map index must be unchanged: $OUT"; }
[ "$(jget data.changed <<<"$OUT")" = "false" ] || { fail "repeat map index must report changed=false: $OUT"; }
# Empty case: hide the block when .rota/map/ has no valid entries
mv .rota/map .rota/map.bak
mkdir .rota/map
hvj map index >/dev/null
grep -q '_(no subsystems yet' CLAUDE.md || { fail "empty placeholder missing"; }
mv .rota/map .rota/map.empty
mv .rota/map.bak .rota/map
echo "ok map index"

# --- backlog stale -------------------------------------------------
# Plan (touched 2026-04-01) is older than 30 days from "today=2026-05-09";
# work is touched 2026-05-09 and should not be flagged at days=30.
out="$(ROTA_TEST_TODAY=2026-05-09 hvj backlog stale --kind map --days 30 | jget data.entries)" || vfail
grep -q '"name":"plan"' <<<"$out" || { fail "plan should be stale"; }
if grep -q '"name":"work"' <<<"$out"; then fail "work should NOT be stale"; fi
# days=0 lists all
ROTA_TEST_TODAY=2026-05-09 hvj backlog stale --kind map --days 0 | jget 'data.entries[1].name' >/dev/null \
  || { fail "days=0 should list all"; }
# Nothing is stale when the window is huge (silence, not an empty report)
out="$(ROTA_TEST_TODAY=2026-05-09 hvj backlog stale --kind map --days 999999 | jget data.entries)" || vfail
[ "$out" = "[]" ] || { fail "backlog stale should be empty when nothing is stale (got: $out)"; }
# Knowledge: the local KNOWLEDGE.md fixture should not error
hvj backlog stale --kind knowledge --days 0 >/dev/null
echo "ok backlog stale"

# --- init seeds map ------------------------------------------------
TMP2=$(mktemp -d)
(
  cd "$TMP2" && git init -q
  "$ROTA_BIN" init >/dev/null
  [ -d .rota/map ] || { fail ".rota/map not created"; }
  [ -f .rota/MAP.md ] || { fail ".rota/MAP.md not seeded"; }
  grep -q "Project map" .rota/MAP.md || { fail ".rota/MAP.md content missing"; }
)
echo "ok init seeds map"

# --- end-to-end: scaffold + after-work bump + consolidate prep ----
TMP3=$(mktemp -d)
(
  cd "$TMP3" && git init -q
  git config user.email test@example.com
  git config user.name Test
  "$ROTA_BIN" init >/dev/null
  : > CLAUDE.md
  cat > .rota/map/capture.md <<'EOF'
---
subsystem: capture
summary: Captures items into BACKLOG.md
touched: 2026-05-09
created: 2026-05-09
---

## Purpose
Capture flow.

## Entry points
- scripts/bootstrap:1 — broken ref (file does not exist in fixture)
EOF
  cat > .rota/map/work.md <<'EOF'
---
subsystem: work
summary: Captures items into BACKLOG.md  # near-duplicate summary
touched: 2025-12-01
created: 2025-12-01
---

## Purpose
Work flow.
EOF
  hvj map index >/dev/null

  python3 - <<'PY'
from pathlib import Path
p = Path(".rota/map/capture.md")
text = p.read_text().replace("touched: 2026-05-09", "touched: 2026-05-10")
p.write_text(text)
PY
  grep -q "touched: 2026-05-10" .rota/map/capture.md || { fail "after-work bump"; }

  out="$(ROTA_TEST_TODAY=2026-05-10 hvj backlog stale --kind map --days 30 | jget data.entries)" || vfail
  grep -q '"name":"work"' <<<"$out" || { fail "work should be stale at days=30"; }

  count=$(hvj map stats | jget data.count) || vfail
  [ "$count" = "2" ] || { fail "stats count $count != 2"; }

  hvj map index >/dev/null
  sha1=$(sha1sum CLAUDE.md | cut -d' ' -f1)
  hvj map index >/dev/null
  sha2=$(sha1sum CLAUDE.md | cut -d' ' -f1)
  [ "$sha1" = "$sha2" ] || { fail "integration idempotence"; }
)
rm -rf "$TMP2" "$TMP3"
echo "ok end-to-end map flow"

)
rm -rf "$TMP_LOOP"
