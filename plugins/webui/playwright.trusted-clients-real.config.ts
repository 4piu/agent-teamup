import {defineConfig} from "@playwright/test";
// Direct command: TEAMUP_RUN_TRUSTED_CLIENTS_REAL=1 npm run test:browser --
// --config playwright.trusted-clients-real.config.ts --workers=1 --retries=0 --max-failures=1
export default defineConfig({
  testDir:"./browser-tests",testMatch:"trusted-clients-real.spec.ts",
  timeout:60_000,expect:{timeout:10_000},fullyParallel:false,workers:1,retries:0,
  use:{browserName:"chromium",viewport:{width:1280,height:900},trace:"retain-on-failure"}
});
