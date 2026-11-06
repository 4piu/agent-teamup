import base from "../playwright.config";
import {defineConfig} from "@playwright/test";
import {fileURLToPath} from "node:url";
export default defineConfig({...base, testDir:".", testIgnore:[],
  testMatch:["nextmodel.spec.ts", "p6-worker-facts.spec.ts", "p6-worker-reports.spec.ts", "workers.spec.ts"],
  retries:0, workers:1, outputDir:process.env.NEXTMODEL_OUTPUT,
  webServer:{...base.webServer as object, cwd:fileURLToPath(new URL("..", import.meta.url))}});
