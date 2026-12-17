#!/usr/bin/env bash
# The CLIs no test tier may reach for real: smoke (test/runner.sh) and e2e
# (test/e2e/run.sh) each put a stand-in for every name here first on PATH, so a
# call exits 99 instead of touching a live host, forge or agent. One list, one place.
POISON_CLIS="gh glab herdr tmux codex"
