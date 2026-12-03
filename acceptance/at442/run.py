#!/usr/bin/env python3
"""AT-442 integration acceptance for the renamed command surface."""

from __future__ import annotations

import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import traceback


HELP = """Usage: teamup <command> [options]

Start and stop
  setup          Set up Teamup in this folder and start the room
  start          Start the room
  stop           Stop the room
  status         Is the room running, and where to open it
  open           Open the room in your browser

Agents
  agent list     The agents and what each is doing now
  agent create   Create a new agent
  agent add      Add an existing conversation as an agent
  agent model    Change an agent's model
  agent remove   Remove an agent
                 more: teamup help agent

Messages
  inbox          Read your new messages
  send           Send a message
  history        Search past messages
  channels       List the channels

Maintenance
  update         Update Teamup in this project
  plugin         Enable or disable plugins, and change their settings
  check          Find problems and collect a report
  delete         Remove Teamup from this project

Every command, including expert ones: teamup help --all
"""

REMOVED = (
    ("worker",),
    ("chat",),
    ("diagnostics",),
    ("destroy",),
    ("webui",),
    ("server", "up"),
    ("server", "down"),
    ("server", "status"),
    ("enable",),
    ("disable",),
    ("configure",),
)

GIT_STALE_TEXT = (
    r"teamup (worker|chat|diagnostics|destroy|webui)([^[:alnum:]_]|$)"
    r"|server (up|down|status)([^[:alnum:]_]|$)"
)


class Failure(AssertionError):
    pass


