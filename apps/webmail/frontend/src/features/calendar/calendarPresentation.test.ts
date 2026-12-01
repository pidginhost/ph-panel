import { describe, expect, it } from "vitest";

import {
  VIEW_TO_FULLCALENDAR,
  calendarEventColors,
  textColorForCalendarColor,
  viewFromParam,
} from "./calendarPresentation";

describe("calendar view presentation", () => {
  it("maps the bare /calendar route to the month grid", () => {
    expect(viewFromParam(undefined)).toBe("month");
    expect(VIEW_TO_FULLCALENDAR[viewFromParam(undefined)]).toBe("dayGridMonth");
  });

  it("maps supported route params to FullCalendar views", () => {
    expect(VIEW_TO_FULLCALENDAR[viewFromParam("week")]).toBe("timeGridWeek");
    expect(VIEW_TO_FULLCALENDAR[viewFromParam("day")]).toBe("timeGridDay");
    expect(VIEW_TO_FULLCALENDAR[viewFromParam("agenda")]).toBe("listWeek");
  });

  it("falls back to the month view for unknown route params", () => {
    expect(viewFromParam("quarter")).toBe("month");
  });
});

describe("calendar event colors", () => {
  it("uses light text on dark calendar colors", () => {
    expect(textColorForCalendarColor("#0f172a")).toBe("#ffffff");
  });

  it("uses dark text on light calendar colors", () => {
    expect(textColorForCalendarColor("#f8fafc")).toBe("#111827");
  });

  it("does not force a text color when the calendar color is malformed", () => {
    expect(textColorForCalendarColor("blue")).toBeUndefined();
  });

  it("sets matching background and border colors with a readable text color", () => {
    expect(calendarEventColors("#ffffff")).toEqual({
      color: "#ffffff",
      contrastColor: "#111827",
    });
  });
});
