import {defineConfig} from "@playwright/test";
export default defineConfig({
  testDir: ".", testMatch: "setreload.real.spec.ts", retries: 0,
  workers: 1, timeout: 120_000, expect: {timeout: 5_000},
  outputDir: process.env.TEAMUP_SETRELOAD_OUTPUT_DIR,
  use: {browserName: "chromium", viewport: {width: 1280, height: 900},
    actionTimeout: 5_000, trace: "retain-on-failure", screenshot: "only-on-failure"}
});
