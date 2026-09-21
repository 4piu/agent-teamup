import {defineConfig} from "vite";

export default defineConfig({
  root: "frontend",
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
    environment: "node",
    include: ["**/*.test.ts", "**/*.test.tsx"]
  }
});
