import {mkdir, mkdtemp, readFile, readdir, rename, rm, writeFile} from "node:fs/promises";
import {dirname, join} from "node:path";
import {fileURLToPath} from "node:url";
import {SentryCli} from "@sentry/cli";
import {build} from "vite";

const root = fileURLToPath(new URL("../../", import.meta.url));
const staging = await mkdtemp(join(root, ".sourcemaps-build-"));
try {
  // Keep all maps outside the shipping directory, even if injection fails.
  await build({build: {outDir: staging, sourcemap: "hidden"}});
  await new SentryCli().execute(["sourcemaps", "inject", staging], true);

  const files = (await readdir(staging, {recursive: true, withFileTypes: true}))
    .filter(entry => entry.isFile())
    .map(entry => join(entry.parentPath, entry.name));
  const assets = join(root, "assets");
  const maps = join(root, "sourcemaps");
  for (const file of files) {
    if (!file.endsWith(".js.map")) continue;
    const map = JSON.parse(await readFile(file, "utf8"));
    if (!map.debugId) throw new Error(`Sentry CLI did not inject a debug ID into ${file}`);
    // The CLI writes debugId. Also publish the build interface's debug_id.
    map.debug_id = map.debugId;
    await writeFile(file, JSON.stringify(map));
  }
  for (const dir of [assets, maps]) {
    await rm(dir, {recursive: true, force: true});
    await mkdir(dir, {recursive: true});
  }
  for (const file of files) {
    const destination = join(file.endsWith(".map") ? maps : assets, file.slice(staging.length + 1));
    await mkdir(dirname(destination), {recursive: true});
    await rename(file, destination);
  }
} finally {
  await rm(staging, {recursive: true, force: true});
}
