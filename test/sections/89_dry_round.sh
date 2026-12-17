echo "dry round: rota-orchestrate's verbs in the skill's order on a fixture repo (#63)"
# #63 acceptance: "a dry round on a fixture repo runs end to end using only the
# new skill and rota". A shell script cannot be the skill, so this section runs
# the verbs in the order skills/rota-orchestrate/SKILL.md describes (doctor, start,
# candidates, assign, wait, status/reconcile, gate with an escalated approval,
# wind-down, reap). The lint that every `rota <group> <verb>` the skill and
# docs/usage/parallel-rounds.md name exists is test/doclint.sh. Everything runs against FAKES: herdr
# is test/fakes/herdr (behind a wrapper that adds --version and `api snapshot`),
# gh is test/fakes/gh (issue and PR threads) with `pr view|merge` routed to
# test/fakes/fake_forge.py (one PR over a real bare origin). Nothing reaches a
# real forge, herdr or tmux. The section number is provisional.
#
# No ROTA_TEST_ROUND_EVENTS replay hook exists in this tree, and `round wait` on
# herdr always subscribes on HERDR_SOCKET_PATH, so step 5 needs a socket: a
# minimal fake server (same protocol as section 81's, which keeps its own inline)
# flips the slot to done and sends the one status event.

TMP_DY="$(mktemp -d)"
SRV=""
trap 'kill "$SRV" 2>/dev/null || true; rm -rf "${TMP_DY:?}"' EXIT
FK="$TMP_DY/fake"
mkdir -p "$FK/bin" "$FK/herdr" "$FK/doctor"

# ── fakes ───────────────────────────────────────────────────────────────────
# herdr: test/fakes/herdr. `api snapshot` prints $FK/herdr/snapshot.json.
cp "$TESTDIR/fakes/herdr" "$FK/bin/herdr"
# gh: not a stub (#2826). This shim only routes between two shared fakes. pr view|merge go to the one-PR forge fake (real git underneath), the rest
# (issue and PR threads, pr create) to the tracker fake.
cat > "$FK/bin/gh" <<SH
#!/usr/bin/env bash
case "\$1 \$2" in
  "pr view"|"pr merge") FORGE_TOOL=gh exec python3 "$TESTDIR/fakes/fake_forge.py" "\$@" ;;
esac
exec bash "$TESTDIR/fakes/gh" "\$@"
SH
chmod +x "$FK/bin/herdr" "$FK/bin/gh"
: > "$FK/herdr/pane.txt"

# doctor's tool lookup: its own PATH, so only these fakes (and real git) exist.
ln -s "$(type -P git)" "$FK/doctor/git"; printf '#!/bin/sh\nexit 0\n' > "$FK/doctor/jq"; chmod +x "$FK/doctor/jq"
# The bare origin names no forge, so doctor (a reader) assumes github and asks gh (#889).
printf '#!/bin/sh\nexit 0\n' > "$FK/doctor/gh"; chmod +x "$FK/doctor/gh"
# Doctor's PATH holds only these fakes, so the shared fake gets a bash to run on.
cp "$TESTDIR/fakes/herdr" "$FK/doctor/herdr"; chmod +x "$FK/doctor/herdr"
ln -s "$(command -v bash)" "$FK/doctor/bash"
mkdir -p "$TMP_DY/acct"
echo '{"claudeAiOauth":{"accessToken":"t"}}' > "$TMP_DY/acct/.credentials.json"
: > "$TMP_DY/acct/.fake-herdr-codex"  # the fake reports the codex integration as current

