import {defineConfig, devices} from "@playwright/test";
export default defineConfig({
  testDir: ".", testMatch: ["at219-attachment-settings.real.spec.ts", "at219-restart-settings.real.spec.ts"],
  outputDir: process.env.TEAMUP_W6_OUTPUT_DIR,
  timeout: 120_000, expect: {timeout: 10_000}, workers: 1, fullyParallel: false, retries: 0,
  use: {browserName: "chromium", trace: "retain-on-failure", video: "retain-on-failure"},
  projects: [
    {name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone-390", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}
  ]
});
