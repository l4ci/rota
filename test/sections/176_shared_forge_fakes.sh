echo "shared fakes: gh rejects an unknown call, forge_state seeds the gate's PR, tmux kill_fails (#2826)"
# The gate sections share test/fakes/gh and test/fakes/tmux instead of heredocing stubs. A
# stub that answers every call hides a wrong one; the shared fake must refuse what it does
# not know.
. "$TESTDIR/lib/forge_state.sh"
TMP_SF="$(mktemp -d "$TMP/sf.XXXXXX")"
sfgh() { FAKE_TRACKER_DB="$TMP_SF/db.json" bash "$TESTDIR/fakes/gh" "$@"; }

forge_state "$TMP_SF/db.json" "$(printf 'b%.0s' {1..40})" "Closes #5" '"risk:high"' 5 5
rc=0; OUT=$(sfgh repo view 2>&1) || rc=$?
[ "$rc" = "2" ] && case "$OUT" in *"unsupported: repo view"*) ;; *) false ;; esac \
  || fail "gh must reject an unknown call with exit 2 and name it: rc=$rc $OUT"
rc=0; OUT=$(sfgh pr view 99 --json headRefName 2>&1) || rc=$?
[ "$rc" != "0" ] || fail "gh pr view of a PR the store lacks must fail: $OUT"

OUT=$(sfgh pr view 7 --json headRefName,body) || fail "pr view of the seeded PR failed"
[ "$(jget headRefName <<<"$OUT")" = "ben/5-thing" ] || fail "seeded PR head: $OUT"
case "$(jget body <<<"$OUT")" in *"Closes #5"*"## Assumptions"*"## Rulings"*) ;; *) fail "seeded body lacks the closing line or decision headings: $OUT" ;; esac
OUT=$(sfgh issue view 5 --json labels) || fail "issue view of the seeded issue failed"
case "$OUT" in *'"risk:high"'*) ;; *) false ;; esac || fail "seeded issue labels: $OUT"
OUT=$(sfgh api repos/o/r/pulls/7/comments) || fail "api pulls comments failed"
[ "$OUT" = "[]" ] || fail "a PR with no inline review comments should list []: $OUT"
pass "gh fake rejects an unknown call; forge_state seeds the PR, its issue and the pulls routes"

FK="$TMP_SF/tmux"; mkdir -p "$FK"; SNAP="$TMP_SF/snapshot"
tm() { FAKE_TMUX="$FK" FAKE_TMUX_SNAPSHOT="$SNAP" bash "$TESTDIR/fakes/tmux" "$@"; }
# Both public listings (PID and snapshot) must agree on window membership.
seed_windows() {
  printf 'w1 4194001\nw2 4194001\nw10 4194001\n' > "$FK/windows"
  printf 'rota:w1\t/scratch/w1\nrota:w2\t/scratch/w2\nrota:w10\t/scratch/w10\n' > "$SNAP"
}
listing() { # pid|snap -> window names, one per line
  case "$1" in
    pid)  tm list-windows -t rota -F '#{window_name} #{pane_pid}' | awk '{print $1}' ;;
    snap) tm list-windows -a -F '#{session_name}:#{window_name}	#{pane_current_path}' | cut -f1 | sed 's/^[^:]*://' ;;
  esac
}
for target in rota:w1 '=rota:=w1'; do
  seed_windows
  touch "$FK/kill_fails"; tm kill-window -t "$target"
  [ "$(listing pid | tr '\n' ' ')" = "w1 w2 w10 " ] || fail "kill_fails must leave every window in the PID listing: $(listing pid)"
  [ "$(listing snap | tr '\n' ' ')" = "w1 w2 w10 " ] || fail "kill_fails must leave every window in the snapshot: $(listing snap)"
  rm -f "$FK/kill_fails"; tm kill-window -t "$target"
  [ "$(listing pid | tr '\n' ' ')" = "w2 w10 " ] || fail "kill-window must keep only w2 and w10 in the PID listing: $(listing pid)"
  [ "$(listing snap | tr '\n' ' ')" = "w2 w10 " ] || fail "kill-window must remove w1 from the snapshot too and keep w2 and w10: $(listing snap)"
done
seed_windows; STUB_SLOT_OUT=$(FAKE_TMUX="$FK" FAKE_TMUX_SNAPSHOT="$SNAP" bash "$TESTDIR/fakes/stub_worker" exit w1 2>&1) || fail "stub_worker exit failed: $STUB_SLOT_OUT"
[ "$(listing pid | tr '\n' ' ')" = "$(listing snap | tr '\n' ' ')" ] || fail "the exit cue must leave both listings in agreement: $(listing pid) / $(listing snap)"
[ "$(listing snap | tr '\n' ' ')" = "w2 w10 " ] || fail "the exit cue must remove only w1: $(listing snap)"
rm -f "$SNAP"; seed_windows; rm -f "$SNAP"; tm kill-window -t '=rota:=w1' || fail "kill-window without snapshot state must still succeed"
[ "$(listing pid | tr '\n' ' ')" = "w2 w10 " ] || fail "kill-window without a snapshot file must still drop w1: $(listing pid)"
echo "worker pane" > "$FK/pane.w1"; touch "$FK/frozen.w1"
OUT=$(tm capture-pane -pJ -t '=rota:=w1') || fail "exact target capture failed"
[ "$OUT" = "worker pane" ] || fail "exact target lost its per-window pane: $OUT"
pass "tmux fake accepts bare and exact window targets for close and capture"
rm -rf "${TMP_SF:?}"
