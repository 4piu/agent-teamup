#!/usr/bin/env python3
"""COPYGUARD real-binary journeys; scratch-only, independent, parallel, no retries."""
import argparse
import concurrent.futures
import hashlib
import http.client
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import traceback

os.umask(0o077)
REPO = Path(__file__).resolve().parents[2]
WORK = REPO.parents[1]


def dump(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def clean_env(home):
    env = {k: v for k, v in os.environ.items() if not k.startswith(("TEAMUP_", "XDG_", "CLAUDE_", "CODEX_"))}
    # Preserve explicitly resolved Go caches when HOME is replaced.
    for key in ("GOCACHE", "GOMODCACHE", "GOPATH"):
        env[key] = subprocess.check_output(["go", "env", key], text=True).strip()
    env.update(HOME=str(home), GOMAXPROCS="2", CGO_ENABLED="0", GOWORK="off")
    home.mkdir(parents=True, exist_ok=True)
    for key, name in (("XDG_CONFIG_HOME", "config"), ("XDG_DATA_HOME", "data"),
                      ("XDG_STATE_HOME", "state"), ("XDG_CACHE_HOME", "cache"), ("XDG_RUNTIME_DIR", "runtime")):
        path = home / name
        path.mkdir(exist_ok=True)
        env[key] = str(path)
    return env


class UnixHTTP(http.client.HTTPConnection):
    def __init__(self, endpoint):
        super().__init__("localhost", timeout=5)
        self.endpoint = endpoint.replace("@", "\0", 1) if endpoint.startswith("@") else endpoint

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.endpoint)


