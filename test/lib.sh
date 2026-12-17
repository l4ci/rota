#!/usr/bin/env bash
# Shared helpers for smoke test sections.
#
# Sourced by test/runner.sh. Defines pass/fail for assertion narration.

# pass, jget and slot_field live in lib/common.sh, shared with the e2e library.
. "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"

fail() { printf '  \033[31mFAIL\033[0m %s\n' "$1"; exit "${ROTA_SMOKE_ASSERTION_EXIT:-1}"; }

# git shim (#3133): a fixture's bare `git config user.*` writes to whatever repo
# the cwd is in (or that `-C` names). If a cd before it failed, that is the real checkout, and the
# identity then sticks to every linked worktree. Refuse an identity write whose
# repo (cwd, or the -C target) is not under the run's scratch root, naming the
# calling line. Every other subcommand passes straight through.
git() {
  if [ -n "${RUN_TMP:-}" ]; then
    # Resolve the leading -C dirs (git applies them in order) to find the repo
    # the call really targets, then the subcommand and its key.
    local -a rest=("$@"); local dir="$PWD" sub="" key="" scope=local a
    while [ "${rest[0]:-}" = -C ] && [ "${#rest[@]}" -ge 2 ]; do
      case "${rest[1]}" in /*) dir="${rest[1]}" ;; *) dir="$dir/${rest[1]}" ;; esac
      rest=("${rest[@]:2}")
    done
    sub="${rest[0]:-}"
    if [ "$sub" = config ]; then
      for a in "${rest[@]:1}"; do
        case "$a" in
          --global|--system) scope=$a ;;
          -*) ;;
          *) [ -n "$key" ] || key=$a ;;
        esac
      done
      case "$key" in
        user.*)
          local top here
          top="$(command git -C "$dir" rev-parse --show-toplevel 2>/dev/null)" || top=""
          here="$(cd "${top:-$dir}" 2>/dev/null && pwd -P)" || here=""
          case "$scope:$here" in
            local:"$RUN_TMP"/*) ;;
            *) printf '  \033[31mFAIL\033[0m git config %s targets %s outside the run root (%s:%s); use a scratch dir\n' \
                 "$key" "${here:-$dir}" "${BASH_SOURCE[1]:-?}" "${BASH_LINENO[0]:-?}" >&2
               return 1 ;;
          esac ;;
      esac
    fi
  fi
  command git "$@"
}

# identity_config_scan <file>...: fail, listing each line, when a section writes
# git identity with `-C "$PWD"` or `-C .`. That names the same repo as a bare
# call but slips past a reader's eye; give the scratch dir explicitly (#3133).
# The runtime shim above catches every other form.
identity_config_scan() {
  local hits
  hits=$(grep -nE 'git[[:space:]]+-C[[:space:]]+("\$PWD"|\$PWD|"\."|\.)[[:space:]]+config[[:space:]]+(--[a-z]+[[:space:]]+)*user\.' "$@" 2>/dev/null) || return 0
  printf '\033[31merror: git -C "$PWD"/. config user.* is a bare write in disguise; name the scratch dir (#3133):\033[0m\n%s\n' "$hits" >&2
  return 1
}

# vfail is the handler for a captured verb call (#579): `OUT=$(hvj item show X) || vfail`.
# It reads the failing status, finds the source line of the call and fails with the
# verb's own text, so the message names which call broke without a hand-written string.
vfail() {
  local rc=$? file="${BASH_SOURCE[1]}" line="${BASH_LINENO[0]}" text
  # A multi-line capture reports its closing line; walk back to the line that
  # opens the `$(` so the message names the verb.
  local first=$line
  local opener='^[[:space:]]*[A-Za-z_][A-Za-z0-9_]*="?\$\(' src
  while [ "$first" -gt 1 ]; do
    src=$(sed -n "${first}p" "$file")
    grep -qE "$opener" <<<"$src" && break # here-string: a piped grep -q is SIGPIPE-flaky (section 71)
    first=$((first - 1))
  done
  text=$(sed -n "${first},${line}p" "$file" 2>/dev/null | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*|| vfail.*$//' | tr '\n' ' ' | sed -e 's/ \\ / /g')
  fail "verb exited $rc at ${file##*/}:$first-$line: $text"
}

# build_rota <out> builds the rota binary the shell suites share (runner.sh and
# doclint.sh), stamped with the VERSION file so version-drift checks see a
# matching install, and with -tags rotatest so the tracker retry pauses and
# bulk-migrate pacing read their zeroing env. One definition keeps doclint and
# smoke on the same binary. Needs $REPO.
build_rota() {
  local v
  v="$(tr -d '[:space:]' < "$REPO/VERSION")"
  (cd "$REPO" && go build -tags rotatest -ldflags "-X github.com/l4ci/rota/internal/version.Version=$v" -o "$1" ./cmd/rota)
}

# fixture_copy <dest> <path>... makes <dest> and copies each repo-relative
# <path> into it, so a lint case can mutate a throwaway tree and assert the
# lint fails. Needs $REPO.
fixture_copy() {
  local dest="$1" p; shift
  mkdir -p "$dest"
  for p in "$@"; do cp -R "$REPO/$p" "$dest/"; done
}