class Run:
    def __init__(self) -> None:
        self.entry = Path(required("AT442_ENTRY")).resolve()
        self.checkout = Path(required("AT442_CHECKOUT")).resolve()
        self.root = Path(required("AT442_SCRATCH")).resolve()
        self.keep = os.environ.get("AT442_KEEP") == "1"
        if not self.entry.is_file() or not os.access(self.entry, os.X_OK):
            raise Failure(f"not an executable: {self.entry}")
        if not (self.checkout / "go.mod").is_file():
            raise Failure(f"not a Teamup checkout: {self.checkout}")
        if self.root.exists():
            shutil.rmtree(self.root)
        self.root.mkdir(parents=True)
        self.home = self.root / "home"
        self.tmp = self.root / "tmp"
        self.home.mkdir(mode=0o700)
        self.tmp.mkdir(mode=0o700)
        self.records: list[dict[str, object]] = []
        self.projects: list[Path] = []
        self.env = {
            key: value
            for key, value in os.environ.items()
            if not key.startswith("TEAMUP_")
            and key
            not in {
                "HOME",
                "NO_COLOR",
                "TMPDIR",
                "XDG_CACHE_HOME",
                "XDG_CONFIG_HOME",
                "XDG_DATA_HOME",
            }
        }
        self.env.update(
            {
                "HOME": str(self.home),
                "NO_COLOR": "1",
                "TMPDIR": str(self.tmp),
                "XDG_CACHE_HOME": str(self.home / ".cache"),
                "XDG_CONFIG_HOME": str(self.home / ".config"),
                "XDG_DATA_HOME": str(self.home / ".local" / "share"),
            }
        )

    def command(
        self,
        project: Path,
        *args: str,
        check: bool = True,
        timeout: float = 90,
    ) -> subprocess.CompletedProcess[str]:
        project.mkdir(parents=True, exist_ok=True)
        command = [str(self.entry), *args]
        result = subprocess.run(
            command,
            cwd=project,
            env=self.env,
            text=True,
            capture_output=True,
            timeout=timeout,
        )
        self.records.append(
            {
                "command": command,
                "cwd": str(project),
                "returncode": result.returncode,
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

    def project(self, name: str) -> Path:
        path = self.root / name
        path.mkdir()
        self.projects.append(path)
        return path

    def setup(
        self,
        project: Path,
        source: Path | None = None,
        *,
        check: bool = True,
    ) -> subprocess.CompletedProcess[str]:
        return self.command(
            project,
            "setup",
            "--from",
            str(source or self.checkout),
            "--connect",
            "none",
            check=check,
            timeout=180,
        )

    def initialize_core(self, project: Path) -> None:
        self.command(project, "init", str(project), timeout=30)
        self.command(
            project,
            "install",
            "--from",
            str(self.checkout),
            "--core",
            timeout=180,
        )

    def stop(self, project: Path) -> None:
        self.command(project, "stop", "--force", check=False, timeout=30)

    def finish(self, outcomes: list[dict[str, object]]) -> None:
        (self.root / "results.json").write_text(
            json.dumps({"outcomes": outcomes, "commands": self.records}, indent=2) + "\n"
        )

    def cleanup(self) -> None:
        for project in self.projects:
            self.stop(project)
        if not self.keep and self.root.exists():
            shutil.rmtree(self.root)


def required(name: str) -> str:
    value = os.environ.get(name)
    if not value:
        raise Failure(f"{name} is required")
    return value


def expect(condition: bool, message: str) -> None:
    if not condition:
        raise Failure(message)


def c1_help(run: Run) -> None:
    project = run.project("help")
    result = run.command(project, "help")
    expect(result.stdout == HELP, f"help index differs:\n{result.stdout}")
    expect(result.stderr == "", f"help wrote stderr: {result.stderr!r}")

    complete = run.command(project, "help", "--all").stdout
    lines = [
        match.group(1)
        for line in complete.splitlines()
        if (match := re.match(r"^  (\S+(?: \S+)?)\s{2,}", line))
    ]
    duplicates = sorted({line for line in lines if lines.count(line) > 1})
    expect(not duplicates, f"help --all repeats command labels: {duplicates}")
    expect("__server-child" not in complete and "__test" not in complete, "hidden command in help --all")
    expect(max(map(len, complete.splitlines())) <= 80, "help --all has a line wider than 80 columns")


def c4_removed(run: Run) -> None:
    project = run.project("removed")
    run.initialize_core(project)
    for args in REMOVED:
        result = run.command(project, *args, check=False)
        name = " ".join(args)
        expect(result.returncode == 2, f"{name}: exit {result.returncode}, want 2")
        expect(
            result.stderr == f'Unknown command "{name}". See "teamup help".\n',
            f"{name}: wrong error {result.stderr!r}",
        )


def assert_step_lines(output: str, expected: list[str], room_line: str) -> None:
    lines = output.splitlines()
    expect(lines[:4] == expected, f"wrong setup steps: {lines[:4]!r}")
    expect(lines == [*expected, room_line], f"wrong setup output: {lines!r}")


def c5_setup(run: Run) -> None:
    project = run.project("setup-success")
    first = run.setup(project)
    assert_step_lines(
        first.stdout,
        [
            "✓ Set up this folder",
            "✓ Install Teamup",
            "– Connect coding tools (skipped)",
            "✓ Start the room",
        ],
        "Room running.",
    )
    second = run.setup(project)
    assert_step_lines(
        second.stdout,
        [
            "– Set up this folder (already done)",
            "– Install Teamup (already done)",
            "– Connect coding tools (skipped)",
            "– Start the room (already done)",
        ],
        "Room running.",
    )

    resume = run.project("setup-resume")
    missing = run.root / "source-later"
    failed = run.setup(resume, missing, check=False)
    expect(failed.returncode == 1, f"failed setup exit {failed.returncode}, want 1")
    failure_lines = failed.stdout.splitlines()
    expect(failure_lines[0] == "✓ Set up this folder", f"init did not finish first: {failure_lines!r}")
    expect(failure_lines[1].startswith("✗ Install Teamup:"), f"install failure not reported: {failure_lines!r}")
    missing.symlink_to(run.checkout, target_is_directory=True)
    continued = run.setup(resume, missing)
    assert_step_lines(
        continued.stdout,
        [
            "– Set up this folder (already done)",
            "✓ Install Teamup",
            "– Connect coding tools (skipped)",
            "✓ Start the room",
        ],
        "Room running.",
    )


def c6_plain(run: Run) -> None:
    unready = run.project("plain-unready")
    result = run.command(unready)
    expect(
        result.stdout
        == "Teamup isn't set up in this folder.\n"
        "  teamup setup    Set it up and start the room\n"
        "All commands: teamup help\n",
        f"wrong unready output: {result.stdout!r}",
    )

    stopped = run.project("plain-room")
    run.setup(stopped)
    run.stop(stopped)
    result = run.command(stopped)
    expect(
        result.stdout
        == f"Teamup · {stopped.name} · stopped\n"
        "  teamup start    Start the room\n"
        "All commands: teamup help\n",
        f"wrong stopped output: {result.stdout!r}",
    )

    started = run.command(stopped, "start", timeout=60)
    expect(started.stdout == "Room running.\n", f"wrong start room line: {started.stdout!r}")
    result = run.command(stopped)
    expect(
        result.stdout
        == f"Teamup · {stopped.name} · running\n"
        "  Room     not open: run teamup open\n"
        "  Agents   none yet\n"
        "\n"
        "Common\n"
        "  teamup open         Open the room in your browser\n"
        "  teamup inbox        Read your new messages\n"
        "  teamup send         Send a message\n"
        "  teamup agent list   See what each agent is doing\n"
        "\n"
        "All commands: teamup help\n",
        f"wrong running output: {result.stdout!r}",
    )


def c8_shipped_text(run: Run) -> None:
    command = [
        "git",
        "-C",
        str(run.checkout),
        "grep",
        "-n",
        "-I",
        "-E",
        GIT_STALE_TEXT,
        "--",
        "internal",
        "cmd",
        "plugins",
        "protocol",
        "docs",
        "README.md",
    ]
    result = subprocess.run(command, text=True, capture_output=True)
    run.records.append(
        {
            "command": command,
            "cwd": str(run.checkout),
            "returncode": result.returncode,
            "stdout": result.stdout,
            "stderr": result.stderr,
        }
    )
    expect(result.returncode in {0, 1}, f"git grep failed: {result.stderr}")

    findings: list[str] = []
    for match in result.stdout.splitlines():
        name, number, line = match.split(":", 2)
        path = Path(name)
        test_owned = (
            path.name.endswith("_test.go")
            or path.name.endswith((".test.ts", ".test.tsx", ".spec.ts", ".spec.tsx"))
            or any(part in {"testdata", "tests", "browser-tests", "__tests__"} for part in path.parts)
        )
        # Versioned migration bytes are schema, not user-visible shipped text;
        # changing even a comment would invalidate existing-room checksums.
        immutable_migration = path.match("internal/storage/migrations/*.sql")
        if test_owned or immutable_migration:
            continue
        findings.append(f"{name}:{number}:{line.strip()[:240]}")
    expect(not findings, "stale shipped command names:\n" + "\n".join(findings))


CASES = (
    ("C-1 help", c1_help),
    ("C-4 removed names", c4_removed),
    ("C-5 setup", c5_setup),
    ("C-6 plain command", c6_plain),
    ("C-8 shipped text", c8_shipped_text),
)


def main() -> int:
    run: Run | None = None
    outcomes: list[dict[str, object]] = []
    try:
        run = Run()
        for name, case in CASES:
            try:
                case(run)
                outcomes.append({"case": name, "result": "PASS"})
                print(f"PASS {name}")
            except Exception as error:
                outcomes.append({"case": name, "result": "FAIL", "error": str(error)})
                print(f"FAIL {name}: {error}", file=sys.stderr)
        run.finish(outcomes)
        return 0 if len(outcomes) == len(CASES) and all(item["result"] == "PASS" for item in outcomes) else 1
    except Exception:
        traceback.print_exc()
        return 1
    finally:
        if run is not None and not run.keep:
            run.cleanup()


if __name__ == "__main__":
    raise SystemExit(main())