# ── fixture repo: bare origin, project clone, one milestone, one item ──────
# The standing brief `round assign` hands over by pointer: assign refuses
# ("brief missing") without it, so the fixture carries the real one.
WORKER_CONTRACT="$REPO/skills/references/worker-contract.md"
ORIGIN="$TMP_DY/origin.git"
DY="$TMP_DY/proj"
git init -q --bare -b main "$ORIGIN"
git clone -q "$ORIGIN" "$DY" 2>/dev/null
(
  cd "$DY" && git checkout -q -b main 2>/dev/null
  git -C "$DY" config user.email t@t && git -C "$DY" config user.name t
  mkdir -p .rota/milestones skills/references
  printf '.rota/\n.worktrees/\n' > .gitignore
  cp "$WORKER_CONTRACT" skills/references/worker-contract.md
  printf '# TODO\n\n## Bugs\n\n## Features\n\n## Tasks\n\n## Completed\n' > .rota/BACKLOG.md
  printf -- '---\nid: M01\ntitle: "m"\nstatus: active\ndepends: []\n---\n' > .rota/milestones/M01.md
  # Doctor runs on the config a fresh herdr project has: one account, herdr dispatch.
  printf '{"ship":{"review":"none"},"round":{"dispatch":"herdr","accounts":[{"name":"a","configDir":"%s"}]},"test":{"full":["true"]}}\n' "$TMP_DY/acct" > .rota/config.json
  git add .gitignore skills && git commit -q -m seed && git push -q origin main
) || fail "dry round: fixture repo setup failed"

# dy <cmd...> runs in the project with the fakes first on PATH; dyj is rota --json
# with stderr dropped. DYHOLD is the lease holder: this shell, which outlives
# every call.
DYHOLD=$$
dy() {
  ( cd "$DY" && env PATH="$FK/bin:$PATH" FAKE_HERDR="$FK/herdr" FAKE_TRACKER_DB="$TMP_DY/gh.json" \
      FORGE_DB="$TMP_DY/forge.json" FORGE_LOG="$TMP_DY/forge.log" ROTA_GATE_SHA_WAIT=0 \
      HERDR_ENV=1 HERDR_WORKSPACE_ID=w9 HERDR_SOCKET_PATH="$FK/herdr.sock" "$@" )
}
dyj() { dy "$ROTA_BIN" --json "$@" 2>/dev/null; }
[ "$(dy bash -c "command -v gh")" = "$FK/bin/gh" ] || fail "dry round: gh must resolve to the fake, got $(dy bash -c "command -v gh")"
[ "$(dy bash -c "command -v herdr")" = "$FK/bin/herdr" ] || fail "dry round: herdr must resolve to the fake"

# ── 1. doctor ───────────────────────────────────────────────────────────────
rc=0; OUT="$(ROTA_TEST_DOCTOR_PATH="$FK/doctor" FAKE_HERDR="$FK/herdr" CODEX_HOME="$TMP_DY/acct" CLAUDE_CONFIG_DIR="$TMP_DY/acct" "$ROTA_BIN" --json -C "$DY" doctor 2>/dev/null)" || rc=$?
[ "$rc" = "0" ] || fail "dry round: doctor should pass on the fixture, got $rc: $OUT"
[ "$(jget data.ok <<<"$OUT")" = "true" ] || fail "dry round: doctor data.ok: $OUT"
[ "$(jget data.checks[2].name <<<"$OUT")" = "host" ] && [ "$(jget data.checks[2].status <<<"$OUT")" = "pass" ] || fail "dry round: doctor host check: $OUT"
# A failing check carries its hint and flips the exit code (the skill: fix every fail first).
rm "$FK/doctor/herdr"
rc=0; OUT="$(ROTA_TEST_DOCTOR_PATH="$FK/doctor" "$ROTA_BIN" --json -C "$DY" doctor 2>/dev/null)" || rc=$?
[ "$rc" = "1" ] && [ "$(jget data.ok <<<"$OUT")" = "false" ] || fail "dry round: doctor without herdr should exit 1: rc=$rc $OUT"
pass "doctor: healthy on the fixture, exit 1 and ok false once herdr is gone"

# ── 2. start ────────────────────────────────────────────────────────────────
# The issue goes in before start so start lists it; the config now also names the
# forge and the merge policy the later steps need.
printf '{"round":{"dispatch":"herdr","accounts":[{"name":"a","configDir":"%s"}]},"test":{"full":["true"]},"forge":{"provider":"github"},"issues":{},"autonomy":{"level":"auto"},"ship":{"mergeApproval":"all","review":"none"}}\n' "$TMP_DY/acct" > "$DY/.rota/config.json"
dyj item create --kind features --title First --milestone M01 --body-file - <<<$'## Out of scope\nnothing noted\n\n## Acceptance\n- [ ] works\nTouches internal/a.go\n\n## Touches\n- POST /items' >/dev/null \
  || fail "dry round: item create failed"
