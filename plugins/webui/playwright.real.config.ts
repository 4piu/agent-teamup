import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: "./browser-tests",
  testMatch: ["real-room.spec.ts", "qa-real.spec.ts"],
  timeout: 60_000,
  expect: {timeout: 10_000},
  fullyParallel: false,
  workers: 1,
  use: {browserName: "chromium", viewport: {width: 1280, height: 900}, trace: "retain-on-failure"}
});
