import {defineConfig, devices} from "@playwright/test";
export default defineConfig({testDir: ".", testMatch: "retained-receipts.real.spec.ts", timeout: 60000, expect: {timeout: 10000},
  workers: 1, retries: 0, fullyParallel: false, use: {browserName: "chromium", trace: "retain-on-failure"},
  projects: [{name: "desktop", use: {viewport: {width: 1280, height: 800}}},
    {name: "phone", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}]});
