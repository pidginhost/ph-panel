// core/shared has no test runner, so the admin suite covers the shared formatters.

import { afterEach, describe, expect, it } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import {
  NO_VALUE,
  formatBytes,
  formatCount,
  formatDate,
  formatDateTime,
  formatMB,
  formatPercent,
  formatRelativeTime,
} from "@phpanel/core-shared/lib/format";

afterEach(async () => {
  await i18n.changeLanguage("en");
});

// Newer ICU data puts a narrow no-break space before AM and PM.
const plain = (text: string) => text.replace(/\s/gu, " ");

describe("formatBytes", () => {
  it.each([
    [0, "0 B"],
    [512, "512 B"],
    [1023, "1023 B"],
    [1024, "1 KB"],
    [1536, "1.5 KB"],
    [5 * 1024 ** 2, "5 MB"],
    [1024 ** 3 * 2.25, "2.3 GB"],
    [1024 ** 4 * 3, "3 TB"],
    [1024 ** 5 * 2, "2048 TB"],
  ])("writes %d as %s", (bytes, text) => {
    expect(formatBytes(bytes)).toBe(text);
  });

  it("moves to the next unit instead of printing 1024 of the smaller one", () => {
    expect(formatBytes(1024 ** 2 - 1)).toBe("1 MB");
    // An average is not a whole number of bytes.
    expect(formatBytes(1023.6)).toBe("1 KB");
    expect(formatBytes(1023.4)).toBe("1023 B");
    expect(formatMB(1023.96)).toBe("1 GB");
  });

  it.each([undefined, null, Number.NaN, -1, Number.POSITIVE_INFINITY])("shows the placeholder for %s", (bytes) => {
    expect(formatBytes(bytes)).toBe(NO_VALUE);
    expect(formatMB(bytes)).toBe(NO_VALUE);
  });

  it("writes a negative zero as zero", () => {
    expect(formatBytes(-0)).toBe("0 B");
    expect(formatMB(-0)).toBe("0 MB");
  });

  it("uses the decimal mark of the panel language", async () => {
    await i18n.changeLanguage("ro");
    expect(formatBytes(1536)).toBe("1,5 KB");
  });
});

describe("formatMB", () => {
  it.each([
    [0, "0 MB"],
    [512, "512 MB"],
    [1024, "1 GB"],
    [1536, "1.5 GB"],
    [10240, "10 GB"],
    [1024 * 1024 * 2, "2 TB"],
  ])("writes a quota of %d MB as %s", (mb, text) => {
    expect(formatMB(mb)).toBe(text);
  });

  it("shows the placeholder when there is no number", () => {
    expect(formatMB(undefined)).toBe(NO_VALUE);
    expect(formatMB(null)).toBe(NO_VALUE);
  });
});

describe("formatCount", () => {
  it("groups digits the way the panel language does", async () => {
    expect(formatCount(0)).toBe("0");
    expect(formatCount(1234567)).toBe("1,234,567");
    await i18n.changeLanguage("ro");
    expect(formatCount(1234567)).toBe("1.234.567");
  });

  it.each([undefined, null, Number.NaN, Number.POSITIVE_INFINITY])("shows the placeholder for %s", (value) => {
    expect(formatCount(value)).toBe(NO_VALUE);
  });
});

describe("formatPercent", () => {
  it.each([
    [0, "0%"],
    [42, "42%"],
    [45.34, "45.3%"],
    [99.96, "100%"],
    [-0, "0%"],
  ])("writes %d as %s", (value, text) => {
    expect(formatPercent(value)).toBe(text);
  });

  it("uses the decimal mark of the panel language", async () => {
    await i18n.changeLanguage("ro");
    expect(formatPercent(45.34)).toBe("45,3%");
  });

  it.each([undefined, null, Number.NaN, Number.POSITIVE_INFINITY])("shows the placeholder for %s", (value) => {
    expect(formatPercent(value)).toBe(NO_VALUE);
  });
});

describe("formatDateTime and formatDate", () => {
  // Built from local parts, so the expected text is the same in every timezone.
  const when = new Date(2026, 10, 25, 14, 5, 9);

  it("follows the panel language", async () => {
    expect(plain(formatDateTime(when))).toBe("Nov 25, 2026, 2:05 PM");
    expect(plain(formatDateTime(when.toISOString()))).toBe("Nov 25, 2026, 2:05 PM");
    expect(formatDate(when)).toBe("Nov 25, 2026");

    await i18n.changeLanguage("ro");
    expect(formatDateTime(when)).toBe("25 nov. 2026, 14:05");
    expect(formatDate(when.getTime())).toBe("25 nov. 2026");
  });

  it("adds seconds for log lines", () => {
    expect(plain(formatDateTime(when, true))).toBe("Nov 25, 2026, 2:05:09 PM");
  });

  // Go sends 0001-01-01 for a time that was never set.
  it.each([undefined, null, "", "not a date", "0001-01-01T00:00:00Z"])("shows the placeholder for %j", (value) => {
    expect(formatDateTime(value)).toBe(NO_VALUE);
    expect(formatDate(value)).toBe(NO_VALUE);
    expect(formatRelativeTime(value)).toBe(NO_VALUE);
  });
});

describe("formatRelativeTime", () => {
  const now = new Date(2026, 10, 25, 12, 0, 0).getTime();
  const ago = (seconds: number) => new Date(now - seconds * 1000);

  it.each([
    [0, "now"],
    [30, "30 seconds ago"],
    [5 * 60 + 59, "5 minutes ago"],
    [2 * 3600, "2 hours ago"],
    [26 * 3600, "yesterday"],
    [3 * 86400, "3 days ago"],
  ])("writes %d seconds back as %s", (seconds, text) => {
    expect(formatRelativeTime(ago(seconds), now)).toBe(text);
  });

  it("follows the panel language", async () => {
    await i18n.changeLanguage("ro");
    expect(formatRelativeTime(ago(5 * 60), now)).toBe("acum 5 minute");
    expect(formatRelativeTime(ago(26 * 3600), now)).toBe("ieri");
  });

  // A server clock slightly ahead must not read as a time in the future.
  it("never reads as a time in the future", () => {
    expect(formatRelativeTime(new Date(now + 90_000), now)).toBe("now");
  });
});
