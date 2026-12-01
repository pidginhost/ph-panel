import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import { fileURLToPath } from "node:url";

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      "@": fileURLToPath(new URL("./src", import.meta.url)),
    },
  },
  test: {
    environment: "jsdom",
    globals: true,
    setupFiles: ["./src/test/setup.ts"],
    css: false,
    passWithNoTests: true,
    include: ["src/**/*.{test,spec}.{ts,tsx}"],
    exclude: ["node_modules/**", "dist/**", "e2e/**"],
    // Shared kubernetes runners starve these tests: runs have reported
    // 200s+ of environment setup for a suite whose tests take a
    // fraction of that, so vitest's 5s default fires on load rather
    // than on a real defect. Matches the account SPA's budget. This is
    // a CI-load allowance, not a latency assertion — a genuinely hung
    // test still fails, just later.
    testTimeout: 30000,
    hookTimeout: 30000,
    coverage: {
      provider: "v8",
      reporter: ["text", "lcov"],
      exclude: [
        "node_modules/",
        "dist/",
        "e2e/",
        "**/*.config.*",
        "src/test/**",
      ],
    },
  },
});
