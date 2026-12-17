#!/usr/bin/env bash
# Smoke test for the rota binary. Builds a throwaway .rota/ in a tmpdir, then
# sources every section under test/sections/ in alphabetical order. Each
# section runs in the shared $TMP cwd and may rely on state from earlier
# sections in the same run, but not from sections in another shard: test/gate.sh
# splits the suite into concurrent SECTION_LIST runs (#82), each with its own
# temp root, and its --random mode checks that no section needs a neighbour.
# Usage: bash test/runner.sh   (the full gate: bash test/gate.sh)
set -euo pipefail

# Keep standalone smoke runs as clean as the gate and fast tier.
export PYTHONDONTWRITEBYTECODE=1

REPO="$(cd "$(dirname "$0")/.." && pwd)"
TESTDIR="$REPO/test"

# Which sections run. SECTION_LIST (newline-separated paths, so paths may hold
# spaces) narrows the run to those sections, in the order given: phase
# acceptance runs only the sections a phase owns. Unset runs
# them all. Checked before anything is set up, and loudly: a typo must never end
# in "All smoke tests passed." for sections that did not run. A relative entry
# is taken from the repo root; every entry must be an existing test/sections/*.sh
# file; a list with no entries (set but empty) is an error too. An entry from
# another checkout's test/sections/ (a reviewer's git archive export) runs only
# with ROTA_BIN set: without it the runner would build its own tree's binary and
# a pass would say nothing about the tree the section came from (#1479).
SECTIONS=()
if [ "${SECTION_LIST+set}" = set ]; then
  SECTIONS_DIR="$(cd "$TESTDIR/sections" && pwd -P)"
  while IFS= read -r entry; do
    [ -n "$entry" ] || continue
    case "$entry" in /*) path="$entry" ;; *) path="$REPO/$entry" ;; esac
    if [ ! -f "$path" ]; then
      echo "runner: SECTION_LIST entry is not an existing file: $entry" >&2
      exit 2
    fi
    dir="$(cd "$(dirname "$path")" && pwd -P)"
    case "$path" in
      *.sh) ;;
      *) echo "runner: SECTION_LIST entry is not a .sh section: $entry" >&2; exit 2 ;;
    esac
    if [ "$dir" != "$SECTIONS_DIR" ] && [ "$(basename "$dir")" = sections ] \
      && [ "$(basename "$(dirname "$dir")")" = test ] && [ -z "${ROTA_BIN:-}" ]; then
      echo "runner: SECTION_LIST entry $entry belongs to the tree $(dirname "$(dirname "$dir")"), but this runner is in $REPO and would build its own binary, which says nothing about that tree." >&2
      echo "runner: build that tree's binary and set ROTA_BIN to its absolute path, or run that tree's own test/runner.sh." >&2
      exit 2
    fi
    if [ "$dir" != "$SECTIONS_DIR" ] && { [ "$(basename "$dir")" != sections ] \
      || [ "$(basename "$(dirname "$dir")")" != test ]; }; then
      echo "runner: SECTION_LIST entry is not in test/sections/: $entry" >&2
      exit 2
    fi
    SECTIONS+=("$dir/$(basename "$path")")
  done <<<"$SECTION_LIST"
  if [ "${#SECTIONS[@]}" -eq 0 ]; then
    echo "runner: SECTION_LIST is set but names no section" >&2
    exit 2
  fi
else
  SECTIONS=("$TESTDIR/sections/"*.sh)
  if [ ! -f "${SECTIONS[0]}" ]; then
    echo "runner: no sections found under $TESTDIR/sections" >&2
    exit 2
  fi
fi

# macOS mktemp returns /var/folders/... but the underlying dir is /private/var/folders/... .
# Resolve to the physical path here so sections comparing against $TMP match `pwd -P` output
# from verbs like `rota repo umbrella` (which would otherwise mismatch on Darwin).
# Root every temp dir of this run under one base (#110). Sections and
# the helpers all call mktemp, and a failing section stops before its own
# cleanup: TMPDIR rooting lets the runner remove everything in one rm -rf, so
# sections need no EXIT trap for temp dirs. Go and Python callers inherit it too.
# A failed mktemp must stop the run: "cd ''" would stay in the cwd, and the EXIT
# trap below would then delete it. The rota-smoke. prefix lets doctor tell
# these dirs from other programs' tmp.* ones (#85).
d="$(mktemp -d -t rota-smoke.XXXXXX)" || exit 1
RUN_TMP="$(cd "$d" && pwd -P)" || exit 1
# Removed on any exit from here on, early failures included (#85).
trap 'rm -rf "$RUN_TMP"' EXIT

# Fixture repos commit and merge. The identity comes from here so the run does
# not depend on the developer's (or CI's missing) global git config.
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
# Keep diagnostic artifacts outside the disposable run root. The gate points
# this at its retained log directory; standalone runs use the caller's tmpdir.
SMOKE_DIAGNOSTICS="${ROTA_SMOKE_DIAGNOSTICS:-${TMPDIR:-/tmp}}"
case "$SMOKE_DIAGNOSTICS" in
  /*) ;;
  *) SMOKE_DIAGNOSTICS="$PWD/$SMOKE_DIAGNOSTICS" ;;
esac
export TMPDIR="$RUN_TMP"
d="$(mktemp -d)" || exit 1
TMP="$(cd "$d" && pwd -P)" || exit 1

# Black-box target (#46): sections call "$ROTA_BIN <group> <verb>". It defaults
# to the Go binary built once from this checkout, stamped with the VERSION
# file so version-drift checks see a matching install. Point ROTA_BIN at any
# other `rota` binary (absolute path: sections cd) to run the suite against it.
# The binary and the scratch dir for the poison stand-ins below live under
# $RUN_TMP, so the EXIT trap removes them with everything else.
ROTA_STAGE="$(mktemp -d)" || exit 1
if [ -z "${ROTA_BIN:-}" ]; then
  source "$TESTDIR/lib.sh" # build_rota; sourced again below for pass/fail
  # Under the gate (#2499) the binary is built in the gate's bin dir under the
  # project temp root, not the system temp dir; this run removes its own subdir.
  ROTA_BUILD_DIR="$ROTA_STAGE"
  if [ -n "${ROTA_GATE_BIN:-}" ]; then
    ROTA_BUILD_DIR="$(mktemp -d "$ROTA_GATE_BIN/smoke.XXXXXX")" || exit 1
    trap 'rm -rf "$RUN_TMP" "$ROTA_BUILD_DIR"' EXIT
  fi
  build_rota "$ROTA_BUILD_DIR/rota" || { echo "runner: go build ./cmd/rota failed" >&2; exit 2; }
  ROTA_BIN="$ROTA_BUILD_DIR/rota"
fi
export ROTA_BIN

# Forge and host guard: no section may reach a real gh, glab, herdr or tmux.
# The round runs inside herdr, so a real herdr or tmux call could close live
# agents' panes. Poison stand-ins sit first on PATH for every section; a
# section that wants a fake puts it in front of them, as it already does. A poison call logs itself
# and exits 99, and any logged call fails the run after the leak guard. A
# section that resets PATH must start it with "$ROTA_POISON_BIN".
# The fake tmux reacts at once, so the 1 to 3 s pauses rota leaves after a paste
# (for Claude Code to take it) only cost time here: scale them down (#84).
export ROTA_HOST_SETTLE_PCT=5
# Tracker retry pause and bulk-migrate pacing are constants; the rotatest build below reads these to zero them.
export ROTA_ISSUES_RETRY_WAIT_SECONDS=0
export ROTA_ISSUES_BULK_PACE_MS=0
export ROTA_POISON_BIN="$ROTA_STAGE/poison"  # sections that reset PATH keep this first
ROTA_POISON_LOG="$ROTA_STAGE/poison.log"
mkdir -p "$ROTA_POISON_BIN" && : > "$ROTA_POISON_LOG"
. "$TESTDIR/lib/poison.sh"
for cli in $POISON_CLIS; do
  printf '#!/bin/sh\necho "%s $*" >> "%s"\nexit 99\n' "$cli" "$ROTA_POISON_LOG" > "$ROTA_POISON_BIN/$cli"
  chmod +x "$ROTA_POISON_BIN/$cli"
done
export PATH="$ROTA_POISON_BIN:$PATH"
# Nor may a section see the developer's installed skills: round assign finds the
# worker contract under $CLAUDE_CONFIG_DIR/skills (else $HOME/.claude/skills), so
# an installed rota would make "contract missing" fixtures pass on one machine
# and fail on another. Point it at an empty dir.
export CLAUDE_CONFIG_DIR="$RUN_TMP/claude-config"
mkdir -p "$CLAUDE_CONFIG_DIR"
# Same for the Codex user root, $HOME/.agents/skills: doctor's skills check
# hashes it against the tree under test, so an install matching main made a
# skill-editing branch fail "dry round: doctor" (#26). HOME is safe to point
# at an empty dir for the sections: the go build above already ran with the
# real one, git identity comes from GIT_* above, and gh/glab/herdr/tmux/codex
# are poisoned. A section that needs a home sets HOME itself, as 83/94/98 do.
# The global project registry (#24) lives under $XDG_CONFIG_HOME/rota when
# that is set, so a developer's XDG_CONFIG_HOME would bypass the HOME override.
# doctor's disk check reads the real volume. Pin a healthy one so a full
# developer disk does not add a line to every doctor section (#85); section 112
# sets its own.
export ROTA_TEST_DOCTOR_DISK="50:100"
# Nor may a section inherit this shell's live host identity (pane, tab, socket)
# or the developer's ssh-agent: sections that need one set fake values
# themselves. isolate_env (test/lib/isolate.sh, #320) strips them and pins HOME
# and every XDG dir under $RUN_TMP/iso, which the temp-dir guard below skips.
. "$TESTDIR/lib/isolate.sh"
isolate_env "$RUN_TMP/iso"
# Leak guard: this repo's worktree list must be the same after the run. A section
# that removes or prunes a live round's slot worktrees fails here.
# Both leak guards read git, so a tree without .git (a git archive export) runs
# without them (#1479).
HAS_GIT=0; [ -e "$REPO/.git" ] && HAS_GIT=1
WORKTREES_BEFORE="$(mktemp)" || exit 1
[ "$HAS_GIT" = 0 ] || worktree_snapshot "$REPO" > "$WORKTREES_BEFORE"
# Same for the repo's local git config (#3133): a fixture identity written there
# is shared by every linked worktree.
CONFIG_BEFORE="$(mktemp)" || exit 1
[ "$HAS_GIT" = 0 ] || repo_config_snapshot "$REPO" > "$CONFIG_BEFORE"

# Snapshot the checkout read-only. A difference may be a leak OR legitimate
# concurrent work; never restore it. The explicit post-loop check survives
# sections replacing EXIT traps and retains before/after evidence on failure.
REPO_SNAPSHOT="$ROTA_STAGE/checkout-before"
if [ "$HAS_GIT" = 1 ]; then
  python3 "$TESTDIR/lib/checkout-guard.py" snapshot "$REPO" "$REPO_SNAPSHOT"
else
  echo "note: $REPO has no .git; the checkout and worktree leak guards are skipped" >&2
fi

cd "$TMP"
mkdir -p .rota/bugs .rota/features .rota/tasks .rota/milestones

cat > .rota/BACKLOG.md <<'EOF'
# TODO

## Bugs

## Features

## Tasks

## Completed
EOF
cat > .rota/MILESTONES.md <<'EOF'
# Milestones

_(no vision yet — run `/rota-vision` to brainstorm milestones)_

## Active milestones

_(none active — set with `/rota-vision`)_

## Milestones
EOF
echo '{"bugs":0,"features":0,"tasks":0,"milestones":0}' > .rota/counters.json
echo '{"active":[]}' > .rota/status.json

git init -q
git -C "$TMP" config user.email t@t && git -C "$TMP" config user.name t
git checkout -q -b main 2>/dev/null || git branch -m main
git add -A && git commit -q -m "seed"

# Source pass()/fail() so sections can use them.
# Keep assertion exits distinct inside the runner; normalize them after guards.
export ROTA_SMOKE_ASSERTION_EXIT=97
source "$TESTDIR/lib.sh"

# F62 — static preamble scan: convention violations
# in test/sections/*.sh fail fast before any section runs.
check_section_conventions "$TESTDIR/sections" || exit 1

# Source sections in alphabetical/numeric order. The numeric prefix is the
# canonical ordering; new sections insert at the next free slot.
#
# cd back to $TMP before each section. Under v4.1's partial-tracking model,
# a section that leaves cwd inside a sub-fixture (via inner cd) and lets the
# next section's `.rota/` writes target the dev tree's `.rota/` is a real leak.
# This pin is defensive — sections should already restore cwd, but enforcing
# it at the boundary makes the leak guard catch only true walk-up clobbers,
# not cwd-drift residue.
#
# The loop runs in a subshell: sections that start processes set their own EXIT
# trap, and the runner's trap above must survive them to remove the temp tree.
# It is not written `( … ) || rc=$?`: bash ignores set -e inside a subshell
# that is the left side of `||`, so a failing section would carry on.
set +e
(
  set -e
  for f in "${SECTIONS[@]}"; do
    cd "$TMP"
    printf '%s\n' "${f#"$REPO"/}" > "$ROTA_STAGE/current-section" # names the failed section below (#3992)
    source "$f"
  done
)
SECTIONS_RC=$?
set -e
# The section the run stopped in, one stable line the gate and the merge train
# read to re-run that section alone (#3992).
if [ "$SECTIONS_RC" != 0 ] && [ -s "$ROTA_STAGE/current-section" ]; then
  printf 'smoke: failed section: %s\n' "$(cat "$ROTA_STAGE/current-section")"
fi

# Fail conservatively on checkout differences, without attributing them to a
# section or writing back to the checkout. Each shard keeps its own evidence.
LEAKED=0
if [ "$HAS_GIT" = 1 ]; then
  python3 "$TESTDIR/lib/checkout-guard.py" check "$REPO" "$REPO_SNAPSHOT" "$SMOKE_DIAGNOSTICS" || LEAKED=1
  worktree_guard_check "$WORKTREES_BEFORE" "$REPO" || LEAKED=1
  repo_config_guard_check "$CONFIG_BEFORE" "$REPO" || LEAKED=1
fi
rm -f "$WORKTREES_BEFORE" "$CONFIG_BEFORE"
# Temp-dir guard (#110): everything the run made is under $RUN_TMP. Entries
# other than the runner's own were left behind by sections or helpers; report
# the count so growth shows up, then the EXIT trap removes it all.
RUN_LEFT="$(find "$RUN_TMP" -mindepth 1 -maxdepth 1 ! -path "$TMP" ! -path "$ROTA_STAGE" ! -path "$CLAUDE_CONFIG_DIR" ! -path "$RUN_TMP/iso" 2>/dev/null | wc -l | tr -d ' ')"
[ "$RUN_LEFT" -eq 0 ] || printf 'note: %s temp entries left under %s by sections; removing them\n' "$RUN_LEFT" "$RUN_TMP" >&2
if [ "$RUN_LEFT" -gt "${ROTA_SMOKE_TMP_MAX:-150}" ]; then
  printf '\n\033[31merror: %s temp entries left under %s (limit %s); a section or helper is leaking\033[0m\n' "$RUN_LEFT" "$RUN_TMP" "${ROTA_SMOKE_TMP_MAX:-150}" >&2
  LEAKED=1
fi
[ "$LEAKED" = 1 ] && exit 1
if [ -s "$ROTA_POISON_LOG" ]; then
  printf '\n\033[31merror: a section called a real forge or host CLI (poison gh/glab/herdr/tmux on PATH):\033[0m\n' >&2
  sed 's/^/  /' "$ROTA_POISON_LOG" >&2
  exit 1
fi
if [ "$SECTIONS_RC" = "$ROTA_SMOKE_ASSERTION_EXIT" ]; then
  printf '\nSmoke assertions failed.\n'
  exit 1
fi
[ "$SECTIONS_RC" = 0 ] || exit "$SECTIONS_RC"
printf '\n\033[32mAll smoke tests passed.\033[0m\n'
