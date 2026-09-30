import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: "./browser-tests",
  testMatch: "managed-live.spec.ts",
  timeout: 300_000,
  expect: {timeout: 20_000},
  use: {browserName: "chromium", viewport: {width: 1280, height: 900}, trace: "retain-on-failure", actionTimeout: 15_000},
  fullyParallel: false,
  workers: 1,
});
