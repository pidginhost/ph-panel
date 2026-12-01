import { describe, expect, it } from "vitest";

import {
  assertEventSetAccepted,
  buildRRule,
  eventDraftRangeFromDateClick,
  eventInputValueToWire,
  formatEventInputValue,
  formatFullCalendarDate,
  parseRRule,
  EMPTY_RECURRENCE,
  wireDateToDraftDate,
} from "./eventMutation";

describe("calendar event mutation helpers", () => {
  it("keeps all-day payloads as date-only values", () => {
    expect(eventInputValueToWire("2026-01-05", true)).toBe("2026-01-05");
    expect(formatFullCalendarDate("2026-01-05T00:00:00Z", true)).toBe(
      "2026-01-05",
    );
  });

  it("formats all-day draft dates in local date fields", () => {
    const draftDate = wireDateToDraftDate("2026-01-05T00:00:00Z", true);
    expect(formatEventInputValue(draftDate, true)).toBe("2026-01-05");
  });

  it("normalizes timed datetime-local values to UTC wire instants", () => {
    const wire = eventInputValueToWire("2026-01-05T09:30", false);
    expect(wire).toBe(new Date(2026, 0, 5, 9, 30).toISOString());
  });

  it("turns an all-day date click into a one-day draft range", () => {
    const clicked = new Date(2026, 0, 5);
    const range = eventDraftRangeFromDateClick(clicked, true);

    expect(formatEventInputValue(range.start, true)).toBe("2026-01-05");
    expect(formatEventInputValue(range.end, true)).toBe("2026-01-06");
    expect(formatEventInputValue(clicked, true)).toBe("2026-01-05");
  });

  it("turns a timed date click into a one-hour draft range", () => {
    const range = eventDraftRangeFromDateClick(
      new Date(2026, 0, 5, 9, 30),
      false,
    );

    expect(formatEventInputValue(range.start, false)).toBe("2026-01-05T09:30");
    expect(formatEventInputValue(range.end, false)).toBe("2026-01-05T10:30");
  });

  it("throws when Event/set returns a per-id rejection", () => {
    expect(() =>
      assertEventSetAccepted(
        {
          updated: {},
          not_updated: {
            "ev-1": { title: "event was modified by another client" },
          },
        },
        "update",
        "ev-1",
      ),
    ).toThrow("event was modified by another client");
  });

  it("throws when Event/set omits the requested id without a rejection", () => {
    expect(() =>
      assertEventSetAccepted({ updated: {} }, "update", "ev-1"),
    ).toThrow("Event was not updated");
  });
});

describe("recurrence (RRULE) helpers", () => {
  it("builds an empty rule for 'none'", () => {
    expect(buildRRule(EMPTY_RECURRENCE)).toBe("");
  });

  it("builds FREQ with interval and count", () => {
    expect(
      buildRRule({
        ...EMPTY_RECURRENCE,
        freq: "WEEKLY",
        interval: 2,
        end: "count",
        count: 5,
      }),
    ).toBe("FREQ=WEEKLY;INTERVAL=2;COUNT=5");
  });

  it("builds UNTIL as inclusive end-of-day UTC", () => {
    expect(
      buildRRule({
        ...EMPTY_RECURRENCE,
        freq: "DAILY",
        end: "until",
        until: "2026-03-01",
      }),
    ).toBe("FREQ=DAILY;UNTIL=20260301T235959Z");
  });

  it("omits INTERVAL when 1", () => {
    expect(buildRRule({ ...EMPTY_RECURRENCE, freq: "MONTHLY" })).toBe(
      "FREQ=MONTHLY",
    );
  });

  it("clamps non-finite numeric state before building", () => {
    expect(
      buildRRule({
        ...EMPTY_RECURRENCE,
        freq: "DAILY",
        interval: Number.NaN,
        end: "count",
        count: Number.POSITIVE_INFINITY,
      }),
    ).toBe("FREQ=DAILY;COUNT=1");
  });

  it("round-trips a known rule through parse → build", () => {
    const m = parseRRule("FREQ=WEEKLY;INTERVAL=2;COUNT=5");
    expect(m.freq).toBe("WEEKLY");
    expect(m.interval).toBe(2);
    expect(m.end).toBe("count");
    expect(m.count).toBe(5);
    expect(buildRRule(m)).toBe("FREQ=WEEKLY;INTERVAL=2;COUNT=5");
  });

  it("parses UNTIL back to a local date", () => {
    const m = parseRRule("FREQ=DAILY;UNTIL=20260301T235959Z");
    expect(m.end).toBe("until");
    expect(m.until).toBe("2026-03-01");
  });

  it("treats unsupported rules as custom and preserves them verbatim", () => {
    const raw = "FREQ=WEEKLY;BYDAY=MO,WE,FR";
    const m = parseRRule(raw);
    expect(m.freq).toBe("custom");
    expect(m.raw).toBe(raw);
    expect(buildRRule(m)).toBe(raw);
  });

  it("preserves malformed supported-looking rules as custom", () => {
    for (const raw of [
      "FREQ=DAILY;INTERVAL=0",
      "FREQ=DAILY;COUNT=abc",
      "FREQ=DAILY;UNTIL=20260231T235959Z",
      "FREQ=DAILY;COUNT=3;UNTIL=20260301T235959Z",
    ]) {
      const m = parseRRule(raw);
      expect(m.freq).toBe("custom");
      expect(buildRRule(m)).toBe(raw);
    }
  });

  it("strips an RRULE: prefix and handles empty input", () => {
    expect(parseRRule("RRULE:FREQ=YEARLY").freq).toBe("YEARLY");
    expect(parseRRule(" rrule: FREQ=YEARLY ").freq).toBe("YEARLY");
    expect(parseRRule("").freq).toBe("none");
    expect(parseRRule(undefined).freq).toBe("none");
  });
});
