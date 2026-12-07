import {defineConfig, devices} from "@playwright/test";
export default defineConfig({testDir: ".", testMatch: "settings-and-pairing.real.spec.ts", workers: 1, fullyParallel: false, retries: 0,
  timeout: 120000, expect: {timeout: 3000}, outputDir: process.env.TEAMUP_SETTINGS_AND_PAIRING_OUTPUT_DIR,
  use: {browserName: "chromium", actionTimeout: 3000, trace: "retain-on-failure"},
  projects: [{name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone-390", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}]});
