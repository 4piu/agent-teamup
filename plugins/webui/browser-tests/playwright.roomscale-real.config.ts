import {defineConfig, devices} from "@playwright/test";

// ROOMSCALE A-8, the Questions page's Answered tab against a real room.
export default defineConfig({testDir: ".", testMatch: "roomscale-answered.real.spec.ts", timeout: 300_000, expect: {timeout: 10_000},
  workers: 1, retries: 0, fullyParallel: false, use: {browserName: "chromium", trace: "retain-on-failure", actionTimeout: 15_000},
  projects: [{name: "desktop", use: {viewport: {width: 1280, height: 800}}},
    {name: "phone", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}]});
