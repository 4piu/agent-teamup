"""Forward ACP and record only native creates for the exact scratch workspace."""

import json
import os
import signal
import subprocess
import sys
import threading

binary, workspace, creates, processes = sys.argv[1:]
pending = {}


def append(path, line):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
    try:
        os.write(fd, line)
    finally:
        os.close(fd)


def record(**event):
    append(creates, (json.dumps(event) + "\n").encode())


def parse(line):
    try:
        value = json.loads(line)
    except (ValueError, UnicodeError):
        return {}
    return value if isinstance(value, dict) else {}


def requests():
    sequence = 0
    try:
        for line in sys.stdin.buffer:
            rpc = parse(line)
            params = rpc.get("params") or {}
            if rpc.get("method") == "session/new" and params.get("cwd") == workspace:
                sequence += 1
                request = f"{os.getpid()}:{sequence}"
                record(request=request)
                pending[rpc["id"]] = request
            child.stdin.write(line)
            child.stdin.flush()
    except BrokenPipeError:
        pass
    finally:
        child.stdin.close()


def stop(_signum, _frame):
    raise SystemExit(1)


signal.signal(signal.SIGTERM, stop)
signal.signal(signal.SIGINT, stop)
child = subprocess.Popen([binary, "acp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
try:
    with open(f"/proc/{child.pid}/stat", encoding="utf-8") as stat:
        ticks = stat.read().rsplit(")", 1)[1].split()[19]
    append(processes, f"{child.pid} {ticks} acp-native\n".encode())
    threading.Thread(target=requests, daemon=True).start()
    for line in child.stdout:
        rpc = parse(line)
        if "result" in rpc or "error" in rpc:
            request = pending.pop(rpc.get("id"), None)
            result = rpc.get("result")
            session = result.get("sessionId") if isinstance(result, dict) else None
            if request is not None and isinstance(session, str) and session:
                record(request=request, conversation=session)
        sys.stdout.buffer.write(line)
        sys.stdout.buffer.flush()
    sys.exit(child.wait())
finally:
    if child.poll() is None:
        child.terminate()
        try:
            child.wait(timeout=3)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait()
