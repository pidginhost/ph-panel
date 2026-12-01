import { describe, expect, it } from "vitest";

import enJson from "@phpanel/core-shared/i18n/en.json";
import roJson from "@phpanel/core-shared/i18n/ro.json";

const en: Record<string, string> = enJson;
const ro: Record<string, string> = roJson;

const variables = (text: string) =>
  [...new Set([...text.matchAll(/\{\{\s*(\w+)[^}]*\}\}/g)].map((match) => match[1]))].sort().join(",");

// A count string has _one and _other in English; Romanian adds _few for 0 and 2 to 19.
const pluralBases = [
  ...new Set(
    Object.keys(en)
      .filter((key) => /_(one|other)$/.test(key))
      .map((key) => key.replace(/_(one|other)$/, "")),
  ),
];

describe("locale files", () => {
  it("hold the same keys, Romanian adding only the _few form", () => {
    const missing = Object.keys(en).filter((key) => !(key in ro));
    const extra = Object.keys(ro).filter((key) => !(key in en) && !pluralBases.includes(key.replace(/_few$/, "")));

    expect({ missing, extra }).toEqual({ missing: [], extra: [] });
  });

  it("use the same variables in both languages", () => {
    const other = (key: string) => key.replace(/_few$/, "_other");
    const mismatched = Object.keys(ro).filter((key) => other(key) in en && variables(en[other(key)]) !== variables(ro[key]));

    expect(variables("{{count}} of {{ total }}, {{count, number}}")).toBe("count,total");
    expect(mismatched).toEqual([]);
  });

  it("have every plural form and no leftover key without a suffix", () => {
    const incomplete = pluralBases.filter(
      (base) =>
        !(`${base}_one` in en && `${base}_other` in en) ||
        !(`${base}_one` in ro && `${base}_few` in ro && `${base}_other` in ro) ||
        base in en ||
        base in ro,
    );

    expect(pluralBases).toContain("dataTable.rows");
    expect(incomplete).toEqual([]);
  });

  it("keep English in plain ASCII punctuation and Romanian in comma-below letters", () => {
    // Dashes, curly quotes, the ellipsis character, arrows and the no-break space.
    const fancy = Object.keys(en).filter((key) => /[\u00a0\u2010-\u2015\u2018-\u201f\u2026\u2190-\u21ff]/.test(en[key]));
    const cedilla = Object.keys(ro).filter((key) => /[\u015e\u015f\u0162\u0163\u2014\u2026\u2190-\u21ff]/.test(ro[key]));

    expect({ fancy, cedilla }).toEqual({ fancy: [], cedilla: [] });
  });
});
