"""Forward the scratch connector's stdio and retain only conversation metadata."""

import json
import os
import subprocess
import sys
import threading

trace, manager, *arguments = sys.argv[1:]
pending = {}


def record(event):
    data = (json.dumps(event) + "\n").encode()
    fd = os.open(trace, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
    try:
        os.write(fd, data)
    finally:
        os.close(fd)


def parse(line):
    try:
        value = json.loads(line)
    except (UnicodeError, ValueError):
        return {}
    return value if isinstance(value, dict) else {}


if "hook" in arguments:
    payload = sys.stdin.buffer.read()
    hook = parse(payload)
    if hook.get("conversationId"):
        record({"conversation": hook["conversationId"], "root": hook.get("rootConversationId", "")})
    sys.exit(subprocess.run([manager, *arguments], input=payload, check=False).returncode)


def requests():
    try:
        for line in sys.stdin.buffer:
            message = parse(line)
            params = message.get("params") or {}
            if message.get("method") == "tools/call":
                meta = params.get("_meta") or {}
                event = {
                    "conversation": meta.get("antigravity.google/conversation_id", ""),
                    "root": meta.get("antigravity.google/root_conversation_id", ""),
                }
                if params.get("name") == "send":
                    event["send"] = True
                    pending[message.get("id")] = event
                elif event["conversation"]:
                    record(event)
            child.stdin.write(line)
            child.stdin.flush()
    except BrokenPipeError:
        pass
    finally:
        child.stdin.close()


child = subprocess.Popen([manager, *arguments], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
threading.Thread(target=requests, daemon=True).start()
for line in child.stdout:
    message = parse(line)
    event = pending.pop(message.get("id"), None)
    if event is not None:
        event["not_joined"] = b"has not joined the Teamup room" in line
        record(event)
    sys.stdout.buffer.write(line)
    sys.stdout.buffer.flush()
sys.exit(child.wait())
