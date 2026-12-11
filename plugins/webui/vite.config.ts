import {defineConfig, type Plugin} from "vite";
import {createCanvas} from "@napi-rs/canvas";
import {defaultAccent} from "./frontend/src/accent-presets";
import {drawPageIcon, pageIconSize, touchIconSize} from "./frontend/src/page-icon";
import tailwindcss from "@tailwindcss/vite";
import {fileURLToPath} from "node:url";
import {unitTestEnvironment, unitTestExclude, unitTestInclude, unitTestRoot} from "./frontend/tools/unit-suite.mjs";

function pageIconAssets(): Plugin {
  return {
    name: "page-icon-assets",
    apply: "build",
    generateBundle() {
      for (const [fileName, size, touch] of [
        ["favicon.png", pageIconSize, false],
        ["apple-touch-icon.png", touchIconSize, true]
      ] as const) {
        const canvas = createCanvas(size, size);
        drawPageIcon(canvas.getContext("2d"), defaultAccent, false, touch);
        this.emitFile({type: "asset", fileName, source: canvas.toBuffer("image/png")});
      }
    }
  };
}

export default defineConfig({
  plugins: [tailwindcss(), pageIconAssets()],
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
