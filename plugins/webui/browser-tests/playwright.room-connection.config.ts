import {defineConfig, devices} from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: ["room-connection-connection.real.spec.ts"],
  outputDir: process.env.TEAMUP_REAL_BROWSER_OUTPUT_DIR,
  timeout: 90_000,
  expect: {timeout: 11_000},
  fullyParallel: false,
  workers: 1,
  retries: 0,
  use: {browserName: "chromium", trace: "retain-on-failure", video: "retain-on-failure"},
  projects: [
    {name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone-390", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}
  ]
});