# Black-box helpers (#46). Callers check the exit code themselves:
#   rc=0; out=$(hvj item show B01) || rc=$?
# hvj runs `"$ROTA_BIN" --json "$@"`, prints the envelope and returns the verb's
# own exit code (stderr is left alone; redirect it where a failure is expected).
hvj() { "$ROTA_BIN" --json "$@"; }

# Fixture builders. Identity, seed text, forge config and plan frontmatter live
# here, so a change to one is one edit, not twenty sections.
#
# fixture_repo <dir> [--origin <bare>] [--seed file|empty|none] [--work <branch>]
# makes <dir> a git repo on main with identity t@t/t. --seed file (default)
# commits seed.txt, empty commits nothing but "init", none makes no commit (the
# caller seeds its own files). --origin <bare> first creates that bare repo, adds
# it as `origin` and pushes main. --work <branch> (needs a seed commit) adds
# w.txt on <branch>, pushes it to origin when there is one, and returns to main.
# Callers check the exit code: fixture_repo ... || fail "...".
fixture_repo() {
  local dir="$1" origin="" seed=file work=""; shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --origin) origin="$2" ;;
      --seed) seed="$2" ;;
      --work) work="$2" ;;
      *) echo "fixture_repo: unknown option $1" >&2; return 2 ;;
    esac
    shift 2 || { echo "fixture_repo: $1 needs a value" >&2; return 2; }
  done
  mkdir -p "$dir" || return 1
  if [ -n "$origin" ]; then git init -q --bare -b main "$origin" || return 1; fi
  (
    cd "$dir" && git init -q -b main . && git config user.email t@t && git config user.name t || exit 1
    case "$seed" in
      file) echo seed > seed.txt && git add seed.txt && git commit -q -m seed || exit 1 ;;
      empty) git commit -q --allow-empty -m init || exit 1 ;;
      none) ;;
      *) echo "fixture_repo: unknown seed $seed" >&2; exit 2 ;;
    esac
    if [ -n "$origin" ]; then git remote add origin "$origin" && git push -q origin main || exit 1; fi
    if [ -n "$work" ]; then
      git checkout -q -b "$work" && echo w > w.txt && git add w.txt && git commit -q -m work || exit 1
      if [ -n "$origin" ]; then git push -q origin "$work" || exit 1; fi
      git checkout -q main || exit 1
    fi
  )
}

# fixture_bare <dir> makes <dir> a bare repo with the git default branch, the
# origin a section clones from. Callers check the exit code.
fixture_bare() { git init -q --bare "$1"; }

# forge_fixture <project> --source <provider> [--forge <provider>]
#   [--issues-extra <json members>] [--top-extra <json members>]
# writes <project>/.rota/config.json: issues.source always, the forge block only
# with --forge. Extras are JSON members with a leading comma, spliced into the
# issues object or the top level, e.g. --top-extra ',"ship":{"review":"none"}'.
forge_fixture() {
  local proj="$1" source="" forge="" iex="" tex=""; shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --source) source="$2" ;;
      --forge) forge="$2" ;;
      --issues-extra) iex="$2" ;;
      --top-extra) tex="$2" ;;
      *) echo "forge_fixture: unknown option $1" >&2; return 2 ;;
    esac
    shift 2 || { echo "forge_fixture: $1 needs a value" >&2; return 2; }
  done
  mkdir -p "$proj/.rota" || return 1
  local fb=""
  [ -z "$forge" ] || fb="\"forge\":{\"provider\":\"$forge\"},"
  printf '{%s"issues":{"source":"%s"%s}%s}\n' "$fb" "$source" "$iex" "$tex" > "$proj/.rota/config.json"
}

# write_plan <project> <key> [<repo>] writes <project>/.rota/plans/<key>.md. The
# frontmatter comes from the key (M01-B07: milestone M01, unit B07); the plan
# body is read from stdin. <repo> adds the `repo:` line.
write_plan() {
  local proj="$1" key="$2" repo="${3:-}"
  mkdir -p "$proj/.rota/plans" || return 1
  {
    printf -- '---\nkey: %s\nmilestone: %s\nunit: %s\nunitKind: item\n' "$key" "${key%%-*}" "${key#*-}"
    [ -z "$repo" ] || printf 'repo: %s\n' "$repo"
    printf 'title: t\nstatus: planned\ncreated: 2026-05-20\n---\n\n'
    cat
  } > "$proj/.rota/plans/$key.md"
}

