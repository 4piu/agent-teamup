import {defineConfig, devices} from "@playwright/test";

const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179);
const host = process.env.TEAMUP_MOCK_HOST ?? "127.0.0.1";
const origin = `http://${host}:${port}`;

export default defineConfig({
  testDir: ".",
  testMatch: "at367-viewer-touch.spec.ts",
  outputDir: process.env.TEAMUP_BROWSER_OUTPUT_DIR ? `${process.env.TEAMUP_BROWSER_OUTPUT_DIR}/artifacts` : undefined,
  timeout: 45_000,
  expect: {timeout: 5_000},
  fullyParallel: true,
  workers: 2,
  retries: 0,
  use: {baseURL: `${origin}/test-launch/`, trace: "retain-on-failure"},
  projects: [
    {name: "chromium-touch", use: {...devices["Pixel 7"], browserName: "chromium", viewport: {width: 390, height: 844}}},
    {name: "webkit-touch", use: {...devices["iPhone 13"], browserName: "webkit", viewport: {width: 390, height: 844}}}
  ],
  webServer: {
    command: `TEAMUP_MOCK_PORT=${port} TEAMUP_MOCK_HOST=${host} node browser-tests/mock-server.mjs`,
    url: `http://127.0.0.1:${port}/health`,
    reuseExistingServer: false,
    timeout: 10_000
  }
});