class Case:
    def __init__(self, ident, scratch, evidence):
        self.ident = ident
        self.root = Path(scratch) / ident
        self.root.mkdir(exist_ok=True)
        self.evidence = Path(evidence) / ident
        self.evidence.mkdir(exist_ok=True)
        self.env = clean_env(self.root / "home")
        self.bin = Path(scratch) / "bin"
        self.manager = self.bin / "teamup"
        self.seed = Path(scratch) / "seed"
        self.projects = []
        self.pids = {}
        self.commands = []
        self.handle = None

    def command(self, project, args, executable=None, timeout=15, must=True):
        argv = [str(executable or self.manager), *map(str, args)]
        started = time.monotonic()
        try:
            r = subprocess.run(argv, cwd=project, env=self.env, capture_output=True, text=True, timeout=timeout)
            item = {"cwd": str(project), "argv": argv, "exit": r.returncode, "stdout": r.stdout, "stderr": r.stderr,
                    "seconds": time.monotonic() - started}
        except subprocess.TimeoutExpired as e:
            item = {"cwd": str(project), "argv": argv, "timeout": timeout, "stdout": str(e.stdout), "stderr": str(e.stderr)}
            self.commands.append(item)
            raise RuntimeError("SETUP: command timeout: " + str(argv))
        self.commands.append(item)
        if must and r.returncode:
            raise RuntimeError("SETUP: command failed: " + json.dumps(item))
        return r

    def new(self, name):
        p = self.root / name
        p.mkdir()
        self.command(p, ["init", p])
        for name in ("toolchain.json", "plugin-bundles.json", "programs"):
            source = self.seed / ".teamup" / name
            if source.is_dir():
                shutil.copytree(source, p / ".teamup" / name, dirs_exist_ok=True)
            elif source.exists():
                shutil.copy2(source, p / ".teamup" / name)
        self.projects.append(p)
        return p

    def copy(self, source, name):
        p = self.root / name
        self.command(self.root, ["-a", source, p], executable="cp")
        self.projects.append(p)
        return p

    def descriptor(self, p):
        return json.loads((p / ".teamup/run/runtime.json").read_text())

    def up(self, p):
        self.command(p, ["server", "up", "-d"])
        d = self.descriptor(p)
        self.pids[d["pid"]] = d["process_start_ticks"]
        return d

    def down(self, p):
        self.command(p, ["server", "down"])

    def state(self, p):
        dpath = p / ".teamup/run/runtime.json"
        d = self.descriptor(p)
        with sqlite3.connect(f"file:{p}/.teamup/data/room.sqlite3?mode=ro", uri=True) as db:
            seq = db.execute("select coalesce(max(sequence),0) from durable_events").fetchone()[0]
        return {"descriptor": d, "bytes": dpath.read_bytes().hex(), "mtime_ns": dpath.stat().st_mtime_ns,
                "start": Path(f"/proc/{d['pid']}/stat").read_text().split(") ", 1)[1].split()[19], "last_event": seq}

    def tree(self, p):
        result = {}
        for f in sorted((p / ".teamup").rglob("*")):
            relative = str(f.relative_to(p))
            # Alice ruling0032504: own lock bookkeeping carries no room state.
            if relative in (".teamup/run/lifecycle.lock", ".teamup/run/acquisition.lock"):
                continue
            st = f.lstat()
            if relative == ".teamup/run":
                result[relative] = [st.st_mode]
                continue
            result[relative] = [st.st_mode, st.st_size, st.st_mtime_ns,
                hashlib.sha256(f.read_bytes()).hexdigest() if f.is_file() else os.readlink(f) if f.is_symlink() else None]
        return result

    def refused(self, p, args, text, executable=None):
        before = self.tree(p)
        r = self.command(p, args, executable=executable, must=False)
        assert r.returncode != 0 and text in r.stdout + r.stderr, f"COPYGUARD refusal missing: {args}: exit={r.returncode}\n{r.stdout}{r.stderr}"
        after = self.tree(p)
        if after != before:
            dump(self.evidence / "refusal-tree-delta.json", {key: {"before": before.get(key), "after": after.get(key)} for key in before.keys() | after.keys() if before.get(key) != after.get(key)})
        assert after == before, f"Refusal changed copied .teamup: {args}"

    def api(self, p, method, path, body=None, handle=None):
        c = UnixHTTP(self.descriptor(p)["socket_path"])
        headers = {"Content-Type": "application/json"}
        if handle:
            headers["Authorization"] = "TeamupSession " + handle
        c.request(method, path, json.dumps(body) if body is not None else None, headers)
        r = c.getresponse()
        data = r.read()
        c.close()
        assert 200 <= r.status < 300, f"SETUP API {method} {path}: {r.status}: {data!r}"
        return json.loads(data) if data else {}

    def operator(self, p):
        return self.api(p, "POST", "/v1/sessions/operator", {"attach_human": True, "connector_protocol": 1})["session_handle"]

    def send(self, p, text="COPYGUARD scratch history"):
        members = json.loads(self.command(p, ["chat", "members", "--json"]).stdout)["members"]
        channels = json.loads(self.command(p, ["chat", "channels", "--json"]).stdout)["channels"]
        to = next(m["id"] for m in members if m.get("kind") == "human")
        channel = next(c["id"] for c in channels if c["name"] == "global")
        return json.loads(self.command(p, ["chat", "send", "--channel", channel, "--to", to, "--text", text, "--json"]).stdout)

    def check_identity(self, p, d):
        h = self.api(p, "GET", "/health")
        st = p.stat()
        for item in (d, h):
            assert item.get("protocol_version") == 2, f"Expected protocol2 identity, got {item}"
            assert (item.get("project_root"), item.get("project_root_device"), item.get("project_root_inode")) == (str(p.resolve()), st.st_dev, st.st_ino), item
        dump(self.evidence / "identity.json", {"descriptor": d, "health": h})

    def I1(self):
        a = self.new("a")
        self.up(a)
        b = self.copy(a, "b")
        before = self.state(a)
        text = f"Another copy of this room is running from {a}. Stop it there with teamup server down before using this copy."
        # First refusal on old main is deliberately status: no destructive baseline action follows a failed oracle.
        for args in (["server", "status"], ["server", "status", "--json"],
                     ["chat", "send", "--channel", "chn_00000000000000000000000000", "--to", "mem_00000000000000000000000000", "--text", "must not arrive"],
                     ["server", "down"], ["server", "down", "--force"], ["webui"], ["destroy", "--yes"],
                     ["install", self.bin / "teamup-core"]):
            self.refused(b, args, text)
            assert self.state(a) == before, f"Original changed after {args}"
        self.refused(b, [b], text, executable=self.bin / "connector")
        assert self.state(a) == before
        dump(self.evidence / "original-unchanged.json", before)
        self.down(a)
        self.up(b)
        self.send(b)
        self.refused(a, ["server", "status"], f"Another copy of this room is running from {b}. Stop it there with teamup server down before using this copy.")

    def I2(self):
        a = self.new("a")
        self.up(a)
        self.down(a)
        b = self.copy(a, "b")
        assert not (b / ".teamup/run/runtime.json").exists(), "SETUP: stopped copy has a descriptor"
        self.up(a)
        before = self.state(a)
        text = f"Another copy of this room is running from {a}. Stop it there with teamup server down before using this copy."
        for args in (["server", "up", "-d"], ["server", "status"], ["server", "status", "--json"]):
            self.refused(b, args, text)
            assert self.state(a) == before

    def I3(self):
        a = self.new("existing")
        config = a / ".teamup/config"
        (config / "plugins").mkdir(parents=True, exist_ok=True)
        fake = self.root / "fake-claude"
        shutil.copy2(self.bin / "fake-claude", fake)
        dump(config / "plugins/teamup.session-manager.json", {"claude_binary": str(fake), "restart_policy": {"default": "last_state"}})
        dump(config / "templates.json", {"cg-worker": {"adapter": "claude-stream-json", "model": "sonnet", "reasoning_effort": "medium"}})
        self.up(a)
        sent = self.send(a)
        self.command(a, ["plugin", "enable", "teamup.session-manager", "--json"])
        handle = self.operator(a)
        deadline = time.monotonic() + 25
        host = None
        while time.monotonic() < deadline:
            host = next((h["host_id"] for h in self.api(a, "GET", "/v1/hosts", handle=handle).get("hosts", []) if h.get("report")), None)
            if host:
                break
            time.sleep(.1)
        assert host, "SETUP: session-manager host not ready"
        # Establish the event-consumer prerequisite using a real configuration
        # round trip, before admitting the worker that this fixture requires.
        # A host report alone precedes subscription (Bob's startup-gap probe).
        previous = next(h["reported_at"] for h in self.api(a, "GET", "/v1/hosts", handle=handle)["hosts"] if h["host_id"] == host)
        templates = json.loads((config / "templates.json").read_text())
        templates["cg-readiness-unused"] = dict(templates["cg-worker"])
        dump(config / "templates.json", templates)
        reloaded = self.command(a, ["config", "reload"])
        limit = time.monotonic() + 20
        readiness = None
        while time.monotonic() < limit:
            report = next((h for h in self.api(a, "GET", "/v1/hosts", handle=handle)["hosts"] if h["host_id"] == host), None)
            if report and report.get("reported_at", "") > previous:
                readiness = report
                break
            time.sleep(.1)
        assert readiness, "SETUP: host did not consume configuration/readiness event before worker creation"
        dump(self.evidence / "initial-host-readiness.json", {"previous_reported_at": previous, "reload": reloaded.stdout, "after": readiness,
             "method": "real config edit/reload followed by fresh host capability report; no worker admitted until consumer responds"})
        created = self.api(a, "POST", "/v1/workers", {"kind": "create", "idempotency_key": "cg-create", "args": {
            "host": host, "template": "cg-worker", "folder": str(a), "model": "sonnet", "effort": "medium", "display_name": "COPYGUARD worker", "description": "", "autocompact": "auto"}}, handle)
        member = created["member_id"]

        def running(after):
            limit = time.monotonic() + 30
            while time.monotonic() < limit:
                worker = self.api(a, "GET", f"/v1/members/{member}", handle=handle).get("worker", {}) or {}
                if worker.get("state") == "running" and worker.get("reported_at", "") > after:
                    return worker
                time.sleep(.1)
            raise AssertionError("Managed worker did not reconnect with fresh running evidence")

        initial = running("")
        self.down(a)
        self.command(a, ["install", self.bin / "teamup-core"])
        # Real self-update is confined to this case's disposable HOME.
        self.command(a, ["self-update", "--from", REPO], timeout=45)
        self.manager = self.root / "home/.local/bin/teamup"
        assert self.manager.is_file()
        d = self.up(a)
        handle = self.operator(a)
        fresh = running(initial["reported_at"])
        sub = a / "subfolder"
        sub.mkdir()
        link = self.root / "linked"
        link.symlink_to(a, target_is_directory=True)
        for path in (a, sub, link):
            status = json.loads(self.command(path, ["server", "status", "--json"]).stdout)
            assert status.get("pid") == d["pid"], status
        self.down(a)
        d = self.up(a)
        handle = self.operator(a)
        running(fresh["reported_at"])
        messages = self.command(a, ["chat", "history", "--json"]).stdout
        assert "COPYGUARD scratch history" in messages, messages
        dump(self.evidence / "existing-room.json", {"sent": sent, "member": member, "restart_pid": d["pid"], "worker": fresh})
        self.check_identity(a, d)

    def I4(self):
        a = self.new("a")
        self.up(a)
        b = self.copy(a, "b")
        before = self.state(a)
        command = ["bwrap", "--die-with-parent", "--unshare-net", "--unshare-pid", "--ro-bind", "/", "/", "--bind", str(self.root), str(self.root),
                   "--bind", str(self.evidence), str(self.evidence), "--proc", "/proc", "--dev", "/dev", "--",
                   sys.executable, str(Path(__file__).resolve()), "--inside", str(b), "--scratch", str(self.bin.parent), "--evidence", str(self.evidence)]
        self.command(self.root, command[1:], executable=command[0], timeout=40)
        assert self.state(a) == before, "Sandbox changed original"
        inside = json.loads((self.evidence / "namespace.json").read_text())
        assert inside["netns"] != os.readlink("/proc/self/ns/net"), inside
        assert inside["pidns"] != os.readlink("/proc/self/ns/pid"), inside
        assert inside["original_descriptor_pid"] != inside["copy_pid"], inside
        dump(self.evidence / "original-unchanged.json", before)

    def I5(self):
        a = self.new("before-move")
        self.up(a)
        b = self.root / "after-move"
        a.rename(b)
        self.projects.append(b)
        self.refused(b, ["server", "status"], f"This room's folder was moved from {a} while its server ran. Stop it with teamup server down, then use it again.")
        self.down(b)
        d = self.up(b)
        self.send(b)
        self.check_identity(b, d)

    def cleanup(self):
        # Only stop rooms this case started. Never invoke lifecycle against an unverified copied descriptor.
        errors = []
        for pid, ticks in self.pids.items():
            try:
                stat = Path(f"/proc/{pid}/stat").read_text().split(") ", 1)[1].split()
                if stat[19] == str(ticks) and stat[0] != "Z":
                    os.kill(pid, signal.SIGTERM)
            except ProcessLookupError:
                pass
            except FileNotFoundError:
                pass
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            remaining = []
            for pid, ticks in self.pids.items():
                try:
                    stat = Path(f"/proc/{pid}/stat").read_text().split(") ", 1)[1].split()
                    if stat[19] == str(ticks) and stat[0] != "Z":
                        remaining.append(pid)
                except FileNotFoundError:
                    pass
            if not remaining:
                break
            time.sleep(.05)
        else:
            errors.append({"remaining_pids": remaining})
        dump(self.evidence / "commands.json", self.commands)
        dump(self.evidence / "cleanup.json", {"errors": errors, "owned_pids": self.pids})
        return errors


