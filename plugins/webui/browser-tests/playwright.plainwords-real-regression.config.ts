import acceptance from "./playwright.plainwords.config";
import {defineConfig} from "@playwright/test";
export default defineConfig({...acceptance,testMatch:["worker-card-states.real.spec.ts","worker-card-actions.real.spec.ts","room-connection-connection.real.spec.ts"],timeout:120000});
