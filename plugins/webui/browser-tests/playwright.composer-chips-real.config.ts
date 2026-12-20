import {defineConfig} from "@playwright/test";

const desktop = {viewport: {width: 1440, height: 900}};
const phone = {viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true};

export default defineConfig({
  testDir: ".",
  testMatch: ["composer-chips.real.spec.ts", "composer-chip-layout.real.spec.ts", "composer-chip-timing.real.spec.ts", "composer-parity.real.spec.ts"],
  timeout: 90_000,
  expect: {timeout: 5_000},
  workers: 1,
  retries: 0,
  use: {trace: "retain-on-failure"},
  projects: [
    {name: "chromium-desktop", use: {...desktop, browserName: "chromium"}},
    {name: "chromium-phone", use: {...phone, browserName: "chromium"}},
    {name: "webkit-desktop", use: {...desktop, browserName: "webkit"}},
    {name: "webkit-phone", use: {...phone, browserName: "webkit"}},
  ],
});
