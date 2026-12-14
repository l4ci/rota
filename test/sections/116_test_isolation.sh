echo "test isolation: env scrub and worktree guard (#320)"
# test/lib/isolate.sh is what test/runner.sh and test/gate.sh use so no check can
# reach a live round's host, ssh-agent, home or worktrees. Each case runs in its
# own bash so the scrub does not leak into the runner's environment.

ISO="$TESTDIR/lib/isolate.sh"
IS="$(mktemp -d "$TMP/isolate.XXXXXX")"

# isolate_env drops host and ssh identity, and pins home and XDG under <dir>.
OUT=$(env HOME=/real/home XDG_CONFIG_HOME=/real/xdg HERDR_ENV=1 HERDR_PANE_ID=w1:p1 TMUX=/s,1,0 TMUX_PANE=%1 \
  SSH_AUTH_SOCK=/real/agent SSH_AGENT_PID=42 bash -c '. "$1"; isolate_env "$2"
  echo "herdr=${HERDR_ENV:-} pane=${HERDR_PANE_ID:-} tmux=${TMUX:-} tp=${TMUX_PANE:-} sock=${SSH_AUTH_SOCK:-} pid=${SSH_AGENT_PID:-}"
  echo "home=$HOME cfg=$XDG_CONFIG_HOME cache=$XDG_CACHE_HOME data=$XDG_DATA_HOME state=$XDG_STATE_HOME"' _ "$ISO" "$IS/env") \
  || fail "isolate_env failed"
[ "$(sed -n 1p <<<"$OUT")" = "herdr= pane= tmux= tp= sock= pid=" ] || fail "isolate_env left host or ssh state set: $OUT"
case "$(sed -n 2p <<<"$OUT")" in
  "home=$IS/env/home cfg=$IS/env/xdg/config cache=$IS/env/xdg/cache data=$IS/env/xdg/data state=$IS/env/xdg/state") ;;
  *) fail "isolate_env did not pin HOME/XDG under the dir: $OUT" ;;
esac
[ -d "$IS/env/home" ] || fail "isolate_env did not create the pinned home"
pass "isolate_env strips HERDR_*/TMUX*/ssh-agent state and pins HOME/XDG"

# Hostile parent Git config (absolute GIT_CONFIG_GLOBAL/SYSTEM beat HOME) must not reach fixture Git children,
# and a config chosen after isolation still applies (#5271).
HC="$IS/hostile.gitconfig"
printf '[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = /bin/false\n' > "$HC"
HR="$IS/hostile-repo"; git init -q "$HR"
env GIT_CONFIG_GLOBAL="$HC" GIT_CONFIG_SYSTEM="$HC" bash -c '. "$1"; isolate_env "$2"
  git -C "$3" -c user.email=t@t -c user.name=t commit -q --allow-empty -m seed' _ "$ISO" "$IS/hostile-env" "$HR" \
  || fail "isolate_env left hostile global/system git config active: seed commit failed"
printf '[user]\n\tname = scratch\n' > "$IS/scratch.gitconfig"
[ "$(env GIT_CONFIG_GLOBAL="$HC" bash -c '. "$1"; isolate_env "$2"; GIT_CONFIG_GLOBAL="$3" git config --global user.name' _ "$ISO" "$IS/hostile-env2" "$IS/scratch.gitconfig")" = scratch ] \
  || fail "a git config chosen after isolate_env was not honoured"
pass "isolate_env neutralizes hostile global/system git config and keeps later overrides"

# The worktree guard fails when the repo's worktree list changes, and only then.
GR="$IS/repo [guard]"; git init -q "$GR"
git -C "$GR" -c user.email=t@t -c user.name=t commit -q --allow-empty -m seed
git -C "$GR" worktree add -q -b park/ben "$GR/.worktrees/ben"
guard() { bash -c '. "$1"; worktree_guard_check "$2" "$3"' _ "$ISO" "$@"; }
bash -c '. "$1"; worktree_snapshot "$2"' _ "$ISO" "$GR" > "$IS/before" || fail "worktree_snapshot failed"
guard "$IS/before" "$GR" >/dev/null 2>&1 || fail "worktree guard flagged an unchanged repo"
git -C "$GR" worktree add -q -b park/nia "$GR/.worktrees/nia"
if guard "$IS/before" "$GR" >/dev/null 2>&1; then fail "worktree guard missed an added worktree"; fi
git -C "$GR" worktree remove --force "$GR/.worktrees/nia"
guard "$IS/before" "$GR" >/dev/null 2>&1 || fail "worktree guard flagged a restored repo"
git -C "$GR" worktree remove --force "$GR/.worktrees/ben"
if guard "$IS/before" "$GR" >/dev/null 2>&1; then fail "worktree guard missed a removed worktree"; fi
pass "worktree guard fails on an added or removed worktree and passes when unchanged"

