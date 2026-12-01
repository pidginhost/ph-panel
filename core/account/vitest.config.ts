import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// vitest config for the account SPA. jsdom gives us a DOM the
// component tests can render against; the setup file wires
// @testing-library/jest-dom matchers + the project's i18n bundle so
// text assertions match what the app actually renders. Workspace
// packages (@phpanel/ui, @phpanel/core-shared) resolve via their
// pnpm-symlinked node_modules entries with their own exports maps,
// so no manual alias is needed — vite's package resolution handles
// the subpath lookups (e.g. @phpanel/ui/components/tooltip).
export default defineConfig({
  plugins: [react()],
  test: {
    environment: "jsdom",
    globals: true,
    setupFiles: ["./src/test-setup.ts"],
    include: ["src/**/*.test.ts", "src/**/*.test.tsx"],
    css: false,
    // Vitest's default 5s timeout exhausted CI on shared kubernetes
    // runners where jsdom + i18n setup eats most of a second before
    // the first render. 10s was not enough either: runs have reported
    // 100s+ of transform and 200s+ of environment setup for a suite
    // whose tests take a fraction of that, so a test can be starved
    // long past its own budget. The number is a CI-load allowance, not
    // a latency assertion — a genuinely hung test still fails, just
    // later.
    testTimeout: 30000,
    hookTimeout: 30000, // matches testTimeout so beforeEach setup has the same budget as the test body
  },
});
