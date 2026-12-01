// Vitest setup: pulls in @testing-library/jest-dom matchers so
// expect(...).toBeInTheDocument() etc. are available in every test
// file without per-file imports.
import "@testing-library/jest-dom/vitest";

// findBy* and waitFor give up after Testing Library's 1s default, which
// the shared CI runners exceed under load while testTimeout (30s) has
// plenty left. Raise the async query budget to match; a missing element
// still fails, only later.
import { configure } from "@testing-library/react";

configure({ asyncUtilTimeout: 10000 });

// Register the vitest-axe matcher (expect(results).toHaveNoViolations())
// globally so feature tests can assert accessibility without a per-file
// expect.extend. The CI a11y job re-runs src/features to surface
// regressions independently of the unit gate.
import { expect } from "vitest";
import * as axeMatchers from "vitest-axe/matchers";

expect.extend(axeMatchers);

// Initialise i18next so components that call useTranslation render real
// strings (English by default) in isolated component tests.
import "@/i18n";
