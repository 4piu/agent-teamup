"""Exercise the dev-release decision against real Git histories."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest


CHECK_CURRENT = Path(__file__).resolve().with_name("dev-build-current.sh")


class DevBuildCurrentTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.repo = Path(scratch.name)
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        self.git("init", "--quiet", "--object-format=sha1")
        self.write("README.md", "readme\n")
        self.write("docs/x.md", "guide\n")
        self.write("internal/from-internal.md", "tracked internal file\n")
        self.built = self.commit()

    def git(self, *args):
        return subprocess.check_output(
            ["git", "-c", "user.name=Test", "-c", "user.email=test@example.test", *args],
            cwd=self.repo,
            env=self.env,
            text=True,
        ).strip()

    def write(self, path, content="new\n"):
        file = self.repo / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(content)

    def commit(self):
        self.git("add", "--all")
        self.git("commit", "--quiet", "--no-gpg-sign", "-m", "fixture")
        return self.git("rev-parse", "HEAD")

    def check_current(self, expected, release, head=None):
        result = subprocess.run(
            [CHECK_CURRENT, release, head or self.git("rev-parse", "HEAD")],
            cwd=self.repo,
            env=self.env,
            capture_output=True,
            text=True,
        )
        self.assertEqual(result.returncode, 0 if expected else 1, result.stderr)

    def check_changes(self, expected, *paths):
        for path in paths:
            self.write(path)
        self.check_current(expected, self.built, self.commit())

    def test_same_commit_is_current(self):
        self.check_current(True, self.built)

    def test_readme_and_docs_only_are_current(self):
        self.check_changes(True, "README.md", "docs/x.md")
        previous = self.git("rev-parse", "HEAD")
        self.git("rm", "--quiet", "docs/x.md")
        self.check_current(True, previous, self.commit())

    def test_tests_only_are_current(self):
        self.check_changes(True, "conformance/a_test.go", "plugins/webui/browser-tests/b.spec.ts")
        previous = self.git("rev-parse", "HEAD")
        for path in ("conformance/fixture.json", "acceptance/case.txt", "internal/name with\nnewline_test.go"):
            self.write(path)
        self.check_current(True, previous, self.commit())

    def test_docs_and_go_source_need_a_build(self):
        self.check_changes(False, "docs/x.md", "internal/a.go")

    def test_workflow_needs_a_build(self):
        self.check_changes(False, ".github/workflows/release.yml")

    def test_installer_needs_a_build(self):
        self.check_changes(False, "scripts/install.sh")

    def test_rename_across_docs_boundary_needs_a_build(self):
        self.git("mv", "docs/x.md", "internal/x.md")
        moved_out = self.commit()
        self.check_current(False, self.built, moved_out)
        self.git("mv", "internal/from-internal.md", "docs/from-internal.md")
        self.check_current(False, moved_out, self.commit())

    def test_no_release_commit_needs_a_build(self):
        self.check_current(False, "")

    def test_commit_outside_head_history_needs_a_build(self):
        unrelated = self.git("commit-tree", "HEAD^{tree}", "-m", "unrelated")
        with self.subTest("existing non-ancestor"):
            self.check_current(False, unrelated)
        with self.subTest("unknown commit"):
            self.check_current(False, "0" * 40)


if __name__ == "__main__":
    unittest.main()
