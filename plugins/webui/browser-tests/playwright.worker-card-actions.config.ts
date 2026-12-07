import {defineConfig, devices} from "@playwright/test";
export default defineConfig({testDir:".",testMatch:"worker-card-actions.real.spec.ts",workers:1,fullyParallel:false,retries:0,
 timeout:45000,expect:{timeout:3000},use:{browserName:"chromium",actionTimeout:5000,trace:"retain-on-failure"},
 projects:[{name:"desktop",use:{viewport:{width:1280,height:800}}},{name:"phone-390",use:{...devices["Desktop Chrome"],viewport:{width:390,height:844},isMobile:true,hasTouch:true}}]});
