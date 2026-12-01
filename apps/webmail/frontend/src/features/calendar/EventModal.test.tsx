import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  call: vi.fn(),
}));

vi.mock("@/lib/rpc", () => ({
  call: mocks.call,
}));

import { EventModal, type EventModalDraft } from "./EventModal";
import type { CalendarWire } from "./useCalendars";

const draft: EventModalDraft = {
  calendarID: "cal-1",
  summary: "Planning",
  location: "",
  start: new Date("2026-05-31T10:00:00"),
  end: new Date("2026-05-31T11:00:00"),
  allDay: false,
};

const calendars: CalendarWire[] = [
  {
    id: "cal-1",
    slug: "work",
    name: "Work",
    description: "",
    color: "#2563eb",
    timezone: "UTC",
    ctag: "1",
    sync_token: 1,
    created_at: "2026-05-31T00:00:00Z",
    updated_at: "2026-05-31T00:00:00Z",
  },
];

function renderEventModal(onClose = vi.fn()) {
  return render(
    <EventModal
      draft={draft}
      calendars={calendars}
      onClose={onClose}
      onSaved={vi.fn()}
    />,
  );
}

beforeEach(() => {
  mocks.call.mockReset();
});

describe("EventModal focus handling", () => {
  it("keeps field focus across parent rerenders and lets inputs receive keys", async () => {
    const user = userEvent.setup();
    const closeA = vi.fn();
    const closeB = vi.fn();
    const opener = document.createElement("button");
    document.body.append(opener);
    opener.focus();

    const { rerender } = renderEventModal(closeA);
    const location = screen.getByLabelText("Location");

    await user.click(location);
    await user.type(location, "Room");
    expect(location).toHaveValue("Room");

    rerender(
      <EventModal
        draft={draft}
        calendars={calendars}
        onClose={closeB}
        onSaved={vi.fn()}
      />,
    );

    expect(location).toHaveFocus();
    await user.type(location, " 12");
    expect(location).toHaveValue("Room 12");

    opener.remove();
  });

  it("restores focus to the opener on unmount", () => {
    const opener = document.createElement("button");
    document.body.append(opener);
    opener.focus();

    const { unmount } = renderEventModal();

    expect(screen.getByLabelText("Title")).toHaveFocus();
    unmount();

    expect(opener).toHaveFocus();
    opener.remove();
  });

  it("does not focus a removed opener during cleanup", () => {
    const opener = document.createElement("button");
    const focus = vi.fn(() => {
      throw new Error("removed opener focused");
    });
    Object.defineProperty(opener, "focus", {
      configurable: true,
      value: focus,
    });
    document.body.append(opener);
    HTMLElement.prototype.focus.call(opener);

    const { unmount } = renderEventModal();
    opener.remove();

    expect(() => unmount()).not.toThrow();
    expect(focus).not.toHaveBeenCalled();
  });

  it("uses the latest close handler for Escape", () => {
    const closeA = vi.fn();
    const closeB = vi.fn();
    const { rerender } = renderEventModal(closeA);

    rerender(
      <EventModal
        draft={draft}
        calendars={calendars}
        onClose={closeB}
        onSaved={vi.fn()}
      />,
    );
    fireEvent.keyDown(document, { key: "Escape" });

    expect(closeA).not.toHaveBeenCalled();
    expect(closeB).toHaveBeenCalledTimes(1);
  });
});

describe("EventModal recurrence payload", () => {
  it("preserves custom RRULE text when saving an ordinary edit", async () => {
    mocks.call.mockResolvedValueOnce({ updated: { "event-1": {} } });
    const user = userEvent.setup();
    const onClose = vi.fn();
    const onSaved = vi.fn();
    render(
      <EventModal
        draft={{
          ...draft,
          eventId: "event-1",
          etag: '"v1"',
          rrule: "FREQ=WEEKLY;BYDAY=MO,WE,FR",
        }}
        calendars={calendars}
        onClose={onClose}
        onSaved={onSaved}
      />,
    );

    await user.clear(screen.getByLabelText("Title"));
    await user.type(screen.getByLabelText("Title"), "Renamed");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(mocks.call).toHaveBeenCalledWith("Event/set", {
      calendar_id: "cal-1",
      update: {
        "event-1": expect.objectContaining({
          summary: "Renamed",
          rrule: "FREQ=WEEKLY;BYDAY=MO,WE,FR",
        }),
      },
    });
  });

  it("sends an empty RRULE when the editor clears recurrence", async () => {
    mocks.call.mockResolvedValueOnce({ updated: { "event-1": {} } });
    const user = userEvent.setup();
    render(
      <EventModal
        draft={{
          ...draft,
          eventId: "event-1",
          etag: '"v1"',
          rrule: "FREQ=DAILY",
        }}
        calendars={calendars}
        onClose={vi.fn()}
        onSaved={vi.fn()}
      />,
    );

    await user.selectOptions(screen.getByLabelText("Repeat frequency"), "none");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(mocks.call).toHaveBeenCalledTimes(1));
    expect(mocks.call).toHaveBeenCalledWith("Event/set", {
      calendar_id: "cal-1",
      update: {
        "event-1": expect.objectContaining({
          rrule: "",
        }),
      },
    });
  });
});
