import base from "../playwright.config";
import {fileURLToPath} from "node:url";
import {defineConfig} from "@playwright/test";
export default defineConfig({...base,testDir:".",testIgnore:[],testMatch:["trusted-clients.spec.ts","browser-gate.spec.ts","browser-storage.spec.ts","connection-retry.spec.ts","workers.spec.ts","member-card.spec.ts","member-preload.spec.ts","p6-worker-reports.spec.ts","p6-worker-facts.spec.ts"],
 webServer:{...base.webServer as object,cwd:fileURLToPath(new URL("..",import.meta.url))},outputDir:process.env.PLAINWORDS_OUTPUT,workers:1,retries:0});
