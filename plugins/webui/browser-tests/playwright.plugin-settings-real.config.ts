import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "plugin-settings.real.spec.ts",
  fullyParallel: true,
  workers: 2,
  retries: 0,
  timeout: 90_000,
  expect: {timeout: 10_000},
  outputDir: process.env.TEAMUP_REAL_BROWSER_OUTPUT_DIR,
  use: {
    browserName: "chromium",
    viewport: {width: 1440, height: 900},
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
});
