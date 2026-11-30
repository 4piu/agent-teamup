import {defineConfig} from '@playwright/test';
const port=Number(process.env.TEAMUP_MOCK_PORT);
export default defineConfig({testDir:'.',testMatch:'at391.case.ts',workers:1,retries:0,timeout:120000,expect:{timeout:5000},outputDir:process.env.WORKERVIEW_OUTPUT,
 reporter:[['line'],['json',{outputFile:process.env.WORKERVIEW_REPORT}]],
 webServer:{command:'node mock-server.mjs',url:`http://127.0.0.1:${port}/health`,reuseExistingServer:false,timeout:10000},
 use:{browserName:'chromium',viewport:{width:1440,height:900},trace:'retain-on-failure',screenshot:'only-on-failure',actionTimeout:8000}});
