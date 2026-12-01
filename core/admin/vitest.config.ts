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
    // Shared kubernetes runners starve these tests: under load a form
    // test that types into several fields ran past 10s. Matches the
    // account SPA's budget. A hung test still fails, just later.
    testTimeout: 30000,
    hookTimeout: 30000, // matches testTimeout so beforeEach setup has the same budget as the test body
  },
});
