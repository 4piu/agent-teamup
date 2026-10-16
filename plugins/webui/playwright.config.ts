import {defineConfig, devices} from "@playwright/test";

export default defineConfig({
  testDir: "./browser-tests",
  testIgnore: ["real-room.spec.ts", "qa-real.spec.ts"],
  timeout: 30_000,
  expect: {timeout: 5_000},
  fullyParallel: false,
  // Both viewport projects share one mutable mock server; serialize them.
  workers: 1,
  use: {
    baseURL: "http://127.0.0.1:4179/test-launch/",
    browserName: "chromium",
    trace: "retain-on-failure"
  },
  projects: [
    {name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}
  ],
  webServer: {
    command: "node browser-tests/mock-server.mjs",
    url: "http://127.0.0.1:4179/health",
    reuseExistingServer: false,
    timeout: 10_000
  }
});
