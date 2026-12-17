#!/usr/bin/env python3
"""Lint smoke sections for bare verb captures (#579).

Sections run under `set -euo pipefail`. `VAR=$(rota ...)` (or `VAR="$(...)"`)
aborts the section silently when the verb exits non-zero (#461). Every capture
of a rota call, on one line or several, must be followed by `|| <handler>` on
the line where the substitution closes.

Usage: lint-sections.py [--fix] DIR_OR_FILE...
  default  print `file:line: text` per bare capture, exit 1 if any
  --fix    append ` || vfail` to each (test/lib.sh defines vfail)
"""
import re, sys, glob, os

START = re.compile(r'^(\s*)([A-Za-z_][A-Za-z0-9_]*)=("?)\$\(')
VERB = re.compile(r'ROTA_BIN|\bhvj\b|\brota\s')
FUNCTION = re.compile(
    r'^[ \t]*(?:function\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*\(\)\s*\{'
    r'(.*?)(?:;[ \t]*}|\n[ \t]*})', re.M | re.S)
STATUS_HANDLER = re.compile(
    r'\|\|\s*(?:[A-Za-z_]\w*=\$\?|(?:true|fail|vfail)\b|:(?=[;\s)]))'
    r'|(?:^|[;\n])\s*(?:echo|printf)\b[^;\n]*\s*$')


def wrapper_calls(wrappers):
    # Match commands, not short wrapper names inside arguments or temp paths.
    names = '|'.join(re.escape(f) for f in wrappers) or r'(?!)'
    return re.compile(r'(?:^|[;&|(\n])\s*'
                      r'''(?:[A-Za-z_]\w*=(?:"[^"\n]*"|'[^'\n]*'|[^\s]+)\s+)*'''
                      r'"?(?:' + names + r')(?=["\s;)])')


def local_verbs(src):
    """Follow section-local wrappers, keeping status-reporting helpers exempt.

    Section functions close with `; }` inline or a `}` on its own line.
    This follows that convention, as the capture scan does, rather than parsing
    arbitrary shell. Explicit handlers and final status output own the exit code;
    logging before the verb still passes the verb's status to the caller.
    """
    funcs = dict(FUNCTION.findall(src))
    wrappers = set()
    direct = wrapper_calls({'rota', 'hvj'})
    while True:
        calls = wrapper_calls(wrappers)
        added = {name for name, body in funcs.items()
                 if ('ROTA_BIN' in body or direct.search(body) or calls.search(body))
                 and not STATUS_HANDLER.search(body)} - wrappers
        if not added:
            return funcs.keys(), wrappers
        wrappers.update(added)


def close_of(text, i):
    """Index just past the `)` that closes the `$(` whose `(` is at text[i]."""
    depth, q, n = 0, None, len(text)
    while i < n:
        c = text[i]
        if q == "'":
            if c == "'":
                q = None
        elif c == "\\":
            i += 1
        elif c == "'" and q is None:
            q = "'"
        elif c == "(":
            depth += 1
        elif c == ")":
            depth -= 1
            if depth == 0:
                return i + 1
        i += 1
    return -1


def scan(path):
    src = open(path).read()
    lines = src.split("\n")
    offs, o = [], 0
    for l in lines:
        offs.append(o)
        o += len(l) + 1
    found = []
    # A section-local helper (`gt_gate() { ... || rc=$?; echo "$rc"; }`) owns its
    # exit code: capturing its output is not a bare verb call.
    funcs, wrappers = local_verbs(src)
    calls = wrapper_calls(wrappers)
    for ln, l in enumerate(lines):
        m = START.match(l)
        if not m or l.lstrip().startswith("#"):
            continue
        prev = lines[ln - 1].rstrip() if ln else ""
        if prev.endswith(("||", "&&", "|", "\\")) or re.match(r"\s*(if|while|until|elif)\b", l):
            continue
        paren = offs[ln] + m.end() - 1
        end = close_of(src, paren)
        if end < 0 or not (VERB.search(src[paren:end]) or calls.search(src[paren:end])):
            continue
        first = re.match(r"\(\s*\"?([A-Za-z_][A-Za-z0-9_]*)", src[paren:end])
        if first and first.group(1) in funcs and first.group(1) not in wrappers:
            continue
        eol = src.find("\n", end)
        eol = len(src) if eol < 0 else eol
        tail = src[end:eol]
        if tail.rstrip().endswith("\\"):  # the handler may open the next line
            nxt = src[eol + 1: src.find("\n", eol + 1)].lstrip() if eol < len(src) else ""
            tail += " " + nxt
        # `&&` after the capture is the expected-failure idiom: the verb is meant
        # to fail, and an `&&` list never trips errexit. A `|| true` inside the
        # substitution already swallows the exit code on purpose.
        if "||" in tail or "&&" in tail or re.search(r"\|\|\s*(true|:)\s*\)", src[paren:end] ):
            continue
        # `)" ` closes a quoted capture; the tail may carry a redirect.
        endline = src.count("\n", 0, end)
        found.append((endline, eol))
    return src, found


def main(argv):
    fix = "--fix" in argv
    paths = []
    for a in argv:
        if a == "--fix":
            continue
        paths += sorted(glob.glob(os.path.join(a, "*.sh"))) if os.path.isdir(a) else [a]
    bad = 0
    for p in paths:
        src, found = scan(p)
        if not found:
            continue
        if fix:
            for _, eol in sorted(found, key=lambda t: -t[1]):
                src = src[:eol].rstrip() + " || vfail" + src[eol:]
            open(p, "w").write(src)
        else:
            lines = src.split("\n")
            for endline, _ in found:
                print(f"{p}:{endline + 1}: {lines[endline].strip()}")
        bad += len(found)
    return 0 if (fix or not bad) else 1


sys.exit(main(sys.argv[1:]))
