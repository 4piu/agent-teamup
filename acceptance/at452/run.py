#!/usr/bin/env python3
"""AT-452 acceptance: one word for one thing (terminal texts and the W-1 scan)."""

from __future__ import annotations

import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import traceback


class Failure(AssertionError):
    pass


class Run:
    def __init__(self) -> None:
        self.entry = Path(required("AT452_ENTRY")).resolve()
        self.checkout = Path(required("AT452_CHECKOUT")).resolve()
        self.root = Path(required("AT452_SCRATCH")).resolve()
        self.keep = os.environ.get("AT452_KEEP") == "1"
        if not self.entry.is_file() or not os.access(self.entry, os.X_OK):
            raise Failure(f"not an executable: {self.entry}")
        if not (self.checkout / "go.mod").is_file():
            raise Failure(f"not a Teamup checkout: {self.checkout}")
        if self.root.exists():
            remove_tree(self.root)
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
            remove_tree(self.root)


def remove_tree(path: Path) -> None:
    # The scratch home holds a read-only Go module cache.
    subprocess.run(["chmod", "-R", "u+w", str(path)], check=False)
    shutil.rmtree(path)


def required(name: str) -> str:
    value = os.environ.get(name)
    if not value:
        raise Failure(f"{name} is required")
    return value


def expect(condition: bool, message: str) -> None:
    if not condition:
        raise Failure(message)



def norm(text: str) -> str:
    return " ".join(text.split())


def has(output: str, wanted: str) -> bool:
    return norm(wanted) in norm(output)


def need(label: str, output: str, wanted: list[str], problems: list[str]) -> None:
    for item in wanted:
        if not has(output, item):
            problems.append(f"{label}: missing {item!r}")


def room(run: Run) -> Path:
    if not hasattr(run, "room_project"):
        project = run.project("room")
        run.setup(project)
        run.room_project = project  # type: ignore[attr-defined]
    return run.room_project  # type: ignore[attr-defined]


# ---- C-1: room catalog (T-1) ------------------------------------------------

LABELS = {
    "normal_delay_ms": ("Normal priority delay", None),
    "low_delay_ms": ("Low priority delay", None),
    "fetch_interval_ms": ("Message check interval", "How often an agent checks for waiting messages."),
    "dormant_probe_interval_ms": (None, "How often an idle agent looks for the room."),
    "max_message_bytes": (None, "Largest message text, in bytes."),
}


def find_key(node: object, key: str) -> list[dict[str, object]]:
    found: list[dict[str, object]] = []
    if isinstance(node, dict):
        if node.get("key") == key or node.get("name") == key:
            found.append(node)
        for value in node.values():
            found.extend(find_key(value, key))
    elif isinstance(node, list):
        for value in node:
            found.extend(find_key(value, key))
    return found


def c1_catalog(run: Run) -> None:
    project = room(run)
    shown = run.command(project, "config", "show", "--json").stdout
    data = json.loads(shown)
    problems: list[str] = []
    for key, (label, description) in LABELS.items():
        entries = find_key(data, key)
        if not entries:
            problems.append(f"{key}: not in config show --json")
            continue
        entry_text = json.dumps(entries)
        for wanted in (label, description):
            if wanted and wanted not in entry_text:
                problems.append(f"{key}: missing {wanted!r}")
    settings = project / ".teamup" / "config" / "settings.json"
    removed = ("wake_retry_min_ms", "wake_retry_max_ms", "wake_inbox_bytes")
    original = settings.read_text() if settings.exists() else "{}"
    try:
        settings.write_text(json.dumps({key: 1 for key in removed}))
        settings.chmod(0o600)
        reload = run.command(project, "config", "reload", check=False)
        out = reload.stdout + reload.stderr
        for key in removed:
            if key not in out:
                problems.append(f"config reload: no text for removed {key}")
        problems.extend(
            f"config reload: stale word {word!r}"
            for word in ("worker", "mailbox", "mail ")
            if word in out.lower()
        )
    finally:
        settings.write_text(original)
        settings.chmod(0o600)
    expect(not problems, "\n".join(problems))


# ---- C-2: help texts (T-3) --------------------------------------------------

HELP_ROWS = {
    ("send",): ["it arrives unread for each recipient", "Messages arrive with the recipient's next batch."],
    ("dismiss",): ["its unread messages are closed, and its managed agent is removed"],
    ("agent",): [
        "List agents with their badge, agent manager and model.",
        "Create a managed agent.",
        "Remove an agent. Defaults to keeping its conversation.",
    ],
    ("init",): ["Set up this folder as a Teamup project."],
    ("check",): ["project, app connection and plugin diagnostics."],
    ("connector", "claude"): ["project Teamup tools entry"],
}

