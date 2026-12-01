import { describe, expect, it } from "vitest";

import enJson from "@phpanel/core-shared/i18n/en.json";
import roJson from "@phpanel/core-shared/i18n/ro.json";

// The API client shows t("errors.<code>") and falls back to the raw code, so a
// code with a key in one language only reaches the other reader as snake_case.
const en: Record<string, string> = enJson;
const ro: Record<string, string> = roJson;

const errorKeys = (locale: Record<string, string>) =>
  Object.keys(locale).filter((key) => key.startsWith("errors.")).sort();

const variables = (text: string) =>
  [...text.matchAll(/\{\{\s*(\w+)\s*\}\}/g)].map((match) => match[1]).sort().join(",");

describe("error translations", () => {
  it("has every error code in both English and Romanian", () => {
    expect(errorKeys(en)).toContain("errors.invalid_request_body");
    expect(errorKeys(ro)).toEqual(errorKeys(en));
  });

  it("uses the same variables in both languages", () => {
    const mismatched = errorKeys(en).filter((key) => key in ro && variables(en[key]) !== variables(ro[key]));

    expect(variables(en["errors.http_status"])).toBe("status");
    expect(mismatched).toEqual([]);
  });
});
