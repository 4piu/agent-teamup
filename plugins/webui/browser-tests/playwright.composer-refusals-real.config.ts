import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "composer-refusals.real.spec.ts",
  timeout: 60_000,
  expect: {timeout: 5_000},
  workers: 1,
  use: {browserName: "chromium", viewport: {width: 1280, height: 900}, trace: "retain-on-failure"},
});