HELP_ALL_ROWS = ["Show connected agent managers and their apps"]


def c2_help(run: Run) -> None:
    project = room(run)
    problems: list[str] = []
    for page, wanted in HELP_ROWS.items():
        out = run.command(project, "help", *page, check=False)
        need("help " + " ".join(page), out.stdout + out.stderr, wanted, problems)
    agent_pages = {
        "list": "List agents with their badge, agent manager and model.",
        "hosts": "List connected agent managers and the apps and models they offer.",
        "create": "Create a managed agent. Returns the admitted command without waiting for the agent manager.",
        "add": "Add an existing conversation as a managed agent.",
        "start": "Start an agent.",
        "stop": "Stop an agent.",
        "clear": "Clear an agent's conversation.",
        "compact": "Compact an agent's conversation.",
        "interrupt": "Stop the agent's current task.",
        "model": "Change an agent's model and effort.",
        "remove": "Remove an agent. Defaults to keeping its conversation.",
        "history": "Read an agent's commands, newest first.",
    }
    agent_text = run.command(project, "help", "agent", check=False)
    full = run.command(project, "help", "--all", check=False).stdout
    both = agent_text.stdout + full
    for name, wanted in agent_pages.items():
        if not has(both, wanted):
            problems.append(f"help agent {name}: missing {wanted!r}")
    need("help --all", full, HELP_ALL_ROWS, problems)
    expect(not problems, "\n".join(problems))


# ---- C-3: outputs and errors (T-3), real room -------------------------------

def c3_outputs(run: Run) -> None:
    project = room(run)
    problems: list[str] = []
    seen = run.command(project, "seen", "msg_2b78thj6ngz3n9hyqd3c53keag", check=False)
    need("seen", seen.stdout + seen.stderr, ["not among your messages"], problems)
    stop = run.command(project, "agent", "stop", "nobody", check=False)
    need("agent stop", stop.stdout + stop.stderr, ["No single agent is called nobody."], problems)
    start = run.command(project, "agent", "start", check=False)
    need("agent start", start.stdout + start.stderr, ["an agent ID or exact name is required"], problems)

    channels = json.loads(run.command(project, "channels", "--json").stdout)
    members = json.loads(run.command(project, "members", "--json").stdout)
    channel = first_id(channels, "chn_")
    member = first_id(members, "mem_")
    if channel and member:
        sent = run.command(project, "send", "--channel", channel, "--to", member, "--text", "hello", check=False)
        out = sent.stdout + sent.stderr
        if sent.returncode == 0:
            need("send", out, ["(retry key"], problems)
        big = "x" * (2 * 1024 * 1024)
        long = run.root / "long.txt"
        long.write_text(big)
        over = run.command(project, "send", "--channel", channel, "--to", member, "--text-file", str(long), check=False)
        need("send too long", over.stdout + over.stderr, ["Message text is too long or has invalid characters."], problems)
    else:
        problems.append("no channel or member in the scratch room")

    wanted_install = "connection installed for project"
    inst = run.command(project, "connector", "claude", "install", check=False)
    need("connector install", inst.stdout + inst.stderr, [wanted_install], problems)
    rem = run.command(project, "connector", "claude", "uninstall", check=False)
    need("connector uninstall", rem.stdout + rem.stderr, ["connection removed for project"], problems)
    expect(not problems, "\n".join(problems))


def first_id(node: object, prefix: str) -> str | None:
    if isinstance(node, str):
        return node if node.startswith(prefix) else None
    if isinstance(node, dict):
        for value in node.values():
            found = first_id(value, prefix)
            if found:
                return found
    if isinstance(node, list):
        for value in node:
            found = first_id(value, prefix)
            if found:
                return found
    return None


# ---- C-4: one word (A-1, W-1) -----------------------------------------------
# The closed list: W-1's words, and the exceptions Scope allows. A hit is
# changed by the developer; a text outside the spec's list is added here only
# on the design PM's ruling.