# umbrella_fixture <dir> [<repo>...] builds an umbrella of independent git repos
# (no submodules) with an empty .rota/. Repos default to web api shared.
# It always builds fresh, so a section never depends on another's umbrella.
umbrella_fixture() {
  local dir="$1" r; shift
  [ $# -gt 0 ] || set -- web api shared
  mkdir -p "$dir/.rota" || return 1
  for r in "$@"; do
    mkdir -p "$dir/$r" && (cd "$dir/$r" && git init -q -b main && git -c user.email=t@t -c user.name=t commit -q --allow-empty -m init) || return 1
  done
}

# Registry and doctor helpers shared by the dispatch, worker and doctor sections.
#
# doctor_run <dir> [VAR=value ...] runs `rota --json doctor` in <dir> with the
# extra environment and sets RC and OUT. Env prefixed to the call
# (`ROTA_FAKE_X=1 doctor_run ...`) reaches doctor as well.
doctor_run() {
  local dir="$1"; shift
  RC=0; OUT=$( cd "$dir" && env "$@" "$ROTA_BIN" --json doctor 2>/dev/null ) || RC=$?
}

# doctor_check_field <check> <field> prints a field of one doctor check from $OUT
# (ABSENT when the check lacks the field).
doctor_check_field() {
  python3 -c '
import json,sys
cs={c["name"]:c for c in json.load(sys.stdin)["data"]["checks"]}
print(cs[sys.argv[1]].get(sys.argv[2],"ABSENT"))' "$1" "$2" <<<"$OUT"
}

# hookin <prompt> prints the UserPromptSubmit hook payload for a prompt.
hookin() { python3 -c 'import json,sys; print(json.dumps({"prompt": sys.argv[1]}))' "$1"; }

# parked <repo> <slot> succeeds when the slot's worktree sits on park/<slot>.
parked() { [ "$(git -C "$1/.worktrees/$2" symbolic-ref --short HEAD)" = "park/$2" ]; }

# cfg <config.json> <dispatch> [claude-command] writes a minimal round config.
cfg() {
  local extra=""
  [ -n "${3:-}" ] && extra=",\"commands\":{\"claude\":\"$3\"}"
  printf '{"round":{"dispatch":"%s"%s}}\n' "$2" "$extra" > "$1"
}

# F62 — preamble convention scan. Reads every test/sections/*.sh and fails
# if any forbidden pattern is found. Catches the class of regressions where
# per-section drift would shadow runner state. Called once by runner.sh
# before the section loop.
check_section_conventions() {
  local sections_dir="$1"
  local violations=0

  # B22-class — top-level `TMP=` assignment shadows runner's $TMP.
  # Permitted: `TMP_<SUFFIX>=` (e.g., TMP_X, TMP_CFG).
  # Also permitted inside comments and inside `local`/`readonly` declarations.
  local matches
  matches=$(grep -nE '^[[:space:]]*TMP=' "$sections_dir"/*.sh 2>/dev/null || true)
  if [ -n "$matches" ]; then
    printf '\033[31merror: section file shadows runner $TMP (use TMP_<SUFFIX>=$(mktemp -d) instead):\033[0m\n' >&2
    echo "$matches" >&2
    violations=$((violations + 1))
  fi

  # #3133 — an identity write aimed at the cwd under another name.
  identity_config_scan "$sections_dir"/*.sh || violations=$((violations + 1))

  # #1242 — head may close the pipe before printf finishes, causing SIGPIPE
  # under pipefail. Take the first line with ${X%%$'\n'*} instead. Check here
  # so every subset is protected, even when section 164 is not selected.
  matches=$(grep -nHE 'printf [^|]*\| *head -n? ?-?1\b' "$sections_dir"/*.sh | grep -v '^[^:]*:[0-9]*:[[:space:]]*#' || true)
  if [ -n "$matches" ]; then
    printf '\033[31merror: printf piped into head -1 in a section (SIGPIPE under pipefail):\033[0m\n' >&2
    echo "$matches" >&2
    violations=$((violations + 1))
  fi

  # #5621 — `{ echo "FAIL ..."; exit 1; }` bypasses fail(), so the runner reports
  # a harness error instead of "Smoke assertions failed.". Use `fail "..."`.
  matches=$(grep -nHE 'echo[[:space:]]+["'\'']\[?FAIL' "$sections_dir"/*.sh | grep -vE '^[^:]*:[0-9]*:[[:space:]]*#' || true)
  if [ -n "$matches" ]; then
    printf '\033[31merror: inline echo "FAIL..." in a section (use fail "..."):\033[0m\n' >&2
    echo "$matches" >&2
    violations=$((violations + 1))
  fi

  # #579 — a bare `VAR=$(rota ...)` aborts the section silently under set -e
  # when the verb fails (#461 hid a failure this way). Capture the exit code
  # explicitly: `|| vfail`, `|| fail "..."` or `|| rc=$?`. The linter handles
  # quoted and multi-line captures; see test/section-template.sh.
  matches=$(python3 "$(dirname "${BASH_SOURCE[0]}")/lint-sections.py" "$sections_dir" 2>&1) || {
    printf '\033[31merror: bare verb capture under set -e (add `|| vfail`; see test/section-template.sh):\033[0m\n' >&2
    echo "$matches" >&2
    violations=$((violations + 1))
  }

  if [ "$violations" -gt 0 ]; then
    printf '\033[31merror: %d convention violation(s) in test/sections/ — fix before re-running smoke\033[0m\n' "$violations" >&2
    return 1
  fi
  return 0
}
