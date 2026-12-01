import {spawnSync} from "node:child_process";
import {readFile, readdir} from "node:fs/promises";
import {homedir} from "node:os";
import {join, relative} from "node:path";
import {fileURLToPath} from "node:url";

const cwd = fileURLToPath(new URL(".", import.meta.url));
const env = {...process.env};
delete env.SENTRY_AUTH_TOKEN;

function matchesCommittedAssets() {
  const diff = spawnSync("git", ["diff", "--quiet", "HEAD", "--", "assets/"], {cwd, env});
  const extra = spawnSync("git", ["ls-files", "--others", "-z", "--", "assets/"], {cwd, env});
  return diff.status === 0 && extra.status === 0 && extra.stdout.length === 0;
}

async function upload() {
  const tokenPath = env.TEAMUP_SENTRY_TOKEN_FILE ?? join(
    homedir(), "Documents/Project/teamup-work/logs/sentry/upload-token",
  );
  const token = (await readFile(tokenPath, "utf8").catch(() => "")).trim();
  if (!token) throw new Error(`No Sentry token at ${tokenPath}.`);

  const mismatch = "The build doesn't match the committed assets; nothing uploaded.";
  // Check before building too, since the build replaces the assets directory.
  if (!matchesCommittedAssets()) throw new Error(mismatch);
  if (spawnSync("npm", ["run", "build"], {cwd, env, stdio: "inherit"}).status !== 0) {
    throw new Error("The Web UI build failed; nothing uploaded.");
  }
  if (!matchesCommittedAssets()) throw new Error(mismatch);

  const {version} = JSON.parse(await readFile(join(cwd, "package.json"), "utf8"));
  const release = `teamup-webui@${version}`;
  const mapDir = join(cwd, "sourcemaps");
  const maps = (await readdir(mapDir, {recursive: true, withFileTypes: true}))
    .filter(entry => entry.isFile() && entry.name.endsWith(".js.map"))
    .map(entry => relative(mapDir, join(entry.parentPath, entry.name)))
    .sort();
  const files = maps.flatMap(map => [join("assets", map.slice(0, -4)), join("sourcemaps", map)]);
  if (!files.length) throw new Error("The Web UI build produced no source maps; nothing uploaded.");

  const result = spawnSync(join(cwd, "node_modules/.bin/sentry-cli"), [
    "--url", "https://sentry.io/",
    "sourcemaps", "upload", "--org", "personal-htr", "--project", "teamup-webui",
    "--release", release, "--", ...files,
  ], {cwd, encoding: "utf8", env: {...env, SENTRY_AUTH_TOKEN: token}});
  const output = [result.stdout, result.stderr].filter(Boolean).join("\n").replaceAll(token, "[redacted]");
  if (result.status !== 0) {
    const lastLine = output.trim().split(/\r?\n/).at(-1) || "No response from sentry-cli.";
    throw new Error(`Sentry refused the upload: ${lastLine}`);
  }

  for (const line of output.split(/\r?\n/)) {
    if (/^> Upload type: artifact bundle$|^ +~\/.*\(.*debug id [a-f0-9-]{36}\)$/.test(line)) {
      console.error(line);
    }
  }
  console.log(`Uploaded source maps for ${release} (${files.length} files).`);
}

try {
  await upload();
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
