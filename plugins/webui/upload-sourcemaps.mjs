import {spawnSync} from "node:child_process";
import {lstat, readFile, readdir} from "node:fs/promises";
import {homedir} from "node:os";
import {join, relative} from "node:path";
import {fileURLToPath} from "node:url";

const cwd = fileURLToPath(new URL(".", import.meta.url));
const env = {...process.env};
delete env.SENTRY_AUTH_TOKEN;

async function matchesCommittedAssets() {
  const options = {cwd, env, encoding: "utf8"};
  const tree = spawnSync("git", ["ls-tree", "-rz", "HEAD", "--", "assets/"], options);
  if (tree.status !== 0) return false;
  const expected = new Map();
  for (const entry of tree.stdout.split("\0").filter(Boolean)) {
    const separator = entry.indexOf("\t");
    const [mode, type, hash] = entry.slice(0, separator).split(" ");
    if (type !== "blob" || !["100644", "100755"].includes(mode)) return false;
    expected.set(entry.slice(separator + 1), hash);
  }

  const assetDir = join(cwd, "assets");
  const stat = await lstat(assetDir).catch(() => null);
  if (!stat?.isDirectory()) return false;
  const entries = await readdir(assetDir, {recursive: true, withFileTypes: true}).catch(() => null);
  if (!entries) return false;
  const files = entries.filter(entry => !entry.isDirectory());
  if (!expected.size || files.length !== expected.size || files.some(entry => !entry.isFile())) return false;
  const paths = files.map(entry => relative(cwd, join(entry.parentPath, entry.name)));

  // Hash the on-disk bytes without applying Git filters or reading the index.
  const hashes = spawnSync("git", ["hash-object", "--no-filters", "--", ...paths], options);
  if (hashes.status !== 0) return false;
  const actual = hashes.stdout.trimEnd().split("\n");
  return paths.every((path, index) => expected.get(path) === actual[index]);
}

async function upload() {
  const tokenPath = env.TEAMUP_SENTRY_TOKEN_FILE ?? join(
    homedir(), "Documents/Project/teamup-work/logs/sentry/upload-token",
  );
  const token = (await readFile(tokenPath, "utf8").catch(() => "")).trim();
  if (!token) throw new Error(`No Sentry token at ${tokenPath}.`);

  const mismatch = "The build doesn't match the committed assets; nothing uploaded.";
  // Check before building too, since the build replaces the assets directory.
  if (!await matchesCommittedAssets()) throw new Error(mismatch);
  if (spawnSync("npm", ["run", "build"], {cwd, env, stdio: "inherit"}).status !== 0) {
    throw new Error("The Web UI build failed; nothing uploaded.");
  }
  if (!await matchesCommittedAssets()) throw new Error(mismatch);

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
