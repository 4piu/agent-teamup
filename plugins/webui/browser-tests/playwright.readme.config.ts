import {defineConfig} from "@playwright/test";

const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179);
const host = process.env.TEAMUP_MOCK_HOST ?? "127.0.0.1";
const origin = `http://${host}:${port}`;

export default defineConfig({
  testDir: ".",
  testMatch: "readme-capture.spec.ts",
  outputDir: process.env.TEAMUP_BROWSER_OUTPUT_DIR ? `${process.env.TEAMUP_BROWSER_OUTPUT_DIR}/artifacts` : undefined,
  timeout: 30_000,
  expect: {timeout: 5_000},
  fullyParallel: false,
  workers: 1,
  use: {
    baseURL: `${origin}/test-launch/`,
    browserName: "chromium",
    viewport: {width: 1440, height: 900},
    deviceScaleFactor: 1,
    trace: "retain-on-failure",
  },
  projects: [{name: "readme"}],
  webServer: {
    command: `TEAMUP_MOCK_PORT=${port} TEAMUP_MOCK_HOST=${host} node mock-server.mjs --seed readme`,
    url: `http://127.0.0.1:${port}/health`,
    reuseExistingServer: false,
    timeout: 10_000,
  },
});
