#!/usr/bin/env python3
"""AT-435 integration acceptance for the built-in room-server profiler."""

from __future__ import annotations

import json
import os
from pathlib import Path
import re
import shutil
import signal
import stat
import subprocess
import sys
import time
import traceback
from typing import Callable


KINDS = ("cpu", "heap", "allocs", "goroutine", "mutex", "block")


class Failure(AssertionError):
    pass


class Run:
    def __init__(self) -> None:
        self.entry = Path(required("AT435_ENTRY")).resolve()
        self.core = Path(required("AT435_CORE")).resolve()
        self.root = Path(required("AT435_SCRATCH")).resolve()
        self.keep = os.environ.get("AT435_KEEP") == "1"
        self.project = self.root / "project"
        self.home = self.root / "home"
        self.tmp = self.root / "tmp"
        self.records: list[dict[str, object]] = []
        self.server_started = False

        for executable in (self.entry, self.core):
            if not executable.is_file() or not os.access(executable, os.X_OK):
                raise Failure(f"not an executable: {executable}")
        if self.root.exists():
            shutil.rmtree(self.root)
        self.project.mkdir(parents=True)
        self.home.mkdir(mode=0o700)
        self.tmp.mkdir(mode=0o700)

        self.env = {
            key: value
            for key, value in os.environ.items()
            if not key.startswith("TEAMUP_")
            and key not in {"HOME", "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"}
        }
        self.env.update(
            {
                "HOME": str(self.home),
                "TMPDIR": str(self.tmp),
                "XDG_CACHE_HOME": str(self.home / ".cache"),
                "XDG_CONFIG_HOME": str(self.home / ".config"),
                "XDG_DATA_HOME": str(self.home / ".local" / "share"),
                "TEAMUP_ENABLE_TEST_COMMANDS": "1",
            }
        )

    def command(
        self,
        *args: str,
        env: dict[str, str] | None = None,
        timeout: float = 30,
        check: bool = True,
        cwd: Path | None = None,
    ) -> subprocess.CompletedProcess[str]:
        command = [str(self.entry), *args]
        started = time.monotonic()
        result = subprocess.run(
            command,
            cwd=cwd or self.project,
            env=env or self.env,
            text=True,
            capture_output=True,
            timeout=timeout,
        )
        elapsed = time.monotonic() - started
        self.records.append(
            {
                "command": command,
                "cwd": str(cwd or self.project),
                "returncode": result.returncode,
                "seconds": round(elapsed, 3),
                "stdout": result.stdout,
                "stderr": result.stderr,
            }
        )
        if check and result.returncode != 0:
            raise Failure(
                f"command failed ({result.returncode}): {' '.join(command)}\n"
                f"stdout: {result.stdout}\nstderr: {result.stderr}"
            )
        return result

    def initialize(self) -> None:
        self.command("init", str(self.project), cwd=self.project.parent)
        self.command("install", str(self.core))

    def start(self, profiling: bool) -> None:
        env = dict(self.env)
        if profiling:
            env["TEAMUP_PROFILING"] = "1"
        else:
            env.pop("TEAMUP_PROFILING", None)
        self.command("server", "up", "-d", env=env, timeout=40)
        self.server_started = True
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            status_result = self.command("server", "status", "--json", check=False)
            if status_result.returncode == 0:
                status_doc = json.loads(status_result.stdout)
                if status_doc.get("reachable"):
                    return
            time.sleep(0.1)
        raise Failure("scratch server did not become reachable")

    def stop(self) -> None:
        if not self.server_started:
            return
        self.command("server", "down", "--force", timeout=20, check=False)
        self.server_started = False

    def profile(
        self,
        kind: str,
        *,
        seconds: int | None = None,
        output: Path | None = None,
        as_json: bool = True,
        timeout: float = 40,
    ) -> tuple[subprocess.CompletedProcess[str], float]:
        args = ["diagnostics", "profile", kind]
        if seconds is not None:
            args += ["--seconds", str(seconds)]
        if output is not None:
            args += ["--out", str(output)]
        if as_json:
            args.append("--json")
        started = time.monotonic()
        result = self.command(*args, timeout=timeout)
        return result, time.monotonic() - started

    def latest_start_line(self) -> str:
        path = self.project / ".teamup" / "logs" / "server.log"
        lines = [line for line in path.read_text().splitlines() if " starting at " in line]
        if not lines:
            raise Failure(f"no startup record in {path}")
        return lines[-1]

    def write_results(self, outcomes: list[dict[str, object]]) -> None:
        document = {
            "entry": str(self.entry),
            "core": str(self.core),
            "project": str(self.project),
            "outcomes": outcomes,
            "commands": self.records,
        }
        self.root.mkdir(parents=True, exist_ok=True)
        (self.root / "results.json").write_text(json.dumps(document, indent=2) + "\n")

    def cleanup(self) -> None:
        self.stop()
        if not self.keep and self.root.exists():
            # results.json is copied by the invoking evidence wrapper before a
            # normal cleanup. Direct diagnostic runs can retain it with KEEP.
            shutil.rmtree(self.root)


