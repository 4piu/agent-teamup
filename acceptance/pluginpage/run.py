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

os.umask(0o077)
repo = Path(__file__).resolve().parents[2]
suite = os.environ.get("PLUGINPAGE_SUITE", "pluginpage")
if suite not in ("pluginpage", "pluginsource"):
    raise RuntimeError("unknown plugin page suite")
work = repo.parents[1]
head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True).strip()
stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime())
logs = work / "logs" / suite / stamp
logs.mkdir(parents=True, exist_ok=False)
(logs / "rooms").mkdir()
scratch_parent = work / "scratch" / suite
scratch_parent.mkdir(parents=True, exist_ok=True)
scratch = Path(tempfile.mkdtemp(prefix="run-", dir=scratch_parent))
container = suite + "-" + stamp.lower()
image = "mcr.microsoft.com/playwright:v1.63.0-noble"
env = {k: v for k, v in os.environ.items() if not k.startswith("TEAMUP_")}
env.update(CGO_ENABLED="0", GOMAXPROCS="2", GOTMPDIR=str(scratch / "tmp"))
for name in ["tmp", "inputs", "inputs/session-manager", "rooms", "home"]:
    (scratch / name).mkdir(parents=True, exist_ok=True)
manifest = {"head": head, "argv": sys.argv, "image": image, "logs": str(logs), "scratch": str(scratch)}
code = 2
deps_mount_created = False
try:
    deps = repo / "plugins/webui/node_modules"
    if not (deps / "@playwright/test/package.json").exists():
        common = Path(subprocess.check_output(["git", "rev-parse", "--git-common-dir"], cwd=repo, text=True).strip()).resolve()
        deps = common.parent / "plugins/webui/node_modules"
        if (common.parent / "plugins/webui/package-lock.json").read_bytes() != (repo / "plugins/webui/package-lock.json").read_bytes():
            raise RuntimeError("shared dependency tree has a different lockfile")
    if not (deps / "@playwright/test/package.json").exists(): raise RuntimeError("pinned browser dependencies missing")
    # Docker cannot create a nested mountpoint through the read-only repo mount.
    target = repo / "plugins/webui/node_modules"
    if not target.exists(): target.mkdir(); deps_mount_created = True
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
            command = ["go", "build", "-p=2"]
            if suite == "pluginpage" and target == "teamup-core":
                # The room offers only its own version. Match the local release fixture.
                command += ["-ldflags", "-X github.com/4piu/agent-teamup/internal/buildinfo.Version=0.2.0"]
            command += ["-o", str(scratch / "inputs" / target), source]
            out.write(json.dumps(command) + "\n"); out.flush()
            subprocess.run(command, cwd=cwd, env=env, stdout=out, stderr=subprocess.STDOUT, check=True)
        command = ["go", "build", "-p=2", "-tags=acceptance", "-o", str(scratch / "inputs/fake-claude"), "./acceptance/followup/fake-claude"]
        out.write(json.dumps(command) + "\n"); out.flush()
        subprocess.run(command, cwd=repo, env=env, stdout=out, stderr=subprocess.STDOUT, check=True)
        seed_repo = repo
        if suite == "pluginsource":
            # starts with the exact assigned base, independently of the candidate.
            base = subprocess.check_output(["git", "rev-parse", "c7c7fa77"], cwd=repo, text=True).strip()
            manifest["source_seed_base"] = base
            seed_repo = scratch / "base-source"
            subprocess.run(["git", "clone", "--shared", "--no-checkout", str(repo), str(seed_repo)], stdout=out, stderr=subprocess.STDOUT, check=True)
            subprocess.run(["git", "checkout", "--detach", base], cwd=seed_repo, stdout=out, stderr=subprocess.STDOUT, check=True)
            command = ["go", "build", "-p=2", "-o", str(scratch / "inputs/base-teamup"), "./cmd/teamup"]
            out.write(json.dumps(command) + "\n"); out.flush()
            subprocess.run(command, cwd=seed_repo, env=env, stdout=out, stderr=subprocess.STDOUT, check=True)
            command = ["go", "build", "-p=2", "-tags=acceptance", "-o", str(scratch / "inputs/package-service"), "./acceptance/room-configuration/fixture-service"]
            out.write(json.dumps(command) + "\n"); out.flush()
            subprocess.run(command, cwd=repo, env=env, stdout=out, stderr=subprocess.STDOUT, check=True)
        source_seed = scratch / "source-seed"
        source_seed.mkdir()
        source_env = {**env, "HOME": str(scratch / "home"), "NPM_CONFIG_CACHE": str(scratch / "npm-cache")}
        for key in ["GOMODCACHE", "GOCACHE", "GOPATH"]:
            source_env[key] = subprocess.check_output(["go", "env", key], env=env, text=True).strip()
        for key, folder in [("XDG_CONFIG_HOME", "config"), ("XDG_DATA_HOME", "data"), ("XDG_STATE_HOME", "state"), ("XDG_CACHE_HOME", "cache"), ("XDG_RUNTIME_DIR", "runtime")]:
            (scratch / folder).mkdir(exist_ok=True)
            source_env[key] = str(scratch / folder)
        for args in [["init", str(source_seed)], ["install", "--from", str(seed_repo), "--core", "--plugin", "webui", "--plugin", "session-manager"]]:
            # The source-install seed starts from the base build, so the base manager
            # (which accepts the base's plugin manifests) installs it.
            seed_manager = "inputs/base-teamup" if suite == "pluginsource" else "inputs/teamup"
            command = [str(scratch / seed_manager), *args]
            out.write(json.dumps(command) + "\n"); out.flush()
            subprocess.run(command, cwd=source_seed, env=source_env, stdout=out, stderr=subprocess.STDOUT, check=True, timeout=300)
        shutil.copy2(source_seed / ".teamup/toolchain.json", logs / "source-seed-toolchain.json")
    for plugin in ["session-manager"]:
        for name in ["manifest.json", "THIRD_PARTY_NOTICES.txt", "schemas", "config-defaults"]:
            source = repo / "plugins" / plugin / name
            if not source.exists(): continue
            if source.is_dir(): shutil.copytree(source, scratch / "inputs" / plugin / name)
            else: shutil.copy2(source, scratch / "inputs" / plugin / name)
    (logs / "input-hashes.json").write_text(json.dumps({str(p.relative_to(scratch)): hashlib.sha256(p.read_bytes()).hexdigest() for p in (scratch / "inputs").rglob("*") if p.is_file()}, indent=2))
    runtime_env = {"HOME": "/s/home", "TMPDIR": "/s/tmp", "TEAMUP_REAL_BROWSER_MANAGER_BIN": "/s/inputs/teamup",
        "TEAMUP_REAL_BROWSER_CORE_BIN": "/s/inputs/teamup-core", "TEAMUP_REAL_BROWSER_WEBUI_BIN": "/s/inputs/teamup-webui",
        "PLUGINPAGE_MANAGER_BUNDLE": "/s/inputs/session-manager",
        "PLUGINPAGE_FAKE_CLAUDE": "/s/inputs/fake-claude", "TEAMUP_REAL_BROWSER_PRODUCT_PLUGIN_ROOT": "/w/plugins/webui",
        "PLUGINPAGE_SOURCE_SEED": "/s/source-seed", "PLUGINPAGE_SANDBOX": "bubblewrap-network-isolated",
        "TEAMUP_REAL_BROWSER_PRODUCT_HEAD": head, "TEAMUP_REAL_BROWSER_SCRATCH_ROOT": "/s/rooms", "TEAMUP_REAL_BROWSER_EVIDENCE_ROOT": "/e/rooms",
        "TEAMUP_REAL_BROWSER_OUTPUT_DIR": "/e/test-results", "PLAYWRIGHT_BROWSERS_PATH": "/ms-playwright"}
    if suite == "pluginsource":
        runtime_env["PLUGINSOURCE_SERVICE_BIN"] = "/s/inputs/package-service"
        runtime_env["PLUGINSOURCE_BASE_MANAGER"] = "/s/inputs/base-teamup"
    command = ["docker", "run", "--init", "--name", container, "--network", "host", "--cpus", "2", "--memory", "4g", "--shm-size", "1g",
        "--security-opt", "seccomp=unconfined", "--security-opt", "apparmor=unconfined", "-v", "/usr/bin/bwrap:/usr/local/bin/bwrap:ro",
        "--user", f"{os.getuid()}:{os.getgid()}", "-v", f"{repo}:/w:ro", "-v", f"{deps.resolve()}:/w/plugins/webui/node_modules:ro",
        "-v", f"{scratch}:/s", "-v", f"{logs}:/e", "-w", "/w/plugins/webui"]
    for key, value in runtime_env.items(): command.extend(["-e", f"{key}={value}"])
    command.extend([image, "sh", "-c", 'readlink /proc/self/ns/net > /e/container-network-namespace; exec "$@"', "pluginpage-isolation",
        "bwrap", "--unshare-user", "--unshare-net", "--tmpfs", "/", "--ro-bind", "/usr", "/usr", "--ro-bind", "/etc", "/etc", "--ro-bind", "/proc", "/proc",
        "--ro-bind", "/w", "/w", "--ro-bind", "/ms-playwright", "/ms-playwright", "--ro-bind", "/opt", "/opt",
        "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64",
        "--bind", "/s", "/s", "--bind", "/e", "/e", "--dev", "/dev", "--tmpfs", "/tmp", "--remount-ro", "/", "--die-with-parent",
        "node", "node_modules/@playwright/test/cli.js", "test", "--config", f"browser-tests/playwright.{suite}.config.ts", *sys.argv[1:]])
    manifest["command"] = command
    with (logs / "test.log").open("w") as out:
        out.write(f"HEAD {head}\n{json.dumps(command)}\n"); out.flush()
        running = subprocess.Popen(command, stdout=out, stderr=subprocess.STDOUT)
        peak = 0
        samples = []
        while running.poll() is None:
            stats = subprocess.run(["docker", "exec", container, "cat", "/sys/fs/cgroup/memory.peak"], capture_output=True, text=True)
            if stats.returncode == 0: peak = max(peak, int(stats.stdout.strip()))
            sample = {"at": time.time(), "load": os.getloadavg()[0], "disk": shutil.disk_usage(scratch).free,
                      "memory_available": int(next(line.split()[1] for line in Path("/proc/meminfo").read_text().splitlines() if line.startswith("MemAvailable:"))) * 1024}
            samples.append(sample)
            if sample["load"] >= 12 or sample["disk"] < 5_000_000_000 or sample["memory_available"] < 4_000_000_000:
                manifest["setup_failure"] = "resource floor failed during run; no verdict"
                subprocess.run(["docker", "stop", "--time", "10", container], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            time.sleep(1)
        state = json.loads(subprocess.check_output(["docker", "inspect", container], text=True))[0]["State"]
        manifest["memory"] = {"limit": 4 * 1024 ** 3, "peak": peak, "oom_killed": state["OOMKilled"]}
        manifest["resources"] = samples
        if not peak or peak >= 0.85 * 4 * 1024 ** 3 or state["OOMKilled"]:
            manifest["setup_failure"] = "container memory margin failed or telemetry missing; no verdict"
    code = 2 if manifest.get("setup_failure") else running.returncode
except Exception as error:
    manifest["setup_failure"] = str(error)
finally:
    subprocess.run(["docker", "rm", "-f", container], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    remaining = subprocess.check_output(["docker", "ps", "-aq", "--filter", f"name=^{container}$"], text=True).strip()
    if remaining: manifest["cleanup_failure"] = "container remains"; code = 2
    else: shutil.rmtree(scratch)
    if deps_mount_created: (repo / "plugins/webui/node_modules").rmdir()
    manifest["exit_code"] = code
    manifest["cleanup"] = {"container_removed": not remaining, "scratch_removed": not scratch.exists()}
    (logs / "manifest.json").write_text(json.dumps(manifest, indent=2))
    print(json.dumps({"exit_code": code, "evidence": str(logs)}))
sys.exit(code)
