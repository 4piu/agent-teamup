"""Forward ACP and record only native creates for the exact scratch workspace."""

import json
import os
import select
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


def request_lines(stop_fd):
    source = sys.stdin.fileno()
    remainder = b""
    while True:
        ready, _, _ = select.select([source, stop_fd], [], [])
        if stop_fd in ready:
            return
        chunk = os.read(source, 65536)
        if not chunk:
            if remainder:
                yield remainder
            return
        *lines, remainder = (remainder + chunk).split(b"\n")
        for line in lines:
            yield line + b"\n"


def requests(stop_fd):
    sequence = 0
    try:
        for line in request_lines(stop_fd):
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
stop_read, stop_write = os.pipe()
input_thread = threading.Thread(target=requests, args=(stop_read,))
try:
    with open(f"/proc/{child.pid}/stat", encoding="utf-8") as stat:
        ticks = stat.read().rsplit(")", 1)[1].split()[19]
    append(processes, f"{child.pid} {ticks} acp-native\n".encode())
    input_thread.start()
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
    os.close(stop_write)
    stop_write = None
    sys.exit(child.wait())
finally:
    if stop_write is not None:
        os.close(stop_write)
    if child.poll() is None:
        child.terminate()
        try:
            child.wait(timeout=3)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait()
    if input_thread.ident is not None:
        input_thread.join()
    os.close(stop_read)
