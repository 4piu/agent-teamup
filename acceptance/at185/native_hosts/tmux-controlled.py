#!/usr/bin/python3
"""Actual owned tmux terminal peer; no model/provider and no invented receipt."""
import json
import os
import pathlib
import signal
import subprocess
import sys
import termios
import tty

core, project, subject, root = sys.argv[1:]
root = pathlib.Path(root)
stderr = open(root / "tmux-connector.stderr", "w")
installed = json.loads(pathlib.Path(project, ".mcp.json").read_text())["mcpServers"]["teamup"]
native_env = dict(os.environ, **installed.get("env", {}))
proxy = subprocess.Popen([installed["command"]] + installed["args"], cwd=project,
                         stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         stderr=stderr, text=True, env=native_env)
sequence = 0


def rpc(method, params):
    global sequence
    sequence += 1
    proxy.stdin.write(json.dumps(dict(jsonrpc="2.0", id=sequence, method=method, params=params)) + "\n")
    proxy.stdin.flush()
    while True:
        line = proxy.stdout.readline()
        if not line:
            raise RuntimeError("real pane-owned connector closed before response")
        response = json.loads(line)
        if response.get("id") != sequence:
            continue
        if "error" in response or response.get("result", {}).get("isError"):
            raise RuntimeError(response)
        return response["result"]


def tool(name, args):
    return rpc("tools/call", dict(name=name, arguments=args))


def cleanup(*_):
    proxy.stdin.close()
    try:
        proxy.wait(timeout=3)
    except subprocess.TimeoutExpired:
        proxy.terminate()
        proxy.wait(timeout=3)
    stderr.close()


signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
signal.signal(signal.SIGHUP, lambda *_: sys.exit(0))
saved = termios.tcgetattr(0)
try:
    rpc("initialize", dict(protocolVersion="2025-06-18", capabilities={}, clientInfo=dict(name="at185-real-tmux-peer", version="1")))
    proxy.stdin.write(json.dumps(dict(jsonrpc="2.0", method="notifications/initialized")) + "\n")
    proxy.stdin.flush()
    tool("join", dict(session_id=subject, idempotency_key="at185-tmux-join"))
    tool("status", dict(session_id=subject))
    stop = tool("session_event", dict(native_subject=subject, event="stop"))
    tty.setraw(0)
    os.write(1, b"\x1b[?2004h")
    (root / "tmux-ready.json").write_text(json.dumps(stop))
    data = b""
    while True:
        chunk = os.read(0, 4096)
        if not chunk:
            raise EOFError("real tmux terminal closed")
        with os.fdopen(os.open(root / "tmux-raw.bin", os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600), "ab") as trace:
            trace.write(chunk)
        data += chunk
        begin = data.find(b"\x1b[200~")
        end = data.find(b"\x1b[201~", begin + 6)
        if begin < 0 or end < 0:
            continue
        tail = data[end + 6:]
        if b"\r" not in tail and b"\n" not in tail:
            continue
        prompt = data[begin + 6:end].decode("utf-8")
        (root / "tmux-observed-prompt.txt").write_text(prompt)
        # Execute the real installed UserPromptSubmit hook only after actual
        # bracketed paste and Enter have arrived on the real pane's terminal.
        settings = json.loads(pathlib.Path(project, ".claude/settings.json").read_text())
        commands = [hook["command"] for group in settings["hooks"]["UserPromptSubmit"]
                    for hook in group["hooks"] if hook.get("type") == "command"]
        if not commands:
            raise RuntimeError("installed UserPromptSubmit commands missing")
        payload = dict(session_id=subject, cwd=project, hook_event_name="UserPromptSubmit", prompt=prompt)
        results = []
        for command in commands:
            result = subprocess.run(["sh", "-c", command], input=json.dumps(payload),
                                    text=True, capture_output=True, cwd=project, timeout=15)
            results.append(dict(code=result.returncode, stdout=result.stdout, stderr=result.stderr))
        code = next((result["code"] for result in results if result["code"]), 0)
        (root / "tmux-hook-result.json").write_text(json.dumps(dict(code=code, results=results)))
        data = b""
except Exception as error:
    (root / "tmux-error.txt").write_text(repr(error))
    raise
finally:
    try:
        termios.tcsetattr(0, termios.TCSANOW, saved)
    finally:
        cleanup()
