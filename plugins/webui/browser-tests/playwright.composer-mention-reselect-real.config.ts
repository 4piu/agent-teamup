import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "composer-mention-reselect.real.spec.ts",
  timeout: 60_000,
  expect: {timeout: 5_000},
  workers: 1,
  use: {browserName: "chromium", trace: "retain-on-failure"},
  projects: [
    {name: "desktop", use: {viewport: {width: 1440, height: 900}}},
    {name: "phone", use: {viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}},
  ],
});
