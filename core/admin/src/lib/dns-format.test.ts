/**
 * formatSeconds. A zone expiry reads as its two largest units, in the
 * unit letters of the panel language.
 */

import { afterEach, describe, expect, it } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { formatSeconds } from "./dns-format";

describe("formatSeconds", () => {
  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("shows the two largest units in English", () => {
    expect(formatSeconds(6 * 86400 + 22 * 3600 + 59)).toBe("6d 22h");
    expect(formatSeconds(250)).toBe("4m 10s");
    expect(formatSeconds(7)).toBe("7s");
    expect(formatSeconds(0)).toBe("0s");
    expect(formatSeconds(null)).toBe("-");
  });

  it("uses the Romanian unit letters in Romanian", async () => {
    await i18n.changeLanguage("ro");
    expect(formatSeconds(6 * 86400 + 22 * 3600)).toBe("6 z 22 h");
    expect(formatSeconds(0)).toBe("0 s");
  });
});