def inside(args):
    b = Path(args.inside)
    c = Case.__new__(Case)
    c.ident, c.root = "I4-inner", b.parent
    c.evidence = Path(args.evidence) / "inner"
    c.evidence.mkdir()
    c.env = clean_env(b.parent / "inner-home")
    c.bin = Path(args.scratch) / "bin"
    c.manager = c.bin / "teamup"
    c.projects, c.pids, c.commands = [], {}, []
    before = c.descriptor(b)
    try:
        d = c.up(b)
        assert d["pid"] != before["pid"], "Sandbox reused original PID"
        c.send(b, "isolated copy message")
        dump(Path(args.evidence) / "namespace.json", {"netns": os.readlink("/proc/self/ns/net"), "pidns": os.readlink("/proc/self/ns/pid"), "copy_pid": d["pid"], "original_descriptor_pid": before["pid"]})
        c.down(b)
    finally:
        c.cleanup()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--case", choices=[f"I{i}" for i in range(1, 6)])
    ap.add_argument("--scratch")
    ap.add_argument("--evidence")
    ap.add_argument("--inside")
    ap.add_argument("--only", nargs="+", choices=[f"I{i}" for i in range(1, 6)], help="Bounded setup correction; default runs all five once")
    args = ap.parse_args()
    if args.inside:
        inside(args)
        return 0
    if args.case:
        c = Case(args.case, args.scratch, args.evidence)
        def deadline_stop(_sig, _frame):
            raise RuntimeError("SETUP: case exceeded120s")
        signal.signal(signal.SIGTERM, deadline_stop)
        start = time.monotonic()
        result = {"case": args.case, "status": "PASS"}
        try:
            getattr(c, args.case)()
        except Exception as e:
            result.update(status="FAIL" if isinstance(e, AssertionError) and not str(e).startswith("SETUP") else "SETUP", error=str(e), traceback=traceback.format_exc())
        finally:
            result["cleanup_errors"] = c.cleanup()
            result["seconds"] = time.monotonic() - start
            if result["cleanup_errors"]:
                result["status"] = "SETUP"
            dump(c.evidence / "result.json", result)
        print(json.dumps(result), flush=True)
        return 0 if result["status"] == "PASS" else 1

    stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime())
    evidence = WORK / "logs/copyguard" / stamp
    evidence.mkdir(parents=True)
    scratch = Path(tempfile.mkdtemp(prefix="cg-", dir="/var/tmp"))
    env = clean_env(scratch / "home")
    env["GOTMPDIR"] = str(scratch / "tmp")
    (scratch / "tmp").mkdir()
    (scratch / "bin").mkdir()
    manifest = {"head": subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=REPO, text=True).strip(),
                "scratch": str(scratch), "evidence": str(evidence), "argv": sys.argv, "retries": 0, "oracle_ruling": "Alice0032504", "tree_exclusions": [".teamup/run/lifecycle.lock", ".teamup/run/acquisition.lock", ".teamup/run own size/mtime only"]}
    try:
        mem = int(next(x.split()[1] for x in Path("/proc/meminfo").read_text().splitlines() if x.startswith("MemAvailable:"))) * 1024
        manifest["preflight"] = {"load": os.getloadavg()[0], "available_memory": mem, "disk": shutil.disk_usage(scratch).free}
        if mem < 4_000_000_000 or os.getloadavg()[0] >= 12 or shutil.disk_usage(scratch).free < 5_000_000_000:
            raise RuntimeError("resource floor failed")
        with (evidence / "build.log").open("w") as out:
            for source, target, tags in (("./cmd/teamup", "teamup", []), ("./cmd/teamup-core", "teamup-core", []),
                ("./acceptance/copyguard/connector", "connector", ["-tags=acceptance"]), ("./acceptance/followup/fake-claude", "fake-claude", ["-tags=acceptance"])):
                cmd = ["go", "build", "-p=2", *tags, "-o", str(scratch / "bin" / target), source]
                out.write(json.dumps(cmd) + "\n"); out.flush()
                subprocess.run(cmd, cwd=REPO, env=env, stdout=out, stderr=subprocess.STDOUT, check=True)
            seed = scratch / "seed"
            seed.mkdir()
            for args_ in (["init", seed], ["install", "--from", REPO, "--core", "--plugin", "webui", "--plugin", "session-manager"]):
                subprocess.run([str(scratch / "bin/teamup"), *map(str, args_)], cwd=seed, env=env, stdout=out, stderr=subprocess.STDOUT, check=True)
        manifest["binary_hashes"] = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in (scratch / "bin").iterdir()}

        def run_case(ident):
            cmd = [sys.executable, str(Path(__file__).resolve()), "--case", ident, "--scratch", str(scratch), "--evidence", str(evidence)]
            with (evidence / (ident + ".log")).open("w") as out:
                try:
                    child = subprocess.Popen(cmd, cwd=REPO, env=env, stdout=out, stderr=subprocess.STDOUT)
                    child.wait(timeout=120)
                except subprocess.TimeoutExpired:
                    # Let the case's finally block stop its exact owned servers.
                    child.terminate()
                    try:
                        child.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        child.kill()
                        child.wait()
                    result_path = evidence / ident / "result.json"
                    prior = json.loads(result_path.read_text()) if result_path.exists() else {}
                    dump(result_path, {**prior, "case": ident, "status": "SETUP", "error": "case exceeded120s"})
            return json.loads((evidence / ident / "result.json").read_text())
        with concurrent.futures.ThreadPoolExecutor(max_workers=5) as pool:
            manifest["results"] = list(pool.map(run_case, args.only or [f"I{i}" for i in range(1, 6)]))
    except Exception as e:
        manifest["setup_failure"] = str(e)
        manifest["traceback"] = traceback.format_exc()
    finally:
        # Retain failure artifacts outside the ephemeral runtime root.
        for case in scratch.glob("I*"):
            if case.is_dir():
                for project in case.iterdir():
                    state = project / ".teamup"
                    if state.is_dir():
                        target = evidence / "scratch-state" / case.name / project.name
                        shutil.copytree(state, target, ignore=shutil.ignore_patterns("programs"), dirs_exist_ok=True)
        shutil.rmtree(scratch)
        manifest["cleanup"] = {"scratch_removed": not scratch.exists()}
        dump(evidence / "manifest.json", manifest)
    print(json.dumps({"evidence": str(evidence), "results": [{k: r.get(k) for k in ("case", "status", "seconds", "error")} for r in manifest.get("results", [])], "setup_failure": manifest.get("setup_failure")}), flush=True)
    return 0 if not manifest.get("setup_failure") and all(r["status"] == "PASS" for r in manifest.get("results", [])) else 1


if __name__ == "__main__":
    sys.exit(main())
