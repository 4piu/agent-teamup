import {defineConfig} from "@playwright/test";
// PAGESCALE A-1, A-2, A-7: the soak (2 hours at full length). Chromium, one page.
const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179), origin = `http://127.0.0.1:${port}`;

export default defineConfig({
  testDir: "./browser-tests",
  testMatch: ["pagescale-soak.spec.ts"],
  timeout: 0,
  expect: {timeout: 15_000},
  fullyParallel: false,
  workers: 1,
  use: {
    baseURL: `${origin}/test-launch/`,
    browserName: "chromium",
    launchOptions: {args: ["--enable-precise-memory-info", "--js-flags=--expose-gc"]},
    viewport: {width: 1280, height: 900},
    trace: "off"
  },
  webServer: {
    command: `TEAMUP_MOCK_PORT=${port} node browser-tests/mock-server.mjs`,
    url: `${origin}/health`,
    env: {...process.env as Record<string, string>, PAGESCALE_READS_FILE: process.env.PAGESCALE_OUT ? `${process.env.PAGESCALE_OUT}.requests.jsonl` : ""},
    reuseExistingServer: false,
    timeout: 10_000
  }
});
