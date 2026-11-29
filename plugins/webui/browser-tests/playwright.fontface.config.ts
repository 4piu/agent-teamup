import {defineConfig} from "@playwright/test";
// FONTFACE FF-3: one case that records the font Chromium renders for the page's text. Run by the shard runner before shard 1's cases;
// the `.proof.ts` name keeps it out of the default and catalog collections.
const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179), origin = `http://127.0.0.1:${port}`;
export default defineConfig({
  testDir: ".", testMatch: "fontface.proof.ts", timeout: 30_000, workers: 1, retries: 0, reporter: [["list"]],
  outputDir: process.env.TEAMUP_BROWSER_OUTPUT_DIR ? `${process.env.TEAMUP_BROWSER_OUTPUT_DIR}/artifacts` : undefined,
  use: {baseURL: `${origin}/test-launch/`, browserName: "chromium", viewport: {width: 1280, height: 900}},
  webServer: {command: `TEAMUP_MOCK_HOST=127.0.0.1 TEAMUP_MOCK_PORT=${port} node mock-server.mjs`, url: `${origin}/health`, reuseExistingServer: false, timeout: 10_000}
});
