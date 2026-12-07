import {defineConfig} from "@playwright/test";
import browser from "./playwright.config";

// uses WebKit because the regression is iPhone's focus zoom.
export default defineConfig({
  ...browser,
  testMatch: "phone-zoom-density.spec.ts",
  use: {...browser.use, browserName: "webkit", launchOptions: {}},
  projects: [
    {name: "phone-zoom-density-desktop", use: {viewport: {width: 1440, height: 900}, hasTouch: false, isMobile: false}},
    {name: "phone-zoom-density-phone", use: {viewport: {width: 390, height: 844}, screen: {width: 390, height: 844}, hasTouch: true, isMobile: true}}
  ]
});
