# Verb-existence lint (#63, moved out of smoke by #79): every `rota <group> <verb>` a doc names must exist.
# Usage: python3 test/lint-verbs.py <rota-binary> <doc.md>...
# A verb resolves when `rota <words> --help` descends the tree: each group's help
# lists its Commands and the next word must be one of them; a leaf ends the walk
# (later words are positional arguments). Extracted words are the run of
# lowercase [a-z-] tokens after `rota` in an inline code span or a fenced line;
# flags, placeholders, quotes and `rota-*` skill names end or never match.
# ALLOWED lists the intended non-verb mentions. An entry covers one file (the
# path as passed, so callers pass repo-relative paths) and the exact words.
# An entry that matched no mention fails as STALE, but only when its file was
# passed, so a partial run does not flag entries for files it never read.
import re, subprocess, sys
ALLOWED = {
    # names a removed verb to say it was removed
    ("docs/reference/rota-issues.md", "issues list"),
    # the title of the Linear attachment, not a command
    ("docs/usage/issue-backend.md", "state"),
    # names a verb that was deliberately not chosen
    ("docs/contributing/contract/codex-workers.md", "statusline install"),
    # prose in a fenced block that starts with the product name
    ("docs/contributing/listing-awesome-claude-code.md", "turns a to-do list into"),
}
rota = sys.argv[1]
docs = sys.argv[2:]

def commands(path):
    out = subprocess.run([rota] + path + ["--help"], capture_output=True, text=True)
    if out.returncode != 0:
        return None
    names, on = [], False
    for line in out.stdout.splitlines():
        if line.startswith("Commands:"):
            on = True
        elif on and line.strip():
            names.append(line.split()[0])
        elif on:
            break
    return names

found = {}
for doc in docs:
    fence = False
    for n, line in enumerate(open(doc), 1):
        if line.lstrip().startswith("```"):
            fence = not fence
            continue
        for span in ([line.strip()] if fence else re.findall(r"`([^`]+)`", line)):
            toks = span.split()
            if not toks or toks[0] != "rota":
                continue
            words = []
            for t in toks[1:]:
                if not re.fullmatch(r"[a-z][a-z-]*", t):
                    break
                words.append(t)
            if words:
                found.setdefault(tuple(words), {}).setdefault(doc, n)

bad, ok = [], 0
used = set()
for words, places in sorted(found.items()):
    path = []
    verdict = "ok"
    for w in words:
        cmds = commands(path)
        if cmds is None:
            verdict = "no help for rota %s" % " ".join(path)
            break
        if not cmds:          # a leaf: the rest are arguments
            break
        if w not in cmds:
            verdict = "rota %s has no command %r" % (" ".join(path) or "<root>", w)
            break
        path.append(w)
    if verdict == "ok" and not path:
        verdict = "names no verb"
    if verdict == "ok":
        ok += 1
        continue
    for doc, n in places.items():
        if (doc, " ".join(words)) in ALLOWED:
            used.add((doc, " ".join(words)))
        else:
            bad.append("%s:%d: rota %s: %s" % (doc, n, " ".join(words), verdict))
stale = ["STALE ALLOWED %s: rota %s" % e for e in sorted(ALLOWED - used) if e[0] in docs]
for b in bad:
    print("MISSING " + b)
for s in stale:
    print(s)
print("RESOLVED %d" % ok)
sys.exit(1 if bad or stale else 0)
