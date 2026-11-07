import {defineConfig, devices} from "@playwright/test";

// PAGEPOLISH (AT-303) T-5 to T-9: one real room per viewport project, built from this checkout.
export default defineConfig({
  testDir: ".",
  testMatch: ["pagepolish.real.spec.ts"],
  outputDir: process.env.TEAMUP_POLISH_OUTPUT_DIR,
  timeout: 90_000,
  expect: {timeout: 10_000},
  fullyParallel: false,
  workers: 1,
  retries: 0,
  globalSetup: "./pagepolish-global-setup.ts",
  use: {browserName: "chromium", trace: "retain-on-failure"},
  projects: [
    {name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}
  ]
});