# rota's own scratch trees (a train's, a CI verify's) come and go beside a run without tripping it (#427).
bash -c '. "$1"; worktree_snapshot "$2"' _ "$ISO" "$GR" > "$IS/before" || fail "worktree_snapshot failed"
mkdir -p "$IS/rota-train-abc123" "$IS/rota-ci-def456"
git -C "$GR" worktree add -q --detach "$IS/rota-train-abc123/tree"
git -C "$GR" worktree add -q --detach "$IS/rota-ci-def456/tree"
guard "$IS/before" "$GR" >/dev/null 2>&1 || fail "worktree guard flagged rota's own scratch trees"
git -C "$GR" worktree add -q --detach "$IS/other-scratch"
if guard "$IS/before" "$GR" >/dev/null 2>&1; then fail "worktree guard missed a foreign worktree beside the scratch trees"; fi
git -C "$GR" worktree remove --force "$IS/other-scratch"
git -C "$GR" worktree remove --force "$IS/rota-train-abc123/tree"
git -C "$GR" worktree remove --force "$IS/rota-ci-def456/tree"
pass "worktree guard ignores rota's scratch trees and still flags any other worktree"

# A worker's scratch worktree shares the main checkout's git dir, even when
# the guard runs from a linked gate tree (#5460). Resolve the project temp
# root with the harness helper; the run's TMPDIR is unrelated to that root.
mkdir -p "$GR/.rota"
PT="$(bash -c '. "$1"; project_tmp "$2"' _ "$TESTDIR/lib/project-tmp.sh" "$GR")" \
  || fail "project_tmp failed"
git -C "$GR" worktree add -q --detach "$IS/gate-tree"
bash -c '. "$1"; worktree_snapshot "$2"' _ "$ISO" "$IS/gate-tree" > "$IS/before" \
  || fail "worktree_snapshot from a linked tree failed"
git -C "$GR" worktree add -q --detach "$PT/slots/nia/relay-base"
guard "$IS/before" "$IS/gate-tree" >/dev/null 2>&1 \
  || fail "worktree guard flagged an added worker scratch tree"
bash -c '. "$1"; worktree_snapshot "$2"' _ "$ISO" "$IS/gate-tree" > "$IS/during" \
  || fail "worktree_snapshot with a worker scratch tree failed"
git -C "$GR" worktree remove --force "$PT/slots/nia/relay-base"
guard "$IS/during" "$IS/gate-tree" >/dev/null 2>&1 \
  || fail "worktree guard flagged a removed worker scratch tree"
pass "worktree guard ignores added and removed worker scratch trees from a linked checkout"

# Only descendants of the actual slots/<slot>/ directory are exempt. A temp
# tree beside slots, a similarly named directory or a lookalike elsewhere is
# still a leak, as is removing one of those trees during the run.
for foreign in "$PT/other-scratch" "$PT/slots-near/nia/tree" "$IS/slots/nia/tree"; do
  git -C "$GR" worktree add -q --detach "$foreign"
  if guard "$IS/before" "$IS/gate-tree" >/dev/null 2>&1; then
    fail "worktree guard missed an added foreign worktree: $foreign"
  fi
  bash -c '. "$1"; worktree_snapshot "$2"' _ "$ISO" "$IS/gate-tree" > "$IS/foreign" \
    || fail "worktree_snapshot with a foreign tree failed"
  git -C "$GR" worktree remove --force "$foreign"
  if guard "$IS/foreign" "$IS/gate-tree" >/dev/null 2>&1; then
    fail "worktree guard missed a removed foreign worktree: $foreign"
  fi
done
guard "$IS/before" "$IS/gate-tree" >/dev/null 2>&1 || fail "worktree guard flagged the restored repo"
pass "worktree guard still flags added and removed worktrees outside the worker scratch directories"