printf '{"id":"cli","result":{"snapshot":{"agents":[]}}}\n' > "$FK/herdr/snapshot.json"
rc=0; OUT="$(dyj round start --holder-pid "$DYHOLD" --slots 1)" || rc=$?
[ "$rc" = "0" ] || fail "dry round: start exit $rc: $OUT"
[ "$(jget data.round <<<"$OUT")" = "1" ] || fail "dry round: first start is round 1: $OUT"
[ "$(jget data.slots[0].name <<<"$OUT")" = "ben" ] && [ "$(jget data.slots[0].branch <<<"$OUT")" = "park/ben" ] || fail "dry round: slot ben on park/ben: $OUT"
[ "$(jget data.lease.state <<<"$OUT")" = "live" ] || fail "dry round: start should hold a live lease: $OUT"
[ "$(jget data.drift <<<"$OUT")" = "0" ] || fail "dry round: a fresh round has no drift: $OUT"
[ "$(jget data.candidates[0].id <<<"$OUT")" = "F01" ] || fail "dry round: start lists F01: $OUT"
[ -d "$DY/.worktrees/ben" ] || fail "dry round: slot worktree missing"
pass "start: lease held, slot ben parked, drift 0, F01 listed"

# ── 3. candidates ───────────────────────────────────────────────────────────
OUT="$(dyj round candidates)" || vfail
[ "$(jget data.candidates[0].id <<<"$OUT")" = "F01" ] && [ "$(jget data.candidates[0].ready <<<"$OUT")" = "true" ] || fail "dry round: F01 should be ready: $OUT"
pass "candidates: F01 ready (criteria, dependencies, overlap)"

# ── 4. assign (tier above the default needs a reason) ───────────────────────
rc=0; OUT="$(dyj round assign F01 --check-only --tier heavy --holder-pid "$DYHOLD")" || rc=$?
[ "$rc" = "2" ] || fail "dry round: heavy without --tier-reason should exit 2, got $rc: $OUT"
rc=0; OUT="$(dyj round assign F01 --tier heavy --tier-reason "dry round exercises the heavy path" --holder-pid "$DYHOLD")" || rc=$?
[ "$rc" = "0" ] || fail "dry round: assign exit $rc: $OUT"
# A real session is idle until it has the brief, then works: dispatch waits on a
# booting status, so the fake turns "working" only once assign has delivered it.
echo working > "$FK/herdr/status"
[ "$(jget data.agent <<<"$OUT")" = "ben" ] && [ "$(jget data.branch <<<"$OUT")" = "ben/f01-first" ] || fail "dry round: assign names ben and its branch: $OUT"
[ "$(jget data.tier <<<"$OUT")" = "heavy" ] && [ "$(jget data.tierReason <<<"$OUT")" = "dry round exercises the heavy path" ] || fail "dry round: assign reports tier and reason: $OUT"
[ "$(git -C "$DY/.worktrees/ben" symbolic-ref --short HEAD)" = "ben/f01-first" ] || fail "dry round: assign should cut the slot's branch"
grep -q '^agent start' "$FK/herdr/log" || fail "dry round: assign should have started the worker through herdr: $(cat "$FK/herdr/log")"
OUT="$(dyj round status)" || vfail
[ "$(jget data.slots[0].tier <<<"$OUT")" = "heavy" ] || fail "dry round: status shows the slot tier: $OUT"
pass "assign: tier heavy needs a reason, claims F01, cuts ben/f01-first, dispatches through fake herdr"

# A second issue naming the same declared scope (different files) clashes with the
# slot that holds F01: warned in candidates, still ready under the default round.scopeOverlap.
dyj item create --kind features --title Second --milestone M01 --body-file - <<<$'## Out of scope\nnothing noted\n\n## Acceptance\n- [ ] works\n\n## Touches\n- post /items ' >/dev/null \
  || fail "dry round: second item create failed"
