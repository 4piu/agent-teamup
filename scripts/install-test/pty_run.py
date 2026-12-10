#!/usr/bin/env python3
"""Run a command in a controlling terminal, responding to literal prompts.

Usage: pty_run.py [PROMPT ANSWER ...] -- COMMAND [ARG...]

An answer is followed by Enter unless it starts with "key:", which sends a
menu keystroke. Output is copied to stdout and the child's exit code returned.
"""
import errno
import fcntl
import os
import pty
import select
import signal
import struct
import sys
import termios
import time

separator = sys.argv.index("--")
dialogue = sys.argv[1:separator]
assert len(dialogue) % 2 == 0
exchanges = list(zip(dialogue[::2], dialogue[1::2]))
pid, fd = pty.fork()
if pid == 0:
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 160, 0, 0))
    os.execvp(sys.argv[separator + 1], sys.argv[separator + 1:])

seen = b""
deadline = time.monotonic() + 60
timed_out = False
try:
    while True:
        remaining = deadline - time.monotonic()
        if remaining <= 0 or not select.select([fd], [], [], max(0, remaining))[0]:
            timed_out = True
            break
        try:
            chunk = os.read(fd, 4096)
        except OSError as exc:
            if exc.errno != errno.EIO:
                raise
            break
        if not chunk:
            break
        sys.stdout.buffer.write(chunk)
        sys.stdout.buffer.flush()
        seen += chunk
        if exchanges and exchanges[0][0].encode() in seen:
            _, answer = exchanges.pop(0)
            keys = answer[4:] if answer.startswith("key:") else answer + "\n"
            os.write(fd, keys.encode())
            seen = b""
finally:
    if timed_out:
        os.kill(pid, signal.SIGKILL)
    os.close(fd)
    _, status = os.waitpid(pid, 0)
if exchanges:
    print(f"PTY did not reach {exchanges[0][0]!r}", file=sys.stderr)
if timed_out:
    sys.exit(124)
sys.exit(os.waitstatus_to_exitcode(status) or bool(exchanges))
