import {defineConfig} from "vite";
// esbuild's automatic JSX runtime, so the repro needs no React plugin.
export default defineConfig({esbuild: {jsx: "automatic"}});
