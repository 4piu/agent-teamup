#!/usr/bin/env python3
"""Validate Go test JSON streams against an exact, reviewed skip inventory."""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path


TERMINAL_ACTIONS = {"pass", "fail", "skip"}
KNOWN_ACTIONS = TERMINAL_ACTIONS | {"start", "run", "pause", "cont", "output", "bench"}
PACKAGE_SKIP = "<package>"


class CheckError(Exception):
    pass


def module_name(path: Path) -> str:
    name = path.name
    return name[:-6] if name.endswith(".jsonl") else name


def read_expected(path: Path, stage: str) -> set[tuple[str, str, str, str]]:
    expected: set[tuple[str, str, str, str]] = set()
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except OSError as exc:
        raise CheckError(f"read expected inventory {path}: {exc}") from exc
    for number, raw in enumerate(lines, 1):
        if not raw or raw.startswith("#"):
            continue
        fields = raw.split("\t")
        if len(fields) != 4 or any(not value for value in fields[:3]):
            raise CheckError(f"{path}:{number}: expected stage<TAB>module<TAB>package<TAB>test")
        if fields[3] == PACKAGE_SKIP:
            fields[3] = ""
        elif not fields[3]:
            raise CheckError(f"{path}:{number}: encode an empty package-skip test as {PACKAGE_SKIP}")
        row = tuple(fields)
        if row in expected:
            raise CheckError(f"{path}:{number}: duplicate inventory row: {raw}")
        if fields[0] == stage:
            expected.add(row)
    return expected


def read_streams(
    paths: list[Path], stage: str
) -> tuple[set[tuple[str, str, str, str]], set[str], set[str]]:
    skips: set[tuple[str, str, str, str]] = set()
    runs: set[str] = set()
    passes: set[str] = set()
    modules: set[str] = set()
    started_packages: set[tuple[str, str]] = set()
    terminal_packages: set[tuple[str, str]] = set()
    running_tests: set[tuple[str, str, str]] = set()
    terminal_tests: set[tuple[str, str, str]] = set()

    for path in paths:
        module = module_name(path)
        if module in modules:
            raise CheckError(f"duplicate module name {module!r} from JSONL filenames")
        modules.add(module)
        try:
            source = path.open(encoding="utf-8")
        except OSError as exc:
            raise CheckError(f"read JSONL {path}: {exc}") from exc
        with source:
            saw_event = False
            for number, raw in enumerate(source, 1):
                if not raw.strip():
                    raise CheckError(f"{path}:{number}: blank line in JSONL stream")
                try:
                    event = json.loads(raw)
                except json.JSONDecodeError as exc:
                    raise CheckError(f"{path}:{number}: malformed JSON: {exc.msg}") from exc
                if not isinstance(event, dict):
                    raise CheckError(f"{path}:{number}: event is not an object")
                action = event.get("Action")
                package = event.get("Package")
                test = event.get("Test", "")
                if not isinstance(action, str) or not isinstance(package, str) or not package:
                    raise CheckError(f"{path}:{number}: event lacks string Action and Package")
                if action not in KNOWN_ACTIONS:
                    raise CheckError(f"{path}:{number}: unknown Go test action: {action!r}")
                if not isinstance(test, str):
                    raise CheckError(f"{path}:{number}: Test is not a string")
                saw_event = True
                package_key = (module, package)
                test_key = (module, package, test)
                if action == "start":
                    started_packages.add(package_key)
                if action == "run" and test:
                    running_tests.add(test_key)
                    runs.add(test)
                if action in TERMINAL_ACTIONS:
                    if test:
                        terminal_tests.add(test_key)
                    else:
                        terminal_packages.add(package_key)
                if action == "pass" and test:
                    passes.add(test)
                if action == "skip":
                    skips.add((stage, module, package, test))
                if action == "fail":
                    label = f"{package}/{test}" if test else package
                    raise CheckError(f"{path}:{number}: failing Go test event: {label}")
            if not saw_event:
                raise CheckError(f"{path}: empty JSONL stream")

    unterminated_packages = sorted(started_packages - terminal_packages)
    if unterminated_packages:
        raise CheckError(f"truncated JSONL: packages lack terminal events: {unterminated_packages}")
    unterminated_tests = sorted(running_tests - terminal_tests)
    if unterminated_tests:
        raise CheckError(f"truncated JSONL: tests lack terminal events: {unterminated_tests}")
    return skips, runs, passes


def check(args: argparse.Namespace) -> None:
    expected = read_expected(args.expected, args.stage)
    actual, runs, passes = read_streams(args.jsonl, args.stage)
    if actual != expected:
        missing = sorted(expected - actual)
        unexpected = sorted(actual - expected)
        raise CheckError(f"skip inventory mismatch: missing={missing}; unexpected={unexpected}")
    for test in args.require_run:
        if test not in runs:
            raise CheckError(f"required test did not run: {test}")
        if test not in passes:
            raise CheckError(f"required test did not pass: {test}")


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--expected", required=True, type=Path)
    parser.add_argument("--stage", required=True)
    parser.add_argument("--require-run", action="append", default=[])
    parser.add_argument("jsonl", nargs="+", type=Path)
    return parser.parse_args(argv)


def main(argv: list[str]) -> int:
    try:
        check(parse_args(argv))
    except CheckError as exc:
        print(f"check-go-test-skips: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
