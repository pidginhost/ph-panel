import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { fileURLToPath } from "node:url";

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": fileURLToPath(new URL("./src", import.meta.url)),
    },
  },
  server: {
    port: 5177,
    proxy: {
      "/api": {
        target: "http://localhost:8084",
        changeOrigin: true,
      },
    },
  },
  build: {
    sourcemap: true,
    // The service worker is NOT an input here. Two inputs in one config
    // makes Rollup split shared code into a chunk and emit sw.js as an ES
    // module, which a classic service worker cannot evaluate. It gets its
    // own single-chunk IIFE pass instead; see vite.config.sw.ts.
    rollupOptions: {
      input: {
        index: fileURLToPath(new URL("./index.html", import.meta.url)),
      },
      output: {
        entryFileNames: "assets/[name]-[hash].js",
        chunkFileNames: "assets/[name]-[hash].js",
        assetFileNames: "assets/[name]-[hash][extname]",
      },
    },
  },
});
