// Does a terminal command from the same person make the open page wait for a reload? (AT-453 observation)
import {chromium, newContext, launchURL, run, sleep} from "./lib.mjs";
import {execFile} from "node:child_process"; import {promisify} from "node:util"; import {join} from "node:path";
const x = promisify(execFile);
const browser = await chromium.launch({headless: true, channel: "chromium"});
const {context} = await newContext(browser, {name: "blockprobe", viewport: "desktop"});
const page = await context.newPage();
await page.goto(launchURL()); await page.locator("#message-scroller article").first().waitFor();
const blocked = async () => page.getByRole("button", {name: "Reload", exact: true}).first().isVisible().catch(() => false);
const cmds = {status: ["teamup", "status"], members: ["teamup", "members", "--json"], channels: ["teamup", "channels", "--json"], send: ["bash", join(run, "h", "send-burst.sh"), run, "core", "3", "1", "bp"]};
for (const [name, cmd] of Object.entries(cmds)) {
  for (let i = 0; i < 4; i++) {
    await x(cmd[0], cmd.slice(1), {cwd: join(run, "proj"), timeout: 60000}).catch((e) => console.log("cmd failed", name, String(e).slice(0, 80)));
    await sleep(2500);
    console.log(name, i + 1, "blocked:", await blocked());
    if (await blocked()) { await page.reload(); await page.locator("#message-scroller article").first().waitFor(); }
  }
}
await browser.close();
