import {defineConfig} from '@playwright/test';
export default defineConfig({testDir:'.',testMatch:'scenesettle.real.spec.ts',workers:1,retries:0,timeout:60000,expect:{timeout:5000},outputDir:process.env.SCENESETTLE_OUTPUT,
 reporter:[['line'],['json',{outputFile:process.env.SCENESETTLE_REPORT}]],use:{browserName:'chromium',trace:'retain-on-failure',screenshot:'only-on-failure'},
 projects:[{name:'desktop',use:{viewport:{width:1280,height:900}}}]});
