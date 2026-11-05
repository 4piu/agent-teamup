import acceptance from "./playwright.plainwords.config";
import {defineConfig} from "@playwright/test";
export default defineConfig({...acceptance,testMatch:["w3.real.spec.ts","w3b.real.spec.ts","w6-connection.real.spec.ts"],timeout:120000});
