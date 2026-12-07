#!/usr/bin/env python3
"""room-ui-scale: per action, median over repeats and kept-memory growth, 1x vs 10x. Usage: summarize2.py <label> [viewport]"""
import glob, json, statistics as st, sys
logs = "/home/foo/Documents/Project/teamup-work/logs/room-ui-scale"
label = sys.argv[1]; only = sys.argv[2] if len(sys.argv) > 2 else None
rows = {}
for room in ("run1", "run10"):
    for f in sorted(glob.glob(f"{logs}/{room}/page-{label}-*.json")):
        d = json.load(open(f)); res = d["results"] if isinstance(d, dict) else d
        for r in res:
            if r["action"].startswith("A0") or r.get("error") and "not applicable" in r["error"]: continue
            rows.setdefault((r["viewport"], r["action"]), {}).setdefault(room, []).append(r)
def med(rs, k):
    v = [r[k] for r in rs if r.get(k) is not None and not r.get("error")]
    return round(st.median(v)) if v else None
def growth(rs, k):
    v = [r[k] for r in rs if r.get(k) is not None]
    return round(v[-1] - v[0], 1) if len(v) > 1 else 0
def fmt(a, b): return f"{'-' if a is None else a}/{'-' if b is None else b}"
print(f"{'vp':7} {'action':46} n | {'cpu ms':>11} {'script':>11} {'layout':>9} {'req':>9} {'KB':>11} {'LT/run':>7} | heapΔ(5 rep) domΔ | flags")
for (vp, name), v in sorted(rows.items(), key=lambda x: (x[0][0], x[0][1].split(" ")[0].rjust(5))):
    if only and vp != only: continue
    a, b = v.get("run1", []), v.get("run10", [])
    flags = []
    for key, lab in (("cpu_ms", "cpu"), ("requests", "req"), ("response_kb", "KB")):
        x, y = med(a, key), med(b, key)
        if x and y and y > 2 * x and y - x > (30 if key != "cpu_ms" else 100): flags.append(f"{lab} {x}->{y} (>2x)")
    for room, rs in (("1x", a), ("10x", b)):
        if len(rs) >= 3 and growth(rs, "heap_mb") > 1.0 and all(rs[i]["heap_mb"] <= rs[i + 1]["heap_mb"] + 0.2 for i in range(len(rs) - 1)): flags.append(f"heap grows {room} +{growth(rs,'heap_mb')}MB")
        if len(rs) >= 3 and growth(rs, "dom_nodes") > 50: flags.append(f"DOM grows {room} +{growth(rs,'dom_nodes')}")
        if any(r.get("error") for r in rs): flags.append(f"{room} errors {sum(1 for r in rs if r.get('error'))}")
        if any(r.get("reloaded_first") for r in rs): flags.append(f"{room} reloaded")
    lt = lambda rs: round(sum(len(r.get("long_tasks", [])) for r in rs) / max(1, len(rs)), 1)
    print(f"{vp:7} {name[:46]:46} {len(a)}/{len(b)} | {fmt(med(a,'cpu_ms'),med(b,'cpu_ms')):>11} {fmt(med(a,'script_ms'),med(b,'script_ms')):>11} {fmt(med(a,'layout_ms'),med(b,'layout_ms')):>9} {fmt(med(a,'requests'),med(b,'requests')):>9} {fmt(med(a,'response_kb'),med(b,'response_kb')):>11} {lt(a)}/{lt(b)} | {growth(a,'heap_mb')}/{growth(b,'heap_mb')} {growth(a,'dom_nodes')}/{growth(b,'dom_nodes')} | {'; '.join(flags)}")
