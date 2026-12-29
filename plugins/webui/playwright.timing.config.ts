import {defineConfig} from "@playwright/test";
import browser from "./playwright.config";
import composer from "./browser-tests/playwright.composer-chips-real.config";

const desktop = browser.projects?.find(project => project.name === "desktop");
if (!desktop) throw new Error("Timing requires the desktop browser project");

export default defineConfig({
  ...browser,
  testIgnore: [],
  grepInvert: undefined,
  retries: 0,
  use: composer.use,
  projects: [
    {
      ...desktop,
      testMatch: "input-keeps-up.spec.ts",
      grep: /@idle-timing\b/,
      use: {...browser.use, ...desktop.use},
    },
    ...(composer.projects ?? []).map(project => ({
      ...project, testMatch: "composer-chip-timing.real.spec.ts", timeout: composer.timeout,
    })),
  ],
});
