// Teaches TypeScript about the vitest-axe matcher registered globally in
// setup.ts, so expect(results).toHaveNoViolations() type-checks.
import type { AxeMatchers } from "vitest-axe/matchers";

declare module "vitest" {
  // T matches vitest's own Assertion<T> arity (declaration merging
  // requires identical type parameters); it is unused in the extension.
  // eslint-disable-next-line @typescript-eslint/no-empty-object-type, @typescript-eslint/no-unused-vars
  interface Assertion<T = unknown> extends AxeMatchers {}
  // eslint-disable-next-line @typescript-eslint/no-empty-object-type
  interface AsymmetricMatchersContaining extends AxeMatchers {}
}
