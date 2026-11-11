import {defineConfig} from '@playwright/test';
export default defineConfig({testDir:'.',testMatch:'saywaiting.real.case.ts',outputDir:process.env.TEAMUP_W6_OUTPUT_DIR,timeout:180000,expect:{timeout:10000},workers:2,fullyParallel:true,retries:0,use:{browserName:'chromium',viewport:{width:1280,height:900},trace:'retain-on-failure',screenshot:'only-on-failure'},projects:[{name:'desktop'}]});