OUT="$(dyj round candidates || true)"
case "$OUT" in *'"scopes":["post /items"]'*|*'"scopes": ["post /items"]'*) ;; *) fail "dry round: candidates should report the shared scope post /items: $OUT" ;; esac
[ "$(jget data.candidates[0].ready <<<"$OUT")" = "true" ] || fail "dry round: a warned scope clash keeps the item ready: $OUT"
OUT="$(dy "$ROTA_BIN" round candidates 2>/dev/null || true)"
case "$OUT" in *"overlaps #"*"(ben): scopes post /items"*) ;; *) fail "dry round: candidates text should name the scope clash: $OUT" ;; esac
pass "candidates: a shared ## Touches scope is reported against the holder and only warns"

# The worker's side, simulated with plain git and the fake forge: it commits,
# pushes, opens a PR on the fake forge and prints ROTA-DONE. Nothing here is a rota
# verb the orchestrator calls.
(
  cd "$DY/.worktrees/ben" && echo work > work.txt && git add work.txt \
    && git -c user.email=t@t -c user.name=t commit -q -m "F01: do the thing" && git push -q origin ben/f01-first
) || fail "dry round: simulated worker push failed"
PRURL="$(dy gh pr create --title "F01 First" --body "## Approvals
none" --base main --head ben/f01-first)"
PRN="${PRURL##*/}"
python3 - "$TMP_DY/forge.json" "$ORIGIN" "$(git -C "$DY/.worktrees/ben" rev-parse HEAD)" <<'PY' || fail "dry round: could not seed the fake forge"
import json, sys
json.dump({"origin": sys.argv[2], "head": "ben/f01-first", "sha": sys.argv[3], "base": "main",
           "state": "OPEN", "merge": "", "body": "## Approvals\nnone\n## Assumptions\nNone\n\n## Rulings\nNone\n"}, open(sys.argv[1], "w"))
PY
: > "$TMP_DY/forge.log"
# The host still reports ben working; the socket server flips it to done one
# second after the subscription and sends the event.
printf '{"id":"cli","result":{"snapshot":{"agents":[{"agent":"claude","agent_status":"done","cwd":"%s/.worktrees/ben","name":"ben","tab_id":"w9:t7"}]}}}\n' "$DY" > "$FK/herdr/snapshot.json"
cat > "$FK/server.py" <<'PY'
import json, os, socket, sys, time
sock, herdr, pr = sys.argv[1], sys.argv[2], sys.argv[3]
srv = socket.socket(socket.AF_UNIX); srv.bind(sock); srv.listen(4)
held = []
while True:
    c, _ = srv.accept()
    held.append(c)
    req = json.loads(c.makefile().readline())
    c.sendall(b'{"id":"%s","result":{"type":"subscription_started"}}\n' % req["id"].encode())
    time.sleep(1)
    open(os.path.join(herdr, "pane.txt"), "w").write("ROTA-DONE ben %s\n" % pr)
    open(os.path.join(herdr, "status"), "w").write("done\n")
    pane = req["params"]["subscriptions"][0]["pane_id"]
    try:
        c.sendall((json.dumps({"event": "pane.agent_status_changed", "data": {
            "pane_id": pane, "workspace_id": "w9", "agent_status": "done"}}) + "\n").encode())
    except OSError:
        pass
PY
python3 "$FK/server.py" "$FK/herdr.sock" "$FK/herdr" "$PRURL" >/dev/null 2>&1 &
SRV=$!
for _ in $(seq 50); do [ -S "$FK/herdr.sock" ] && break; sleep 0.1; done
[ -S "$FK/herdr.sock" ] || fail "dry round: fake herdr socket never came up"

# ── 5. wait ─────────────────────────────────────────────────────────────────
rc=0; OUT="$(dyj round wait --settle 0 --timeout 20)" || rc=$?
[ "$rc" = "0" ] || fail "dry round: wait exit $rc: $OUT"
[ "$(jget data.slot <<<"$OUT")" = "ben" ] && [ "$(jget data.state <<<"$OUT")" = "done" ] || fail "dry round: wait should return ben done: $OUT"
case "$(jget data.evidence <<<"$OUT")" in *"/pull/$PRN") ;; *) fail "dry round: wait evidence should carry the PR: $OUT" ;; esac
[ "$(python3 -c 'import json,sys; s=[s for s in json.load(open(sys.argv[1]))["slots"] if s["name"]=="ben"][0]; print(s["state"], (s.get("seen") or "").split("\t")[0], s.get("pr"))' "$DY/.rota/workers.json")" = "done done $PRURL" ] \
  || fail "dry round: wait should record ben done, seen, with the PR (#29): $(cat "$DY/.rota/workers.json")"
