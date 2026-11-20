import {defineConfig} from "vite";
import tailwindcss from "@tailwindcss/vite";
import {fileURLToPath} from "node:url";
import {unitTestEnvironment, unitTestExclude, unitTestInclude, unitTestRoot} from "./frontend/tools/unit-suite.mjs";

export default defineConfig({
  plugins: [tailwindcss()],
  resolve: {alias: {"@": fileURLToPath(new URL("./frontend/src", import.meta.url))}},
  root: unitTestRoot,
  base: "./",
  build: {
    outDir: "../assets",
    emptyOutDir: true,
    sourcemap: false,
    cssCodeSplit: false,
    rollupOptions: {
      output: {
        entryFileNames: "app.js",
        chunkFileNames: "chunk-[name].js",
        assetFileNames: (asset) => asset.names.some((name) => name.endsWith(".css")) ? "app.css" : "asset-[name][extname]"
      }
    }
  },
  test: {
    environment: unitTestEnvironment,
    include: unitTestInclude,
    exclude: unitTestExclude
  }
});
