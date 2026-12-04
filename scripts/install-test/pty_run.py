#!/usr/bin/env python3
"""Run a command with a controlling terminal and type answers at its prompts.

Usage: pty_run.py ANSWER[,ANSWER...] COMMAND [ARG...]

Each answer is typed once the next prompt (a line ending in "] " or "?") has
appeared. The command's output is copied to standard output and its exit code
is returned.
"""
import os
import pty
import select
import sys

answers = sys.argv[1].split(",") if sys.argv[1] else []
pid, fd = pty.fork()
if pid == 0:
    os.execvp(sys.argv[2], sys.argv[2:])
seen = b""
asked = 0
status = None
while True:
    ready, _, _ = select.select([fd], [], [], 0.2)
    if ready:
        try:
            chunk = os.read(fd, 4096)
        except OSError:
            chunk = b""
        if not chunk:
            break
        sys.stdout.buffer.write(chunk)
        sys.stdout.buffer.flush()
        seen += chunk
        while asked < len(answers) and seen.rstrip().endswith((b"]", b"?")):
            os.write(fd, answers[asked].encode() + b"\n")
            asked += 1
            seen = b""
_, status = os.waitpid(pid, 0)
sys.exit(os.waitstatus_to_exitcode(status))
