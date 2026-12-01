import { defineConfig } from "vite";
import { fileURLToPath } from "node:url";

// Service-worker build, run as a second pass after the app build.
//
// The SW cannot share the app's build: with two Rollup inputs in one
// config, Vite emits ES modules and hoists code shared by both entries
// into a chunk, so sw.js came out starting with an `import` statement.
// A classic service worker cannot evaluate that, and registration died
// with "Cannot use import statement outside a module" -- no offline
// shell, no push.
//
// Registering with `{ type: "module" }` would be the other way out, but
// module service workers are still not universally supported, so the SW
// is built as a self-contained IIFE instead: one executable chunk, no
// imports, and `navigator.serviceWorker.register("/sw.js")` stays a
// plain classic registration that works everywhere.
//
// emptyOutDir is off because the app build already populated dist/ and
// this pass only adds sw.js and its source map to it.
export default defineConfig({
  resolve: {
    alias: {
      "@": fileURLToPath(new URL("./src", import.meta.url)),
    },
  },
  build: {
    emptyOutDir: false,
    sourcemap: true,
    rollupOptions: {
      input: fileURLToPath(new URL("./src/sw.ts", import.meta.url)),
      output: {
        format: "iife",
        entryFileNames: "sw.js",
      },
    },
  },
});
