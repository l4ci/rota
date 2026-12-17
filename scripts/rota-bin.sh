#!/usr/bin/env bash
# Prints the path of a rota binary for skill checks. ROTA_BIN wins untouched;
# else this checkout's ./cmd/rota is built into <out-dir> (the caller owns and
# removes it; a fresh temp dir when omitted) and <out-dir>/rota is printed.
# The one place that holds the build, so the validator, the Codex builder, the
# Go tests and the shell suites (test/lib.sh build_rota, test/e2e/run.sh,
# test/grep-gate.sh) share one recipe: -tags rotatest, so the tracker retry
# pauses and bulk-migrate pacing read their zeroing env, and the VERSION file
# stamped in, so version-drift checks see a matching install.
set -euo pipefail
if [ -n "${ROTA_BIN:-}" ]; then
  printf '%s\n' "$ROTA_BIN"
  exit 0
fi
root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-$(mktemp -d)}
ldflags=()
if [ -r "$root/VERSION" ]; then
  ldflags=(-ldflags "-X github.com/l4ci/rota/internal/version.Version=$(tr -d '[:space:]' < "$root/VERSION")")
fi
(cd "$root" && go build -tags rotatest ${ldflags[@]+"${ldflags[@]}"} -o "$out/rota" ./cmd/rota) >&2
printf '%s\n' "$out/rota"