[ "$(jget data.source <<<"$OUT")" = "herdr-event" ] || fail "dry round: ben should come back through the event: $OUT"
pass "wait: returns ben as done through the herdr event with the PR as evidence, and records it"

kill "$SRV" 2>/dev/null || true; SRV=""

# worker poll reads the ROTA-DONE line and records the PR on the slot.
dyj worker poll ben >/dev/null || fail "dry round: worker poll failed"
[ "$(python3 -c 'import json,sys; print([s for s in json.load(open(sys.argv[1]))["slots"] if s["name"]=="ben"][0].get("pr"))' "$DY/.rota/workers.json")" = "$PRURL" ] \
  || fail "dry round: worker poll should record the PR on the slot: $(cat "$DY/.rota/workers.json")"

# ── 6. status and reconcile ─────────────────────────────────────────────────
rc=0; OUT="$(dyj round status)" || rc=$?
[ "$rc" = "0" ] && [ "$(jget data.host <<<"$OUT")" = "herdr" ] || fail "dry round: status exit $rc / host: $OUT"
[ "$(jget data.slots[0].name <<<"$OUT")" = "ben" ] && [ "$(jget data.slots[0].hostState <<<"$OUT")" = "done" ] || fail "dry round: status shows ben done on the host: $OUT"
rc=0; OUT="$(dyj round reconcile)" || rc=$?
[ "$rc" = "0" ] && [ "$(jget data.changed <<<"$OUT")" = "false" ] || fail "dry round: reconcile reads only: rc=$rc $OUT"
[ "$(jget data.clean <<<"$OUT")" = "true" ] && [ "$(jget data.drift <<<"$OUT")" = "[]" ] && [ "$(jget data.unavailable <<<"$OUT")" = "[]" ] \
  || fail "dry round: reconcile should be clean with the host and forge reachable: $OUT"
pass "status and reconcile: ben done on the host, clean, no drift, nothing written"

# ── 7. merge under mergeApproval=all: escalate, answer, approve ─────────────
rc=0; OUT="$(dyj worker gate ben --base main --escalate)" || rc=$?
[ "$rc" = "4" ] || fail "dry round: gate under mergeApproval all should exit 4, got $rc: $OUT"
[ "$(jget data.verdict <<<"$OUT")" = "approval-required" ] || fail "dry round: verdict approval-required: $OUT"
[ "$(jget data.escalation.id <<<"$OUT")" = "e1" ] || fail "dry round: the refusal should carry escalation e1: $OUT"
[ "$(jget data.changed <<<"$OUT")" = "false" ] || fail "dry round: a refused gate changes nothing: $OUT"
COMMENTS="$(dy gh api --paginate "repos/o/r/issues/$PRN/comments")" || fail "dry round: could not read approval comments"
grep -q 'Merge approval' <<<"$COMMENTS" || fail "dry round: the approval request should be on the PR thread: $COMMENTS"
# Re-gating reuses the request and refreshes the owned gate report in place.
printf '%s\n' "$COMMENTS" > "$TMP_DY/gate-comments-before.json"
GATE_REPORT_ID="$(python3 - "$TMP_DY/gate-comments-before.json" <<'PYREPORT'
import json, sys
comments = json.load(open(sys.argv[1]))
requests = [c for c in comments if "Merge approval" in c["body"] and "<!-- rota:escalation " in c["body"]]
reports = [c for c in comments if c["body"].startswith("<!-- rota:report gate sha=")]
assert len(requests) == 1 and "<!-- rota:escalation e1 -->" in requests[0]["body"], comments
assert len(reports) == 1 and "Outcome: **approval-required**" in reports[0]["body"], comments
print(reports[0]["id"])
PYREPORT
)" || fail "dry round: expected one approval request and one gate report"
STALE_GATE_REPORT="$(python3 -c 'import json,sys; print(next(c["body"].splitlines()[0] for c in json.load(open(sys.argv[1])) if c["body"].startswith("<!-- rota:report gate sha=")) + "\nstale gate report")' "$TMP_DY/gate-comments-before.json")" || fail "dry round: could not prepare a stale report"
dy gh api -X PATCH "repos/o/r/issues/comments/$GATE_REPORT_ID" -f body="$STALE_GATE_REPORT" >/dev/null || fail "dry round: could not seed the stale gate report"
rc=0; OUT="$(dyj worker gate ben --base main --escalate)" || rc=$?
[ "$rc" = "4" ] && [ "$(jget data.verdict <<<"$OUT")" = "approval-required" ] && [ "$(jget data.escalation.id <<<"$OUT")" = "e1" ] \
  || fail "dry round: re-gating must reuse escalation e1: rc=$rc $OUT"
