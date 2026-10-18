import argparse
import importlib.util
import json
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).with_name("check-go-test-skips.py")
SPEC = importlib.util.spec_from_file_location("check_go_test_skips", SCRIPT)
MODULE = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(MODULE)


def event(action, package="example.test", test=None):
    value = {"Time": "2026-10-18T00:00:00Z", "Action": action, "Package": package}
    if test is not None:
        value["Test"] = test
    return json.dumps(value) + "\n"


class CheckGoTestSkipsTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.root = Path(self.directory.name)
        self.expected = self.root / "expected.txt"
        self.expected.write_text("", encoding="utf-8")

    def tearDown(self):
        self.directory.cleanup()

    def write_stream(self, text, name="root.jsonl"):
        path = self.root / name
        path.write_text(text, encoding="utf-8")
        return path

    def args(self, stream, *, required=(), stage="plain"):
        return argparse.Namespace(
            expected=self.expected,
            stage=stage,
            require_run=list(required),
            jsonl=[stream],
        )

    def test_exact_test_and_package_skips_match_stage_inventory(self):
        self.expected.write_text(
            "# reviewed skips\n"
            "plain\troot\texample.test\tTestConditional\n"
            "plain\troot\texample.unavailable\t<package>\n"
            "race\troot\texample.other\tTestRaceOnly\n",
            encoding="utf-8",
        )
        stream = self.write_stream(
            event("start")
            + event("run", test="TestConditional")
            + event("skip", test="TestConditional")
            + event("pass")
            + event("start", package="example.unavailable")
            + event("skip", package="example.unavailable")
        )
        MODULE.check(self.args(stream))

    def test_unexpected_and_missing_skips_fail(self):
        self.expected.write_text("plain\troot\texample.test\tTestExpected\n", encoding="utf-8")
        stream = self.write_stream(event("start") + event("skip") )
        with self.assertRaisesRegex(MODULE.CheckError, "missing=.*TestExpected.*unexpected"):
            MODULE.check(self.args(stream))

    def test_malformed_empty_and_truncated_streams_fail(self):
        cases = {
            "malformed": "{\n",
            "blank line": event("start") + "\n" + event("pass"),
            "non-object": "[]\n",
            "unknown action": event("mystery"),
            "empty": "",
            "unterminated package": event("start"),
            "unterminated test": event("start") + event("run", test="TestIncomplete") + event("pass"),
        }
        for name, text in cases.items():
            with self.subTest(name=name):
                stream = self.write_stream(text)
                with self.assertRaises(MODULE.CheckError):
                    MODULE.check(self.args(stream))

    def test_fail_event_is_rejected(self):
        stream = self.write_stream(event("start") + event("run", test="TestBroken") + event("fail", test="TestBroken"))
        with self.assertRaisesRegex(MODULE.CheckError, "failing Go test event"):
            MODULE.check(self.args(stream))

    def test_required_run_needs_run_and_pass(self):
        passing = self.write_stream(
            event("start") + event("run", test="TestRelease/plugin") + event("pass", test="TestRelease/plugin") + event("pass")
        )
        MODULE.check(self.args(passing, required=["TestRelease/plugin"]))

        skipped = self.write_stream(
            event("start") + event("run", test="TestRelease/plugin") + event("skip", test="TestRelease/plugin") + event("pass"),
            "skipped.jsonl",
        )
        self.expected.write_text("plain\tskipped\texample.test\tTestRelease/plugin\n", encoding="utf-8")
        with self.assertRaisesRegex(MODULE.CheckError, "did not pass"):
            MODULE.check(self.args(skipped, required=["TestRelease/plugin"]))

        missing_run = self.write_stream(event("start") + event("pass"), "missing-run.jsonl")
        self.expected.write_text("", encoding="utf-8")
        with self.assertRaisesRegex(MODULE.CheckError, "did not run"):
            MODULE.check(self.args(missing_run, required=["TestRelease/plugin"]))

    def test_duplicate_modules_and_inventory_rows_fail(self):
        first = self.write_stream(event("start") + event("pass"), "same.jsonl")
        second_dir = self.root / "other"
        second_dir.mkdir()
        second = second_dir / "same.jsonl"
        second.write_text(event("start") + event("pass"), encoding="utf-8")
        args = self.args(first)
        args.jsonl.append(second)
        with self.assertRaisesRegex(MODULE.CheckError, "duplicate module"):
            MODULE.check(args)

        self.expected.write_text(
            "plain\troot\texample.test\tTestA\nplain\troot\texample.test\tTestA\n",
            encoding="utf-8",
        )
        with self.assertRaisesRegex(MODULE.CheckError, "duplicate inventory"):
            MODULE.read_expected(self.expected, "plain")

    def test_release_inventory_is_sorted_documented_and_parseable(self):
        inventory = Path(__file__).parents[1] / "conformance" / "release-expected-skips.txt"
        lines = inventory.read_text(encoding="utf-8").splitlines()
        rows = []
        previous = ""
        for number, line in enumerate(lines, 1):
            if not line or line.startswith("#"):
                previous = line
                continue
            fields = line.split("\t")
            self.assertEqual(4, len(fields), f"line {number}")
            self.assertTrue(all(fields[:3]), f"line {number}")
            self.assertIn(fields[0], {"cgo", "plain", "privileged", "race", "release"})
            self.assertTrue(previous.startswith("# reason:"), f"line {number} lacks adjacent reason")
            self.assertIn("; authority:", previous, f"line {number}")
            self.assertIn("; owner:", previous, f"line {number}")
            if fields[3] == "<package>":
                fields[3] = ""
            else:
                self.assertTrue(fields[3], f"line {number}")
            rows.append(tuple(fields))
            previous = line
        self.assertEqual(sorted(rows), rows)
        self.assertEqual(len(rows), len(set(rows)))
        self.assertFalse(any(row[0] in {"release", "privileged"} for row in rows))
        by_stage = {
            stage: {row[1:] for row in rows if row[0] == stage}
            for stage in ("cgo", "plain", "race")
        }
        self.assertEqual(by_stage["plain"], by_stage["race"])
        self.assertEqual(
            by_stage["cgo"],
            by_stage["plain"]
            - {
                (
                    "discord-bridge-fixture",
                    "github.com/4piu/agent-teamup/plugins/discord-bridge/cmd/teamup-discord-bridge",
                    "",
                )
            },
        )
        for stage in ("cgo", "plain", "privileged", "race", "release"):
            parsed = MODULE.read_expected(inventory, stage)
            self.assertEqual({row for row in rows if row[0] == stage}, parsed)


if __name__ == "__main__":
    unittest.main()
