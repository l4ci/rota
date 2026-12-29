"""Stamp fresh private gate allocations; never register caller-supplied paths."""
import json
import os
from pathlib import Path
import stat
import sys

raw = os.environ.get("ROTA_SCRATCH_OWNERS")
if raw is None:
    raise SystemExit(0)  # ordinary non-round invocation
try:
    owners = json.loads(raw)
    if not isinstance(owners, list) or not owners:
        raise ValueError("missing owners")
    for owner in owners:
        if (not isinstance(owner, dict) or type(owner.get("round")) is not int
                or owner["round"] <= 0 or any(not isinstance(owner.get(k), str)
                or not owner[k] for k in ("slot", "attempt", "issue", "branch", "pr", "head"))):
            raise ValueError("incomplete owner")
    root = Path(sys.argv[1])
    info = root.lstat()
    if (not root.is_absolute() or root.resolve() != root or not stat.S_ISDIR(info.st_mode)
            or stat.S_IMODE(info.st_mode) != 0o700 or info.st_uid != os.getuid()
            or not root.name.startswith(("rota-gate-logs-", "rota-gate-bin-"))):
        raise ValueError("not a private gate allocation")
    marker = root / ".rota-scratch.json"
    fd = os.open(marker, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    try:
        with os.fdopen(fd, "w") as stream:
            json.dump(dict(version=1, path=str(root), kind="gate", owners=owners), stream)
    except OSError:
        marker.unlink()  # a partial record would hold every later cleanup
        raise
except (ValueError, OSError, IndexError) as error:
    raise SystemExit("gate: scratch attribution: " + str(error))
