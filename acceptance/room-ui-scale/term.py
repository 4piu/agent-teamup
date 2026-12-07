#!/usr/bin/env python3
"""room-ui-scale terminal measurements, run inside the scratch room's sandbox: python3 term.py <run> <label>
For each command: wall time, user+system CPU and peak RSS of the process (wait4), 5 repeats; the menu is driven
through a pseudo-terminal (down through every item, then quit)."""
import json, os, pty, resource, select, subprocess, sys, time

run, label = sys.argv[1], sys.argv[2]
env = dict(os.environ, TERM="xterm-256color", NO_COLOR="1")
cwd = os.path.join(run, "proj")


def measure(argv, repeats=5, stdin_keys=None):
    rows = []
    for _ in range(repeats):
        t0 = time.time()
        p = subprocess.Popen(argv, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        out, _err = p.communicate()
        _pid, status, ru = os.wait4(p.pid, 0) if False else (p.pid, p.returncode, resource.getrusage(resource.RUSAGE_CHILDREN))
        rows.append({"wall_ms": round((time.time() - t0) * 1000), "bytes": len(out), "rc": p.returncode})
    return rows


def run_one(argv, repeats=5):
    out = []
    for _ in range(repeats):
        before = resource.getrusage(resource.RUSAGE_CHILDREN)
        t0 = time.time()
        r = subprocess.run(argv, cwd=cwd, env=env, capture_output=True)
        wall = (time.time() - t0) * 1000
        after = resource.getrusage(resource.RUSAGE_CHILDREN)
        out.append({"wall_ms": round(wall), "cpu_ms": round((after.ru_utime - before.ru_utime + after.ru_stime - before.ru_stime) * 1000),
                    "peak_rss_mb": round(after.ru_maxrss / 1024, 1), "output_bytes": len(r.stdout), "rc": r.returncode})
    return out


def menu(repeats=3):
    res = []
    for _ in range(repeats):
        before = resource.getrusage(resource.RUSAGE_CHILDREN)
        pid, fd = pty.fork()
        if pid == 0:
            os.chdir(cwd)
            os.execvpe("teamup", ["teamup"], env)
        t0 = time.time()
        seen = b""

        def drain(timeout):
            nonlocal seen
            end = time.time() + timeout
            while time.time() < end:
                r, _, _ = select.select([fd], [], [], 0.1)
                if r:
                    try:
                        data = os.read(fd, 65536)
                    except OSError:
                        return
                    if not data:
                        return
                    seen += data
        drain(2.0)
        for _i in range(12):
            os.write(fd, b"j"); drain(0.15)
        os.write(fd, b"q"); drain(1.0)
        try:
            os.write(fd, b"\x03")
        except OSError:
            pass
        _p, status, ru = os.wait4(pid, 0)
        res.append({"wall_ms": round((time.time() - t0) * 1000), "cpu_ms": round((ru.ru_utime + ru.ru_stime) * 1000), "peak_rss_mb": round(ru.ru_maxrss / 1024, 1), "output_bytes": len(seen)})
    return res


channels = json.loads(subprocess.run(["teamup", "channels", "--json"], cwd=cwd, env=env, capture_output=True, text=True).stdout)
chs = channels["channels"] if isinstance(channels, dict) else channels
busiest = "chn_d426sg3rxfhyf0qyadzd990ewm"
results = {
    "teamup status": run_one(["teamup", "status"]),
    "teamup agent list": run_one(["teamup", "agent", "list"]),
    "teamup history (busiest channel, default)": run_one(["teamup", "history", "--channel", busiest]),
    "teamup history (busiest channel, --limit 1000)": run_one(["teamup", "history", "--channel", busiest, "--limit", "1000"]),
    "teamup (menu: down through items, quit)": menu(),
}
out = os.path.join(os.environ.get("EVIDENCE_DIR", "."), os.path.basename(run), f"terminal-{label}.json")
os.makedirs(os.path.dirname(out), exist_ok=True)
json.dump(results, open(out, "w"), indent=1)
for k, v in results.items():
    print(k, [(r["wall_ms"], r.get("cpu_ms")) for r in v], "rss", v[-1].get("peak_rss_mb"), "bytes", v[-1].get("output_bytes"))
