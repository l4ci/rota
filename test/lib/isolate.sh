# Environment and worktree isolation for the test harness (#320), sourced by
# test/runner.sh, test/gate.sh and smoke section 116. A round runs inside herdr
# with live worker worktrees, an ssh-agent and the developer's home; nothing the
# suite runs may reach any of them.

# isolate_env <dir>: drop host and ssh identity, pin home and XDG under <dir>.
# Go's caches and env file are pinned to their real locations first, so the
# build still finds its module cache once HOME points at an empty dir.
isolate_env() {
  local dir="$1" v
  # Match internal/worker/isolate.go: explicit non-empty values win, and
  # missing paths are resolved together before HOME/XDG change.
  local missing=() values=() discovered value i
  for v in GOCACHE GOMODCACHE GOPATH GOENV; do
    if [ -z "${!v:-}" ]; then missing+=("$v"); fi
  done
  if [ "${#missing[@]}" -gt 0 ] && command -v go >/dev/null 2>&1 &&
      discovered="$(go env "${missing[@]}" 2>/dev/null)"; then
    while IFS= read -r value; do values+=("$value"); done <<< "$discovered"
    # A failed or malformed response contributes no discovered paths.
    if [ "${#values[@]}" -eq "${#missing[@]}" ]; then
      for ((i=0; i<${#missing[@]}; i++)); do
        if [ -n "${values[$i]}" ]; then export "${missing[$i]}=${values[$i]}"; fi
      done
    fi
  fi
  # Prefixes come from internal/hostenv (generated file), not restated here.
  local prefixes
  prefixes="$(paste -sd'|' "$(dirname "${BASH_SOURCE[0]}")/host-env-prefixes")"
  for v in $(compgen -e | grep -E "^($prefixes)"); do unset "$v"; done
  # Exact names, also from internal/hostenv (generated file). CLAUDE_CONFIG_DIR
  # is not among them: runner.sh pins its own before calling this.
  while IFS= read -r v; do unset "$v"; done < "$(dirname "${BASH_SOURCE[0]}")/isolation-env-names"
  export HOME="$dir/home" XDG_CONFIG_HOME="$dir/xdg/config" XDG_CACHE_HOME="$dir/xdg/cache" \
    XDG_DATA_HOME="$dir/xdg/data" XDG_STATE_HOME="$dir/xdg/state"
  # Match internal/gitiso: environment entries beat file isolation, too.
  # Drop only inherited config channels; tests can install their own after setup.
  for v in $(compgen -e); do
    case "$v" in
      GIT_CONFIG_COUNT|GIT_CONFIG_PARAMETERS|GIT_CONFIG_KEY_*|GIT_CONFIG_VALUE_*) unset "$v" ;;
    esac
  done
  # Absolute GLOBAL/SYSTEM paths beat HOME. Later scratch files still apply.
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
  mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_CACHE_HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME"
}

# worktree_snapshot <repo>: the paths of the repo's worktrees, sorted. Paths only,
# not HEADs: a worker committing in its own slot mid-run is not a leak. rota's
# own scratch trees (a train's rota-train-*/tree, a CI verify's rota-ci-*/tree)
# are left out: a gate or train running beside this run owns them, and they come
# and go by design (#427). Worker scratch worktrees under the project temp
# root's slots/<slot>/ directories are also owned by concurrent sessions (#5460).
worktree_snapshot() {
  local tmp_root path
  tmp_root="$(. "$(dirname "${BASH_SOURCE[0]}")/project-tmp.sh" && project_tmp "$1")" || tmp_root=""
  git -C "$1" worktree list --porcelain 2>/dev/null | sed -n 's/^worktree //p' \
    | grep -Ev '/rota-(train|ci)-[^/]+/tree$' | while IFS= read -r path; do
      if [ -n "$tmp_root" ]; then
        case "$path" in "$tmp_root"/slots/*/*) continue ;; esac
      fi
      printf '%s\n' "$path"
    done | sort
}

# worktree_guard_check <before-file> <repo>: fail, naming the difference, when the
# repo's worktree list is not what worktree_snapshot recorded in <before-file>.
worktree_guard_check() {
  local now d
  now="$(mktemp)" || return 1
  worktree_snapshot "$2" > "$now"
  if d="$(diff "$1" "$now")"; then rm -f "$now"; return 0; fi
  rm -f "$now"
  printf 'error: the run changed the worktrees of %s (< before, > after):\n%s\n' "$2" "$d" >&2
  return 1
}

# repo_config_snapshot <repo>: the repo's local user.* git config, one key=value
# per line (branch.* and remote.* change legitimately while workers run). Linked worktrees share it, so a fixture that writes an identity here
# makes every slot commit as that identity (#3133).
repo_config_snapshot() {
  git -C "$1" config --local --list 2>/dev/null | { grep -E '^user\.' || true; } | sort
}

# repo_config_guard_check <before-file> <repo>: fail, naming the difference, when
# the repo's local config is not what repo_config_snapshot recorded.
repo_config_guard_check() {
  local now d
  now="$(mktemp)" || return 1
  repo_config_snapshot "$2" > "$now"
  if d="$(diff "$1" "$now")"; then rm -f "$now"; return 0; fi
  rm -f "$now"
  printf 'error: the run changed the local git config of %s (< before, > after):\n%s\n' "$2" "$d" >&2
  return 1
}
