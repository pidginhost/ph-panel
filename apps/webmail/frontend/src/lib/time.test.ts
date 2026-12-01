import { describe, expect, it } from "vitest";
import { formatRelative } from "./time";

const now = new Date("2026-01-01T10:00:00Z");

describe("formatRelative", () => {
  it("renders 'now' for sub-minute deltas", () => {
    const d = new Date("2026-01-01T09:59:30Z");
    expect(formatRelative(d, now)).toBe("now");
  });

  it("renders <N>m for sub-hour deltas", () => {
    expect(formatRelative(new Date("2026-01-01T09:55:00Z"), now)).toBe("5m");
    expect(formatRelative(new Date("2026-01-01T09:01:00Z"), now)).toBe("59m");
  });

  it("renders <N>h for sub-day deltas", () => {
    expect(formatRelative(new Date("2026-01-01T07:00:00Z"), now)).toBe("3h");
  });

  it("renders <N>d for sub-week deltas", () => {
    expect(formatRelative(new Date("2025-12-29T10:00:00Z"), now)).toBe("3d");
  });

  it("falls back to a locale date for >= 1 week", () => {
    const out = formatRelative(new Date("2025-12-01T10:00:00Z"), now);
    expect(out).not.toMatch(/^(now|\d+[mhd])$/);
    expect(out.length).toBeGreaterThan(0);
  });
});
