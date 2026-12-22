#!/usr/bin/env bash
# Compare two prebuilt binaries on round wait and fresh worker status.
#   bash test/e2e/bench-round.sh /path/to/before /path/to/after [samples]
# Times include CLI startup, simulated tmux processes and registry writes.
# Setup, the settle delay, assertions and a warm-up pair are excluded.
set -euo pipefail

samples=${3:-20}
if [[ $# -lt 2 || $# -gt 3 || ! $samples =~ ^[1-9][0-9]*$ ]]; then
  echo "usage: $0 /absolute/before /absolute/after [samples per binary]" >&2
  exit 2
fi
for binary in "$1" "$2"; do
  [[ $binary = /* && -f $binary && -x $binary ]] || { echo "expected absolute executable path: $binary" >&2; exit 2; }
done

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
source "$here/../lib/project-tmp.sh"
source "$here/../lib/poison.sh"
source "$here/../lib/isolate.sh"
source "$here/lib.sh"
# Keep the fixture's git operations inside its own repository, even under a hook.
git_vars="$(git rev-parse --local-env-vars)"
while IFS= read -r name; do unset "$name"; done <<< "$git_vars"
root="$(project_tmp "$here")"
scratch="$(mktemp -d "$root/bench-round.XXXXXXXX")"
trap 'rm -rf "${scratch:?}"' EXIT
isolate_env "$scratch/iso"
export CLAUDE_CONFIG_DIR="$HOME/.claude" TMPDIR="$scratch"
E2E_FAKES="$here/../fakes"
mkdir "$scratch/poison"
for cli in $POISON_CLIS; do
  printf '#!/bin/sh\necho "unexpected %s call" >&2\nexit 99\n' "$cli" >"$scratch/poison/$cli"
  chmod +x "$scratch/poison/$cli"
done

url=https://github.com/o/r/pull/7
for count in 1 4 8; do
  E2E_TMP="$scratch/$count"
  slots=()
  for ((i=1; i<=count; i++)); do slots+=("w$i"); done
  e2e_fixture "${slots[@]}"
  for ((i=1; i<count; i++)); do stub slow "w$i"; done
  stub "done" "w$count" "$url"

  PATH="$E2E_FK/bin:$scratch/poison:$PATH" FAKE_TMUX="$E2E_FK/tmux" FAKE_TMUX_SNAPSHOT="$E2E_FK/snapshot" \
    python3 - "$1" "$2" "$samples" "$E2E_ROOT" "$count" "$url" <<'PY'
import json
import math
import os
from pathlib import Path
import shutil
import statistics
import subprocess
import sys
import time

before, after, samples, root, count, url = sys.argv[1:]
registry = Path(root) / ".rota/workers.json"
initial = registry.read_bytes()
log = Path(os.environ["FAKE_TMUX"]) / "log"
last = "w" + count


def measure(label, args, snapshot, verify):
    times, calls = [[], []], [[], []]
    for pair in range(int(samples) + 1):
        for index in (0, 1) if pair % 2 else (1, 0):
            registry.write_bytes(snapshot)
            log.write_text("")
            cmd = [(before, after)[index], "--json", "round", *args]
            start = time.perf_counter_ns()
            result = subprocess.run(cmd, cwd=root, capture_output=True, timeout=30)
            elapsed = (time.perf_counter_ns() - start) / 1e6
            if result.returncode:
                sys.exit(f"{cmd} exited {result.returncode}: {result.stdout!r} {result.stderr!r}")
            verify(json.loads(result.stdout)["data"])
            commands = log.read_text().splitlines()
            if not commands:
                sys.exit(f"{cmd[0]} never called the tmux fixture")
            if pair:
                times[index].append(elapsed)
                calls[index].append(len(commands))

    medians = list(map(statistics.median, times))
    print(f"{label}, slots={count}, samples per binary={samples}, {medians[0] / medians[1]:.2f}x median speedup")
    for index, name in enumerate(("before", "after")):
        p95 = sorted(times[index])[math.ceil(0.95 * len(times[index])) - 1]
        counts = sorted(set(calls[index]))
        print(f"  {name:6}  median {medians[index]:7.2f} ms  p95 {p95:7.2f} ms  tmux calls/run {counts}")


def verify_wait(data):
    if (data["slot"], data["state"], data["evidence"]) != (last, "done", url):
        sys.exit(f"wrong completion: {data}")
    slots = {s["name"]: s for s in json.loads(registry.read_bytes())["slots"]}
    if slots[last]["state"] != "done" or slots[last]["pr"] != url:
        sys.exit(f"wrong recorded completion: {slots[last]}")


measure("wait", ["wait", "--settle", "0", "--timeout", "20"], initial, verify_wait)

# Compare the same registry with recent heartbeats on every worker. Count
# actual Git invocations in a separate pass so the wrapper adds no timed cost.
fresh = json.loads(initial)
for slot in fresh["slots"]:
    slot["heartbeatAt"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
snapshot = json.dumps(fresh).encode()
counter = registry.parent / "counter"
counter.mkdir()
git_log = counter / "calls"
wrapper = counter / "git"
wrapper.write_text('#!/bin/sh\necho git >>"$GIT_LOG_FILE"\nexec "$REAL_GIT_BIN" "$@"\n')
wrapper.chmod(0o755)
env = dict(os.environ, GIT_LOG_FILE=str(git_log), REAL_GIT_BIN=shutil.which("git"),
           PATH=str(counter) + os.pathsep + os.environ["PATH"])
counts = []
expected = None


def verify_status(data):
    if data != expected or len(data["slots"]) != int(count) or data["needsYou"]:
        sys.exit(f"unexpected status: {data}, expected {expected}")


for binary in (before, after):
    registry.write_bytes(snapshot)
    git_log.write_text("")
    result = subprocess.run([binary, "--json", "round", "status"], cwd=root, env=env,
                            capture_output=True, timeout=30, check=True)
    data = json.loads(result.stdout)["data"]
    if expected is None:
        expected = data
    verify_status(data)
    calls = git_log.read_text().splitlines()
    if not calls:
        sys.exit(f"{binary} produced no Git trace during status")
    counts.append(len(calls))

measure("status", ["status"], snapshot, verify_status)
print(f"  git calls/run  before {counts[0]}, after {counts[1]}")
PY
done