def required(name: str) -> str:
    value = os.environ.get(name)
    if not value:
        raise Failure(f"{name} is required")
    return value


def expect(condition: bool, message: str) -> None:
    if not condition:
        raise Failure(message)


def json_result(result: subprocess.CompletedProcess[str]) -> dict[str, object]:
    try:
        return json.loads(result.stdout)
    except json.JSONDecodeError as error:
        raise Failure(f"invalid JSON output: {result.stdout!r}") from error


def check_pprof(run: Run, path: Path) -> None:
    result = subprocess.run(
        ["go", "tool", "pprof", "-top", str(path)],
        cwd=run.project,
        env=run.env,
        text=True,
        capture_output=True,
        timeout=20,
    )
    run.records.append(
        {
            "command": ["go", "tool", "pprof", "-top", str(path)],
            "cwd": str(run.project),
            "returncode": result.returncode,
            "stdout": result.stdout,
            "stderr": result.stderr,
        }
    )
    expect(result.returncode == 0, f"pprof could not read {path}: {result.stderr}")


def a2_each_kind(run: Run) -> None:
    outputs = run.root / "profiles"
    outputs.mkdir(mode=0o700)
    for kind in KINDS:
        path = outputs / f"{kind}.pb.gz"
        result, elapsed = run.profile(kind, seconds=2 if kind == "cpu" else None, output=path)
        doc = json_result(result)
        expect(doc.get("kind") == kind, f"{kind}: wrong kind in JSON")
        expect(Path(str(doc.get("path"))).resolve() == path.resolve(), f"{kind}: wrong output path")
        expect(isinstance(doc.get("bytes"), int) and int(doc["bytes"]) > 0, f"{kind}: empty profile")
        expect(doc.get("seconds") == (2 if kind == "cpu" else None), f"{kind}: wrong seconds")
        expect(path.is_file() and path.stat().st_size == doc["bytes"], f"{kind}: file size mismatch")
        if kind == "cpu":
            expect(2 <= elapsed <= 4, f"cpu elapsed {elapsed:.3f}s, want 2–4s")
        check_pprof(run, path)


