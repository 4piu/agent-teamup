import {defineConfig} from "@playwright/test";
export default defineConfig({
  testDir: ".", testMatch: "pluginsource.real.spec.ts", fullyParallel: true,
  workers: 2, retries: 0, timeout: 150_000, expect: {timeout: 12_000},
  outputDir: process.env.TEAMUP_REAL_BROWSER_OUTPUT_DIR,
  use: {browserName: "chromium", trace: "retain-on-failure", screenshot: "only-on-failure"},
  projects: [{name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone", use: {viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}],
});
