import {defineConfig, devices} from "@playwright/test";
const port=Number(process.env.TEAMUP_MOCK_PORT??4179),origin=`http://127.0.0.1:${port}`;

export default defineConfig({
  testDir: "./browser-tests",
  outputDir: process.env.TEAMUP_BROWSER_OUTPUT_DIR ? `${process.env.TEAMUP_BROWSER_OUTPUT_DIR}/artifacts` : undefined,
  testIgnore: ["pluginpage.real.spec.ts", "pluginsource.real.spec.ts", "real-room.spec.ts", "qa-real.spec.ts", "catalog.spec.ts", "p6-workers.real.spec.ts", "pagescale-soak.spec.ts", "pagepaths.spec.ts", "scaledisk-notice.real.spec.ts"],
  timeout: 30_000,
  expect: {timeout: 5_000},
  fullyParallel: false,
  // Both viewport projects share one mutable mock server; serialize them.
  workers: 1,
  use: {
    baseURL: `${origin}/test-launch/`,
    browserName: "chromium",
    trace: "retain-on-failure"
  },
  projects: [
    {name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}
  ],
  webServer: {
    command: `TEAMUP_MOCK_PORT=${port} node browser-tests/mock-server.mjs`,
    url: `${origin}/health`,
    reuseExistingServer: false,
    timeout: 10_000
  }
});
