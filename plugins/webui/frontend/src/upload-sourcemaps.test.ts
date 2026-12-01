import {execFileSync, spawnSync} from "node:child_process";
import {copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {afterEach, beforeEach, expect, test} from "vitest";

const secret = "synthetic-upload-secret";
let root: string;

function git(...args: string[]) {
  execFileSync("git", args, {cwd: root, stdio: "ignore"});
}

beforeEach(() => {
  root = mkdtempSync(join(tmpdir(), "teamup-map-upload-"));
  for (const dir of ["assets", "sourcemaps", "bin", "node_modules/.bin"]) {
    mkdirSync(join(root, dir), {recursive: true});
  }
  copyFileSync(new URL("../../upload-sourcemaps.mjs", import.meta.url), join(root, "upload-sourcemaps.mjs"));
  writeFileSync(join(root, "package.json"), '{"version":"1.2.3"}');
  writeFileSync(join(root, "assets/app.js"), "committed");
  writeFileSync(join(root, "sourcemaps/app.js.map"), "{}");
  writeFileSync(join(root, "bin/npm"), `#!/bin/sh
test -z "${"$"}{SENTRY_AUTH_TOKEN+x}" || exit 2
[ "$1:$2" = "run:build" ] || exit 3
printf committed > assets/app.js
if [ -f drift ]; then printf drift >> assets/app.js; fi
`, {mode: 0o755});
  writeFileSync(join(root, "node_modules/.bin/sentry-cli"), `#!/bin/sh
[ "$SENTRY_AUTH_TOKEN" = "${secret}" ] || exit 4
printf '%s\\n' "$@" > cli-args
if [ -f refuse ]; then
  printf 'rejected credential %s\\n' "$SENTRY_AUTH_TOKEN" >&2
  exit 1
fi
`, {mode: 0o755});
  git("init", "-q");
  git("add", "assets");
  git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "Assets");
});

afterEach(() => rmSync(root, {recursive: true, force: true}));

function run() {
  return spawnSync(process.execPath, ["upload-sourcemaps.mjs"], {
    cwd: root,
    encoding: "utf8",
    env: {
      ...process.env,
      PATH: `${join(root, "bin")}:${process.env.PATH}`,
      TEAMUP_SENTRY_TOKEN_FILE: join(root, "token"),
      SENTRY_AUTH_TOKEN: "ignored-ambient-value",
    },
  });
}

test("requires a token file before calling the CLI", () => {
  const result = run();
  expect(result.status).toBe(1);
  expect(result.stderr).toBe(`No Sentry token at ${join(root, "token")}.\n`);
  expect(existsSync(join(root, "cli-args"))).toBe(false);
});

test.each(["before", "after"])("refuses assets that differ from HEAD %s the build", when => {
  writeFileSync(join(root, "token"), secret);
  writeFileSync(join(root, when === "before" ? "assets/app.js" : "drift"), "other");
  const result = run();
  expect(result.status).toBe(1);
  expect(result.stderr).toBe("The build doesn't match the committed assets; nothing uploaded.\n");
  expect(existsSync(join(root, "cli-args"))).toBe(false);
});

test.each(["--assume-unchanged", "--skip-worktree"])(
  "refuses build drift even with %s on the asset",
  flag => {
    git("update-index", flag, "assets/app.js");
    writeFileSync(join(root, "token"), secret);
    writeFileSync(join(root, "drift"), "");
    const result = run();
    expect(result.status).toBe(1);
    expect(result.stderr).toBe("The build doesn't match the committed assets; nothing uploaded.\n");
    expect(existsSync(join(root, "cli-args"))).toBe(false);
  },
);

test.each([false, true])("keeps the token out of output and CLI arguments (refused: %s)", refuse => {
  writeFileSync(join(root, "token"), `${secret}\n`);
  if (refuse) writeFileSync(join(root, "refuse"), "");
  const result = run();
  expect(result.status).toBe(refuse ? 1 : 0);
  expect(result.stdout + result.stderr).not.toContain(secret);
  if (refuse) {
    expect(result.stderr).toBe("Sentry refused the upload: rejected credential [redacted]\n");
  } else {
    expect(result.stdout).toBe("Uploaded source maps for teamup-webui@1.2.3 (2 files).\n");
  }
  expect(readFileSync(join(root, "cli-args"), "utf8").trimEnd().split("\n")).toEqual([
    "--url", "https://sentry.io/", "sourcemaps", "upload", "--org", "personal-htr",
    "--project", "teamup-webui", "--release", "teamup-webui@1.2.3", "--",
    "assets/app.js", "sourcemaps/app.js.map",
  ]);
});
