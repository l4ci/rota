# One reader for the fake tracker's JSON store (test/fakes/fake_tracker.py), so a smoke
# section never parses the store schema by hand.
#
#   fake_issue <db> <number> <field>
#
# Fields: state, reason, labels (sorted, comma-joined), body, milestone (title, empty
# when none), assignees (count), comments (every body, separated by a line of =====),
# markers (the first line of each comment, joined by |).
#
# reason is the close reason in one spelling: lowercase with underscores
# (completed, not_planned), empty while the issue is open. The fake keeps GitHub's
# "not planned" and glab has no reason at all, so a closed issue without one reads
# completed unless it carries the not-planned label.
fake_issue() {
  python3 - "$@" <<'PYEOF'
import json, sys
db, number, field = sys.argv[1], int(sys.argv[2]), sys.argv[3]
issue = next(i for i in json.load(open(db))["issues"] if i["number"] == number)
if field == "reason":
    out = (issue["state_reason"] or "").lower().replace(" ", "_")
    if not out and issue["state"] == "closed":
        out = "not_planned" if "not-planned" in issue["labels"] else "completed"
elif field == "labels":
    out = ",".join(sorted(issue["labels"]))
elif field == "milestone":
    ms = issue["milestone"]
    out = (ms[0] if isinstance(ms, list) else ms) or ""
elif field == "assignees":
    out = len(issue["assignees"])
elif field == "comments":
    out = "\n=====\n".join(c["body"] for c in issue["comments"])
elif field == "markers":
    out = "|".join(c["body"].split("\n")[0] for c in issue["comments"])
else:
    out = issue[field]
print(out)
PYEOF
}
