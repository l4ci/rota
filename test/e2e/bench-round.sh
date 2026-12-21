#!/usr/bin/env bash
# Compare two prebuilt binaries on a round wait with the last worker done.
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
import statistics
import subprocess
import sys
import time

before, after, samples, root, count, url = sys.argv[1:]
registry = Path(root) / ".rota/workers.json"
initial = registry.read_bytes()
log = Path(os.environ["FAKE_TMUX"]) / "log"
last = "w" + count
times, calls = [[], []], [[], []]
for pair in range(int(samples) + 1):
    for index in (0, 1) if pair % 2 else (1, 0):
        registry.write_bytes(initial)
        log.write_text("")
        cmd = [(before, after)[index], "--json", "round", "wait", "--settle", "0", "--timeout", "20"]
        start = time.perf_counter_ns()
        result = subprocess.run(cmd, cwd=root, stdout=subprocess.PIPE, timeout=30)
        elapsed = (time.perf_counter_ns() - start) / 1e6
        if result.returncode:
            sys.exit(f"{cmd[0]} exited {result.returncode}: {result.stdout!r}")
        data = json.loads(result.stdout)["data"]
        if (data["slot"], data["state"], data["evidence"]) != (last, "done", url):
            sys.exit(f"{cmd[0]} returned the wrong completion: {data}")
        slots = {s["name"]: s for s in json.loads(registry.read_bytes())["slots"]}
        if slots[last]["state"] != "done" or slots[last]["pr"] != url:
            sys.exit(f"{cmd[0]} recorded the wrong completion: {slots[last]}")
        commands = log.read_text().splitlines()
        if not commands:
            sys.exit(f"{cmd[0]} never called the tmux fixture")
        if pair:
            times[index].append(elapsed)
            calls[index].append(len(commands))

medians = list(map(statistics.median, times))
print(f"slots={count}, samples per binary={samples}, {medians[0] / medians[1]:.2f}x median speedup")
for index, name in enumerate(("before", "after")):
    p95 = sorted(times[index])[math.ceil(0.95 * len(times[index])) - 1]
    counts = sorted(set(calls[index]))
    print(f"  {name:6}  median {medians[index]:7.2f} ms  p95 {p95:7.2f} ms  tmux calls/run {counts}")
PY
done