WORDS = re.compile(
    r"(?<![\w-])(mail|mailbox|worker|workers|BYOC|host|hosts|controller|controllers|"
    r"connector|connectors|adapter|adapters|binding|MCP|idempotency|UTF-8|session manager)(?![\w-])",
    re.IGNORECASE,
)
MASKS = [
    re.compile(r"teamup connector \w+ mcp\b"),
    # usage errors of the plumbing command the agent manager runs (Alice, W-1 ruling)
    re.compile(r"connector %s (install|uninstall)\b"),  # usage line naming the command (Alice)
    re.compile(r"Managed connectors need --project"),
    re.compile(r"Unknown managed connector argument"),
    re.compile(r"--[a-z][a-z-]*"),  # flag names
    re.compile(r"\bHOST:PORT\b"),
    re.compile(r"teamup (help )?connector\b"),  # command name
    re.compile(r"\bagent (list )?hosts\b"),  # command name
    re.compile(r"\| hosts \|"),
    re.compile(r"(?<![\w])/mcp\b"),  # slash command
    re.compile(r"\bconnector (claude|codex|opencode|copilot)\b"),  # command words
    # plumbing commands' error prefixes (Scope keeps the connector command names)
    re.compile(r"\b(run|prepare)( managed| BYOC)* \w+( BYOC)? connector( tool| bridge)?\b", re.IGNORECASE),
]


def hits(text: str) -> list[str]:
    for mask in MASKS:
        text = mask.sub(" ", text)
    return sorted({m.group(0).lower() for m in WORDS.finditer(text)})


def help_pages(run: Run, project: Path) -> dict[str, str]:
    pages: dict[str, str] = {}
    full = run.command(project, "help", "--all", check=False).stdout
    pages["help --all"] = full
    pages["help"] = run.command(project, "help", check=False).stdout
    labels: set[tuple[str, ...]] = set()
    for line in full.splitlines():
        match = re.match(r"^  (\S+(?: [a-z][\w-]*)?)\s{2,}", line)
        if match:
            parts = tuple(match.group(1).split())
            labels.add(parts)
            labels.add(parts[:1])
    for label in sorted(labels):
        out = run.command(project, "help", *label, check=False)
        pages["help " + " ".join(label)] = out.stdout + out.stderr
    return pages


def strip_label_column(text: str) -> str:
    # The command-label column of help lists is a command name, not prose.
    return "\n".join(re.sub(r"^(\s+)\S+(?: [a-z][\w-]*)?(\s{2,})", r"\1\2", line) for line in text.splitlines())


def c4a_runtime(run: Run) -> None:
    project = room(run)
    findings: list[str] = []
    pages = help_pages(run, project)
    pages["config show"] = run.command(project, "config", "show", check=False).stdout
    pages["config show --json"] = run.command(project, "config", "show", "--json", check=False).stdout
    for name, text in pages.items():
        words = hits(strip_label_column(text))
        if words:
            findings.append(f"{name}: {words}")
    expect(not findings, f"W-1 words in the terminal's output ({len(findings)} pages):\n" + "\n".join(findings))


STRING = re.compile(r'"((?:[^"\\\n]|\\.)*)"|`([^`]*)`')


def go_literals(path: Path) -> list[tuple[int, str]]:
    out: list[tuple[int, str]] = []
    text = path.read_text()
    for match in STRING.finditer(text):
        value = match.group(1) if match.group(1) is not None else match.group(2)
        line = text.count("\n", 0, match.start()) + 1
        out.append((line, value))
    return out


def prose(value: str) -> bool:
    return " " in value.strip() and not value.startswith(("/api", "http"))


def page_prose(value: str) -> bool:
    # Page strings also include class lists and code fragments; skip those.
    if not prose(value):
        return False
    return not re.search(r"[(){};=<>\[\]]|\?\.", re.sub(r"\$\{[^{}]*\}", " ", value))


def c4b_go_source(run: Run) -> None:
    files = sorted(
        [*run.checkout.glob("internal/cli/*.go"), *run.checkout.glob("cmd/teamup/*.go")]
    ) + [run.checkout / "internal" / "configprovider" / "keys.go"]
    findings: list[str] = []
    for path in files:
        if path.name.endswith("_test.go"):
            continue
        for line, value in go_literals(path):
            if prose(value):
                words = hits(value)
                if words:
                    findings.append(f"{path.relative_to(run.checkout)}:{line}: {words}: {norm(value)[:100]}")
    expect(not findings, f"W-1 words in Go source strings ({len(findings)}):\n" + "\n".join(findings))


JSX_TEXT = re.compile(r">([^<>{}\n]*[A-Za-z][^<>{}\n]*)<")


