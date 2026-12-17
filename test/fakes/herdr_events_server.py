#!/usr/bin/env python3
"""Offline herdr 0.9.x socket fixture: SOCKET STATE_DIR status|output.

status waits for the CLI fake's snapshot marker before setting fired and sending
pane.agent_status_changed. quiet holds subscriptions open; request.json and the
accepted/handled counters let callers inspect and drain subscriptions.
output supports pane.read/send_input and pane.output_matched subscriptions:
reject refuses the regex, already returns a match immediately, emit sends one.
All switches are files in STATE_DIR, so scenarios can change them between calls.
"""
import json
from pathlib import Path
import socket
import sys
import threading
import time

sock, state_dir, mode = sys.argv[1:]
if mode not in ("status", "output"):
    sys.exit("expected status or output mode")
state = Path(state_dir)
MSG = "work\nClaude usage limit reached. Your limit will reset at 5pm.\n"


def have(name):
    return (state / name).exists()


def out(conn, message):
    conn.sendall((json.dumps(message) + "\n").encode())


def read(pane, text):
    return {"pane_id": pane, "workspace_id": "w9", "tab_id": "w9:t1",
            "source": "recent", "format": "text", "text": text,
            "revision": 3, "truncated": False}


def subscribe(conn, req):
    if mode == "output" and have("reject"):
        out(conn, {"id": req["id"], "error": {
            "code": "invalid_request", "message": "unsupported regex"}})
        return False
    pane = req["params"]["subscriptions"][0]["pane_id"]
    match = {"pane_id": pane, "matched_line": "Claude usage limit reached.", "read": read(pane, MSG)}
    result = {"type": "subscription_started"}
    if mode == "output" and have("already"):
        result = {"type": "output_matched", "revision": 3, **match}
    out(conn, {"id": req["id"], "result": result})
    if mode == "status":
        if have("quiet"):
            return True
        for _ in range(300):  # bounded fallback for a client that never takes a snapshot
            if have("snapshot") or have("quiet"):
                break
            time.sleep(0.1)
        if not have("quiet"):
            (state / "fired").touch()
        out(conn, {"event": "pane.agent_status_changed", "data": {
            "pane_id": pane, "workspace_id": "w9", "agent_status": "done"}})
    elif have("emit"):
        time.sleep(0.2)
        out(conn, {"event": "pane.output_matched", "data": match})
    return True


def serve_output(conn):
    with conn, conn.makefile() as stream:
        try:
            for line in stream:
                req = json.loads(line)
                method = req["method"]
                with (state / (method.replace(".", "_") + ".json")).open("a") as log:
                    log.write(json.dumps(req) + "\n")
                if method == "events.subscribe":
                    if not subscribe(conn, req):
                        return
                elif method == "pane.send_input":
                    out(conn, {"id": req["id"], "result": {"type": "ok"}})
                elif method == "pane.read":
                    text = (state / "pane.txt").read_text() if have("pane.txt") else ""
                    out(conn, {"id": req["id"], "result": {
                        "type": "pane_read", "read": read(req["params"]["pane_id"], text)}})
                else:
                    out(conn, {"id": req["id"], "error": {"code": "unknown_method", "message": method}})
                    return
        except OSError:  # subscribers may hang up as soon as their snapshot returns
            pass


srv = socket.socket(socket.AF_UNIX)
srv.bind(sock)
srv.listen(8)
held = []  # status subscriptions stay open, including quiet ones
accepted = handled = 0
while True:
    conn, _ = srv.accept()
    if mode == "output":
        threading.Thread(target=serve_output, args=(conn,), daemon=True).start()
        continue
    held.append(conn)
    with conn.makefile() as stream:
        req = json.loads(stream.readline())
    (state / "request.json").write_text(json.dumps(req))
    (state / "snapshot").unlink(missing_ok=True)
    accepted += 1
    (state / "accepted").write_text(str(accepted))
    try:
        subscribe(conn, req)
    except OSError:
        pass
    handled += 1
    (state / "handled").write_text(str(handled))
