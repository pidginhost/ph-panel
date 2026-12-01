import js from "@eslint/js";
import globals from "globals";
import pluginSecurity from "eslint-plugin-security";
import tseslint from "typescript-eslint";

export default tseslint.config(
  { ignores: ["dist", "src/lib/types.ts"] },
  {
    extends: [js.configs.recommended, ...tseslint.configs.recommended],
    files: ["**/*.{ts,tsx}"],
    languageOptions: {
      ecmaVersion: 2022,
      globals: globals.browser,
    },
  },
  {
    // Static security linting. The recommended set catches eval, unsafe
    // regexes, non-literal fs/child_process, and similar sinks. We only
    // disable detect-object-injection: in a typed TS codebase every
    // computed member access (obj[key], arr[i]) trips it, so it is pure
    // noise with no real signal here.
    files: ["**/*.{ts,tsx}"],
    extends: [pluginSecurity.configs.recommended],
    rules: {
      "security/detect-object-injection": "off",
    },
  },
  {
    // Test files build regexes from controlled fixtures (theme selectors,
    // CSS property names); the non-literal-regexp sink does not apply.
    files: ["**/*.test.{ts,tsx}", "src/test/**/*.{ts,tsx}"],
    rules: {
      "security/detect-non-literal-regexp": "off",
    },
  }
);
