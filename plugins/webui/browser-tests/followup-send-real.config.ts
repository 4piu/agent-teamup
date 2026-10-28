import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: ".", testMatch: "followup-send-real.spec.ts", workers: 1,
  timeout: 60_000, expect: {timeout: 10_000}, retries: 0,
  use: {browserName: "chromium", viewport: {width: 1280, height: 900},
    trace: "retain-on-failure", screenshot: "only-on-failure"}
});
