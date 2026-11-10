#!/usr/bin/env python3
"""Build exact-head inputs and run PLUGINPAGE in the pinned browser container."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

repo = Path(__file__).resolve().parents[2]
work = repo.parents[1]
head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True).strip()
stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime())
logs = work / "logs" / "pluginpage" / stamp
logs.mkdir(parents=True, exist_ok=False)
(logs / "rooms").mkdir()
scratch_parent = work / "scratch" / "pluginpage"
scratch_parent.mkdir(parents=True, exist_ok=True)
scratch = Path(tempfile.mkdtemp(prefix="run-", dir=scratch_parent))
container = "pluginpage-" + stamp.lower()
image = "mcr.microsoft.com/playwright:v1.63.0-noble"
env = {k: v for k, v in os.environ.items() if not k.startswith("TEAMUP_")}
env.update(CGO_ENABLED="0", GOMAXPROCS="2", GOTMPDIR=str(scratch / "tmp"))
for name in ["tmp", "inputs", "inputs/session-manager", "rooms", "home"]:
    (scratch / name).mkdir(parents=True, exist_ok=True)
manifest = {"head": head, "argv": sys.argv, "image": image, "logs": str(logs), "scratch": str(scratch)}
code = 2
try:
    mem = int(next(line.split()[1] for line in Path("/proc/meminfo").read_text().splitlines() if line.startswith("MemAvailable:"))) * 1024
    manifest["preflight"] = {"uptime": subprocess.check_output(["uptime"], text=True).strip(), "memory_available": mem,
                             "disk_available": shutil.disk_usage(scratch).free, "load": os.getloadavg()[0]}
    if mem < 4_000_000_000 or shutil.disk_usage(scratch).free < 5_000_000_000 or os.getloadavg()[0] >= 12:
        raise RuntimeError("resource floor failed; no test verdict")
    manifest["image_id"] = subprocess.check_output(["docker", "image", "inspect", "--format", "{{.Id}}", image], text=True).strip()
    with (logs / "build.log").open("w") as out:
        out.write(f"HEAD {head}\n"); out.flush()
        for cwd, target, source in [(repo, "teamup", "./cmd/teamup"), (repo, "teamup-core", "./cmd/teamup-core"),
                                    (repo / "plugins/webui", "teamup-webui", "./cmd/teamup-webui"),
                                    (repo / "plugins/session-manager", "session-manager/teamup-session-manager", "./cmd/teamup-session-manager")]:
            command = ["go", "build", "-p=2", "-o", str(scratch / "inputs" / target), source]
            out.write(json.dumps(command) + "\n"); out.flush()
            subprocess.run(command, cwd=cwd, env=env, stdout=out, stderr=subprocess.STDOUT, check=True)
    for name in ["manifest.json", "THIRD_PARTY_NOTICES.txt", "schemas"]:
        source = repo / "plugins/session-manager" / name
        if source.is_dir(): shutil.copytree(source, scratch / "inputs/session-manager" / name)
        else: shutil.copy2(source, scratch / "inputs/session-manager" / name)
    (logs / "input-hashes.json").write_text(json.dumps({str(p.relative_to(scratch)): hashlib.sha256(p.read_bytes()).hexdigest() for p in (scratch / "inputs").rglob("*") if p.is_file()}, indent=2))
    runtime_env = {"HOME": "/s/home", "TMPDIR": "/s/tmp", "TEAMUP_W6_MANAGER_BIN": "/s/inputs/teamup",
        "TEAMUP_W6_CORE_BIN": "/s/inputs/teamup-core", "TEAMUP_W6_WEBUI_BIN": "/s/inputs/teamup-webui",
        "PLUGINPAGE_MANAGER_BUNDLE": "/s/inputs/session-manager", "TEAMUP_W6_PRODUCT_PLUGIN_ROOT": "/w/plugins/webui",
        "TEAMUP_W6_PRODUCT_HEAD": head, "TEAMUP_W6_SCRATCH_ROOT": "/s/rooms", "TEAMUP_W6_EVIDENCE_ROOT": "/e/rooms",
        "TEAMUP_W6_OUTPUT_DIR": "/e/test-results", "PLAYWRIGHT_BROWSERS_PATH": "/ms-playwright"}
    command = ["docker", "run", "--rm", "--init", "--name", container, "--network", "host", "--cpus", "2", "--memory", "4g", "--shm-size", "1g",
        "--user", f"{os.getuid()}:{os.getgid()}", "-v", f"{repo}:/w:ro", "-v", f"{(repo / 'plugins/webui/node_modules').resolve()}:/w/plugins/webui/node_modules:ro",
        "-v", f"{scratch}:/s", "-v", f"{logs}:/e", "-w", "/w/plugins/webui"]
    for key, value in runtime_env.items(): command.extend(["-e", f"{key}={value}"])
    command.extend([image, "node", "node_modules/@playwright/test/cli.js", "test", "--config", "browser-tests/playwright.pluginpage.config.ts", *sys.argv[1:]])
    manifest["command"] = command
    with (logs / "test.log").open("w") as out:
        out.write(f"HEAD {head}\n{json.dumps(command)}\n"); out.flush()
        result = subprocess.run(command, stdout=out, stderr=subprocess.STDOUT)
    code = result.returncode
except Exception as error:
    manifest["setup_failure"] = str(error)
finally:
    subprocess.run(["docker", "rm", "-f", container], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    remaining = subprocess.check_output(["docker", "ps", "-aq", "--filter", f"name=^{container}$"], text=True).strip()
    if remaining: manifest["cleanup_failure"] = "container remains"; code = 2
    else: shutil.rmtree(scratch)
    manifest["exit_code"] = code
    manifest["cleanup"] = {"container_removed": not remaining, "scratch_removed": not scratch.exists()}
    (logs / "manifest.json").write_text(json.dumps(manifest, indent=2))
    print(json.dumps({"exit_code": code, "evidence": str(logs)}))
sys.exit(code)