def c4c_page_source(run: Run) -> None:
    root = run.checkout / "plugins" / "webui" / "frontend" / "src"
    findings: list[str] = []
    for path in sorted([*root.rglob("*.ts"), *root.rglob("*.tsx")]):
        name = path.name
        if re.search(r"\.(test|spec)\.tsx?$", name) or name == "emoji-data.ts" or "__tests__" in path.parts:
            continue
        text = path.read_text()
        seen: list[tuple[int, str]] = []
        for match in STRING.finditer(text):
            value = match.group(1) if match.group(1) is not None else match.group(2)
            seen.append((text.count("\n", 0, match.start()) + 1, value))
        for match in JSX_TEXT.finditer(text):
            seen.append((text.count("\n", 0, match.start()) + 1, match.group(1)))
        for line, value in seen:
            if page_prose(value):
                words = hits(re.sub(r"\$\{[^{}]*\}", " ", value))
                if words:
                    findings.append(f"{path.relative_to(run.checkout)}:{line}: {words}: {norm(value)[:100]}")
    expect(not findings, f"W-1 words in page source strings ({len(findings)}):\n" + "\n".join(findings))


# ---- C-5: enable and disable (AT-454, E-1): no text a person reads says "turn on"/"turn off" for a plugin ----
TURN = re.compile(r"\bturn(?:s|ed|ing)?\b(?:\s+\S+){0,2}?\s+(?:on|off)\b|\bon or off\b", re.IGNORECASE)


# Browser notifications are not a plugin (Alice, AT-454 ruling): exactly these strings, not the file.
NOTIFICATION_OK = re.compile(r"^Couldn.t turn notifications on\. (Try again|Click to try again)\.$")


def turn_scan(run: Run, which: str) -> list[str]:
    root = run.checkout
    findings: list[str] = []
    if which == "go":
        files = sorted([*root.glob("internal/cli/*.go"), *root.glob("internal/cli/commandset/*.go"), *root.glob("cmd/teamup/*.go"), *root.glob("internal/httpapi/*.go")])
        for path in files:
            if path.name.endswith("_test.go"):
                continue
            for line, value in go_literals(path):
                if prose(value) and TURN.search(value):
                    findings.append(f"{path.relative_to(root)}:{line}: {norm(value)[:110]}")
    else:
        src = root / "plugins" / "webui" / "frontend" / "src"
        for path in sorted([*src.rglob("*.ts"), *src.rglob("*.tsx")]):
            if re.search(r"\.(test|spec)\.tsx?$", path.name) or path.name == "emoji-data.ts" or "__tests__" in path.parts:
                continue
            text = path.read_text()
            seen = [(text.count("\n", 0, m.start()) + 1, m.group(1) if m.group(1) is not None else m.group(2)) for m in STRING.finditer(text)]
            seen += [(text.count("\n", 0, m.start()) + 1, m.group(1)) for m in JSX_TEXT.finditer(text)]
            for line, value in seen:
                value = re.sub(r"\$\{[^{}]*\}", " ", value)
                if page_prose(value) and TURN.search(value) and not NOTIFICATION_OK.match(value.strip()):
                    findings.append(f"{path.relative_to(root)}:{line}: {norm(value)[:110]}")
    return findings


def c5a_runtime(run: Run) -> None:
    project = room(run)
    findings = [f"{name}: {m.group(0)!r}" for name, text in help_pages(run, project).items() if (m := TURN.search(text))]
    expect(not findings, "turn on/off in the terminal's output:\n" + "\n".join(findings))
    index = run.command(project, "help").stdout
    expect(has(index, "plugin Enable or disable plugins, and change their settings"), "help index line for plugin is not the Enable/Disable line")


def c5b_go(run: Run) -> None:
    found = turn_scan(run, "go")
    expect(not found, f"turn on/off in Go strings ({len(found)}):\n" + "\n".join(found))


def c5c_page(run: Run) -> None:
    found = turn_scan(run, "page")
    expect(not found, f"turn on/off in page strings ({len(found)}):\n" + "\n".join(found))



CASES = (
    ("C-1 room catalog", c1_catalog),
    ("C-2 help texts", c2_help),
    ("C-3 outputs and errors", c3_outputs),
    ("C-4a one word: terminal output", c4a_runtime),
    ("C-4b one word: Go source", c4b_go_source),
    ("C-4c one word: page source", c4c_page_source),
    ("C-5a enable/disable: terminal output", c5a_runtime),
    ("C-5b enable/disable: Go source", c5b_go),
    ("C-5c enable/disable: page source", c5c_page),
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
        return 0 if all(item["result"] == "PASS" for item in outcomes) else 1
    except Exception:
        traceback.print_exc()
        return 1
    finally:
        if run is not None and not run.keep:
            run.cleanup()


if __name__ == "__main__":
    raise SystemExit(main())