COMMENTS="$(dy gh api --paginate "repos/o/r/issues/$PRN/comments")" || fail "dry round: could not read re-gated comments"
printf '%s\n' "$COMMENTS" > "$TMP_DY/gate-comments-after.json"
python3 - "$TMP_DY/gate-comments-before.json" "$TMP_DY/gate-comments-after.json" <<'PYREPORT' || fail "dry round: a re-gate must reuse the request and update the gate report in place"
import json, sys
before, after = [json.load(open(path)) for path in sys.argv[1:]]
requests = lambda rows: [c for c in rows if "Merge approval" in c["body"] and "<!-- rota:escalation " in c["body"]]
reports = lambda rows: [c for c in rows if c["body"].startswith("<!-- rota:report gate sha=")]
assert len(after) == len(before), (before, after)
assert {c["id"] for c in after} == {c["id"] for c in before}, (before, after)
assert len(requests(after)) == 1 and requests(after) == requests(before), after
assert len(reports(after)) == 1, after
old, new = reports(before)[0], reports(after)[0]
assert new["id"] == old["id"] and new["body"].splitlines()[0] == old["body"].splitlines()[0], (old, new)
assert "Outcome: **approval-required**" in new["body"] and "stale gate report" not in new["body"], new
print(f"re-gate comments unchanged: total={len(after)}, requests=1, gate reports=1")
PYREPORT
# Not answered yet: held, pending.
rc=0; OUT="$(dyj worker gate ben --base main --approval e1)" || rc=$?
[ "$rc" = "4" ] && [ "$(jget data.blockedBy <<<"$OUT")" = "approval pending" ] || fail "dry round: an unanswered request holds the merge: rc=$rc $OUT"
# The maintainer answers on the thread; escalate check reads it.
dy gh api -X POST "repos/o/r/issues/$PRN/comments" -f body="approve" >/dev/null
rc=0; OUT="$(dyj round escalate check)" || rc=$?
[ "$rc" = "0" ] && [ "$(jget data.answered <<<"$OUT")" = "1" ] || fail "dry round: escalate check should see the answer: rc=$rc $OUT"
[ "$(jget data.escalations[0].answer.body <<<"$OUT")" = "approve" ] || fail "dry round: the stored answer is the reply: $OUT"
rc=0; OUT="$(dyj worker gate ben --base main --approval e1)" || rc=$?
[ "$rc" = "0" ] || fail "dry round: an approved gate should pass, got $rc: $OUT"
[ "$(jget data.verdict <<<"$OUT")" = "pass" ] && [ "$(jget data.changed <<<"$OUT")" = "true" ] || fail "dry round: pass and changed: $OUT"
python3 -c '
import json, sys
line = json.loads(open(sys.argv[1]).read().splitlines()[-1])
sys.exit(0 if line["gate"] == "merge-approval" and line["note"] == "approve" and line["escalation"] == "e1" else 1)' "$DY/.rota/gate-audit.jsonl" \
  || fail "dry round: the audit line should quote the answer and name e1: $(cat "$DY/.rota/gate-audit.jsonl")"
