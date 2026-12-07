#!/usr/bin/env python3
"""room-ui-scale: merge page-<label>-<action>-<viewport>.json files into one table per viewport, 1x vs 10x."""
import glob, json, os, sys
logs = "/home/foo/Documents/Project/teamup-work/logs/room-ui-scale"
label = sys.argv[1]
data = {}
for room in ("run1", "run10"):
    for f in sorted(glob.glob(f"{logs}/{room}/page-{label}-*.json")):
        d = json.load(open(f)); rows = d["results"] if isinstance(d, dict) else d
        for r in rows:
            if r["action"].startswith("A0") and not f.endswith("-open_channel-desktop.json"):
                pass
            data.setdefault((r.get("viewport"), r["action"].split(" ")[0], r["action"]), {})[room] = r
def g(r, k):
    v = r.get(k) if r else None
    return "-" if v is None else v
print(f"{'viewport':8} {'action':44} | {'cpu ms 1x/10x':>14} {'script':>12} {'layout':>10} {'req':>10} {'KB':>14} {'heap MB':>12} {'DOM':>12} {'LT':>6} | notes")
for (vp, aid, name), v in sorted(data.items(), key=lambda x: (x[0][0] or "", x[0][1])):
    a, b = v.get("run1"), v.get("run10")
    lt = lambda r: len(r.get("long_tasks", [])) if r else "-"
    note = []
    for r in (a, b):
        if r and r.get("error"): note.append("ERR " + r["error"][:40])
        if r and r.get("reloaded_first"): note.append("reloaded")
    print(f"{vp:8} {name[:44]:44} | {g(a,'cpu_ms'):>6}/{g(b,'cpu_ms'):<6} {g(a,'script_ms'):>5}/{g(b,'script_ms'):<5} {g(a,'layout_ms'):>4}/{g(b,'layout_ms'):<4} {g(a,'requests'):>4}/{g(b,'requests'):<4} {g(a,'response_kb'):>6}/{g(b,'response_kb'):<6} {g(a,'heap_mb'):>5}/{g(b,'heap_mb'):<5} {g(a,'dom_nodes'):>5}/{g(b,'dom_nodes'):<5} {lt(a)}/{lt(b)} | {'; '.join(note)}")