def start_cpu(run: Run, seconds: int, output: Path) -> subprocess.Popen[str]:
    process = subprocess.Popen(
        [
            str(run.entry),
            "diagnostics",
            "profile",
            "cpu",
            "--seconds",
            str(seconds),
            "--out",
            str(output),
        ],
        cwd=run.project,
        env=run.env,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    assert process.stdout is not None
    progress = process.stdout.readline()
    run.records.append({"command": list(process.args), "progress": progress})
    expect(progress == f"Recording CPU for {seconds} s…\n", f"missing CPU progress line: {progress!r}")
    return process


def finish_process(run: Run, process: subprocess.Popen[str], timeout: float) -> tuple[int, str, str]:
    stdout, stderr = process.communicate(timeout=timeout)
    run.records.append(
        {
            "command": list(process.args),
            "returncode": process.returncode,
            "stdout_after_progress": stdout,
            "stderr": stderr,
        }
    )
    return int(process.returncode), stdout, stderr


def a3_cpu_mutex(run: Run) -> None:
    first = start_cpu(run, 3, run.root / "cpu-first.pb.gz")
    try:
        second = run.command(
            "diagnostics",
            "profile",
            "cpu",
            "--seconds",
            "1",
            "--out",
            str(run.root / "cpu-busy.pb.gz"),
            timeout=10,
            check=False,
        )
        expect(second.returncode == 1, f"concurrent CPU returned {second.returncode}, want 1")
        expect(
            "A CPU profile is already being recorded." in second.stderr,
            f"wrong concurrent CPU error: {second.stderr!r}",
        )
        code, _, stderr = finish_process(run, first, 8)
        expect(code == 0, f"first CPU failed: {stderr}")
    finally:
        if first.poll() is None:
            first.terminate()
            first.wait(timeout=5)
    run.profile("cpu", seconds=1, output=run.root / "cpu-after.pb.gz", timeout=10)


def a4_cancel_frees_slot(run: Run) -> None:
    cancelled = start_cpu(run, 30, run.root / "cpu-cancelled.pb.gz")
    time.sleep(1)
    cancelled.send_signal(signal.SIGTERM)
    code, _, _ = finish_process(run, cancelled, 5)
    expect(code != 0, "cancelled client unexpectedly reported success")
    started = time.monotonic()
    result, _ = run.profile("cpu", seconds=1, output=run.root / "cpu-after-cancel.pb.gz", timeout=6)
    elapsed = time.monotonic() - started
    expect(result.returncode == 0, "CPU slot was not reusable after disconnect")
    expect(elapsed <= 2.5, f"replacement CPU took {elapsed:.3f}s; slot did not free promptly")


def a6_files(run: Run) -> None:
    result, _ = run.profile("heap", output=None)
    doc = json_result(result)
    path = Path(str(doc["path"])).resolve()
    directory = (run.project / ".teamup" / "logs" / "profiles").resolve()
    expect(path.parent == directory, f"default path {path} is not under {directory}")
    expect(stat.S_IMODE(directory.stat().st_mode) == 0o700, "profile directory mode is not 0700")
    expect(stat.S_IMODE(path.stat().st_mode) == 0o600, "profile file mode is not 0600")

    existing = run.root / "existing.pb.gz"
    sentinel = b"do not replace\n"
    existing.write_bytes(sentinel)
    result = run.command(
        "diagnostics",
        "profile",
        "heap",
        "--out",
        str(existing),
        check=False,
    )
    expect(result.returncode == 1, f"existing output returned {result.returncode}, want 1")
    expect(result.stderr.strip() == f"{existing} already exists.", f"wrong existing-output error: {result.stderr!r}")
    expect(existing.read_bytes() == sentinel, "existing output was changed")


def a7_developer_only(run: Run) -> None:
    index = run.command("help").stdout
    expect("diagnostics profile" not in index.lower(), "profile command leaked into help index")
    help_page = run.command("help", "diagnostics", "profile").stdout
    expect(
        "teamup diagnostics profile KIND [--seconds N] [--out PATH] [--json]" in help_page,
        "direct profile help page is missing its usage",
    )
    config = run.command("config", "show").stdout
    expect("profiling" not in config.lower(), "profiling leaked into config show")
    diagnostics = run.command("diagnostics").stdout
    expect("profiling" not in diagnostics.lower(), "profiling leaked into diagnostics")

    run.stop()
    run.start(False)
    off_line = run.latest_start_line()
    expect(not off_line.endswith(" (profiling on)"), f"off startup line has profiling suffix: {off_line}")
    run.stop()
    run.start(True)
    on_line = run.latest_start_line()
    expect(on_line.endswith(" (profiling on)"), f"on startup line lacks exact suffix: {on_line}")


def a8_no_listener(run: Run) -> None:
    # Prove that this is the profiled server before inspecting its descriptors.
    run.profile("heap", output=run.root / "listener-proof.pb.gz")
    status_doc = json.loads(run.command("server", "status", "--json").stdout)
    pid = int(status_doc["pid"])
    result = subprocess.run(
        ["ss", "-H", "-ltnup"],
        env=run.env,
        text=True,
        capture_output=True,
        timeout=10,
    )
    run.records.append(
        {
            "command": ["ss", "-H", "-ltnup"],
            "returncode": result.returncode,
            "stdout": result.stdout,
            "stderr": result.stderr,
            "server_pid": pid,
        }
    )
    expect(result.returncode == 0, f"ss failed: {result.stderr}")
    owned = [line for line in result.stdout.splitlines() if re.search(rf"\bpid={pid},", line)]
    expect(not owned, f"profiled server PID {pid} owns a listening network socket: {owned}")


def main() -> int:
    run = Run()
    outcomes: list[dict[str, object]] = []
    cases: tuple[tuple[str, Callable[[Run], None]], ...] = (
        ("A-7 developer-only surface and startup record", a7_developer_only),
        ("A-2 all profile kinds", a2_each_kind),
        ("A-3 one CPU profile at a time", a3_cpu_mutex),
        ("A-4 disconnect frees CPU slot", a4_cancel_frees_slot),
        ("A-6 file paths and modes", a6_files),
        ("A-8 no listener", a8_no_listener),
    )
    try:
        run.initialize()
        for name, case in cases:
            started = time.monotonic()
            try:
                case(run)
            except Exception as error:  # keep every first failure in one run
                outcomes.append(
                    {
                        "case": name,
                        "status": "failed",
                        "seconds": round(time.monotonic() - started, 3),
                        "error": str(error),
                        "traceback": traceback.format_exc(),
                    }
                )
                print(f"FAIL {name}: {error}")
            else:
                outcomes.append(
                    {
                        "case": name,
                        "status": "passed",
                        "seconds": round(time.monotonic() - started, 3),
                    }
                )
                print(f"PASS {name}")
        run.write_results(outcomes)
        failed = sum(item["status"] == "failed" for item in outcomes)
        print(f"RESULT {len(outcomes) - failed} passed, {failed} failed")
        return 1 if failed else 0
    finally:
        # Keep direct-run evidence until the caller has copied results.json.
        run.stop()
        if not run.keep:
            print(f"scratch retained for evidence copy: {run.root}")


if __name__ == "__main__":
    sys.exit(main())