[ "$(git -C "$DY" rev-parse HEAD)" = "$(git -C "$ORIGIN" rev-parse main)" ] || fail "dry round: the merged base should match origin/main"
pass "gate: reuses the approval request, refreshes the report, then merges with the answer in the audit line"

# The landed full gate is reusable only on the exact clean checked-out base.
rc=0; OUT="$(dyj worker verified --base main)" || rc=$?
[ "$rc" = "0" ] && [ "$(jget data.verified <<<"$OUT")" = "true" ] || fail "dry round: verified base should match: $rc $OUT"
printf '\n# dirty verification probe\n' >> "$DY/.gitignore"
rc=0; OUT="$(dyj worker verified --base main)" || rc=$?
[ "$rc" = "3" ] && [ "$(jget data.reason <<<"$OUT")" = "dirty-base" ] || fail "dry round: tracked dirt must miss: $rc $OUT"
git -C "$DY" restore -- .gitignore
rc=0; OUT="$(dyj worker verified --base missing)" || rc=$?
[ "$rc" = "3" ] && [ "$(jget data.verified <<<"$OUT")" = "false" ] || fail "dry round: missing base must miss: $rc $OUT"
pass "worker verified: exact landed full pass matches, tracked dirt and unknown base miss"

# ── 8. wind-down, then reap ─────────────────────────────────────────────────
printf '{"id":"cli","result":{"snapshot":{"agents":[]}}}\n' > "$FK/herdr/snapshot.json"
rc=0; OUT="$(dyj round wind-down --holder-pid "$DYHOLD")" || rc=$?
[ "$rc" = "0" ] || fail "dry round: wind-down exit $rc: $OUT"
[ "$(jget data.verdict <<<"$OUT")" = "clean" ] || fail "dry round: wind-down should be clean: $OUT"
[ "$(jget data.summary.round <<<"$OUT")" = "1" ] || fail "dry round: wind-down --json should carry round 1's summary: $OUT"
# The entries carry the lease's round (1, the round this section started), read
# from the lease in the git common dir rather than a registry field.
ASSIGN_LINE=$(grep -E '"kind": ?"assign"' "$DY/.rota/ledger.jsonl" || true)
grep -qE '"round": ?1[,}]' <<<"$ASSIGN_LINE" || fail "dry round: the assign entry should carry the lease's round 1: $(cat "$DY/.rota/ledger.jsonl")"
[ "$(git -C "$DY/.worktrees/ben" symbolic-ref --short HEAD)" = "park/ben" ] || fail "dry round: wind-down should park ben"
LEASE="$(git -C "$DY" rev-parse --path-format=absolute --git-common-dir)/rota/round-lease.json"
[ ! -f "$LEASE" ] || fail "dry round: wind-down should release the lease"
pass "wind-down: clean, ben parked on park/ben, lease released"

# What is left (the skill: reconcile, then reap): wind-down clears the slot's handle,
# so nothing is left for reconcile to report.
OUT="$(dyj round reconcile)" || vfail
[ "$(jget data.clean <<<"$OUT")" = "true" ] && [ "$(jget data.drift <<<"$OUT")" = "[]" ] && [ "$(jget data.changed <<<"$OUT")" = "false" ] \
  || fail "dry round: reconcile after wind-down should be clean and write nothing: $OUT"
pass "reconcile: clean after wind-down, no dead tab left behind"

rc=0; OUT="$(dyj reap)" || rc=$?
[ "$rc" = "0" ] && [ "$(jget data.changed <<<"$OUT")" = "false" ] || fail "dry round: reap preview exits 0 and changes nothing: rc=$rc $OUT"
KINDS="$(python3 -c 'import json,sys; print(",".join(c["id"] for c in json.load(sys.stdin)["data"]["candidates"]))' <<<"$OUT")"
case ",$KINDS," in *,tab:*|*,worktree:*) fail "dry round: reap lists a live or parked thing: $KINDS" ;; esac
[ -d "$DY/.worktrees/ben" ] || fail "dry round: a reap preview removed the slot"
pass "reap preview: lists no tab or worktree, removes nothing (candidates: ${KINDS:-none})"

trap - EXIT
rm -rf "${TMP_DY:?}"
