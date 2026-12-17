# Machine-wide gate lock, sourced by test/gate.sh and smoke section 107.
# The lock is a symlink whose target is the owner pid: ln -s is atomic and
# creates the owner record in the same step, so a gate killed mid-acquire can
# never leave a lock with no pid (macOS has no flock; mkdir + pid-write had that gap).

gate_lock_owner() { readlink "$1" 2>/dev/null || true; }

# Serialize stale removers with a kernel lock (Python is already a gate
# dependency; fcntl.flock works on Linux and macOS). Keep the guard inode:
# unlinking it could let waiters lock different files under the same name.
# The kernel releases this guard even if a recovery process is killed.
gate_lock_reap() {
  python3 - "$1" <<'PY'
import fcntl
import os
import sys

lock = sys.argv[1]
try:
    guard = open(lock + ".guard", "a")
except OSError:
    # Guard not ours to open (another user's file in a shared sticky /tmp).
    # We cannot serialize, and a lock whose guard we cannot touch is not ours to
    # remove: report a dead owner as unremovable (2), anything else as 1.
    try:
        owner = int(os.readlink(lock))
        os.kill(owner, 0)
    except FileNotFoundError:
        sys.exit(0)
    except ProcessLookupError:
        sys.exit(2)
    except (OSError, ValueError):
        sys.exit(1)
    sys.exit(1)
with guard:
    fcntl.flock(guard, fcntl.LOCK_EX)
    try:
        owner = int(os.readlink(lock))
    except FileNotFoundError:
        sys.exit(0)
    except ValueError:
        sys.exit(1)
    if owner <= 0:
        sys.exit(1)
    try:
        os.kill(owner, 0)
    except PermissionError:
        sys.exit(1)  # An inaccessible process is still alive.
    except ProcessLookupError:
        # No other reaper can remove this dead owner's symlink while we hold
        # the guard. A new owner cannot acquire until this unlink completes.
        try:
            os.unlink(lock)
        except FileNotFoundError:
            pass
        except OSError:
            sys.exit(2)  # Stale but not ours to remove (e.g. another user's, in sticky /tmp).
    else:
        sys.exit(1)
PY
}

# gate_lock_reap exits 0 when the lock is gone, 1 when the owner may be alive or
# the record is unreadable, 2 when the owner is dead but the lock cannot be unlinked.
# gate_lock_acquire <lock> [poll-seconds]: block until this shell ($$) owns it.
# Returns 1 at once (no wait) when a dead owner's lock cannot be removed.
gate_lock_acquire() {
  local lock="$1" poll="${2:-2}" waited=0 owner
  until ln -s "$$" "$lock" 2>/dev/null; do
    owner="$(gate_lock_owner "$lock")"
    if [ -n "$owner" ] && ! kill -0 "$owner" 2>/dev/null; then
      # The observation above may be stale itself. Re-read and check the
      # current owner under the recovery guard; never move a live lock aside.
      reap=0; gate_lock_reap "$lock" || reap=$?
      [ "$reap" -ne 0 ] || continue
      if [ "$reap" -eq 2 ]; then
        echo "gate: $lock is stale (owner pid $owner is dead) but cannot be removed; remove it as its owner or an admin" >&2
        return 1
      fi
    fi
    [ "$waited" -gt 0 ] || echo "gate: another gate holds $lock (pid ${owner:-?}); waiting" >&2
    waited=1; sleep "$poll"
  done
}

# gate_lock_release <lock>: remove it only if this shell owns it.
gate_lock_release() {
  [ "$(gate_lock_owner "$1")" = "$$" ] && rm -f "$1"
  return 0
}
