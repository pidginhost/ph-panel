import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { call } from "@/lib/rpc";
import Calendar from "./Calendar";

function renderCalendar(path: string) {
  const client = new QueryClient();
  client.setQueryData(["calendar", "list"], []);
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/calendar/:view?" element={<Calendar />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

vi.mock("@/lib/rpc", () => ({ call: vi.fn() }));

function expectTitle(title: string) {
  // Intl range separators differ between ICU versions and FullCalendar majors.
  const headings = screen
    .getAllByRole("heading")
    .map((heading) =>
      heading.textContent
        ?.replace(/\s*[\u2013-\u2014-]\s*/g, " - ")
        .replace(/\s+/g, " "),
    );
  expect(headings).toContain(title);
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date(2026, 10, 11, 12));
});

afterEach(() => {
  vi.useRealTimers();
});

describe("Calendar completeness", () => {
  it.each([true, false])("incomplete list: %s", async (incomplete) => {
    vi.mocked(call).mockImplementation(async (method) =>
      method === "Calendar/get"
        ? { list: [{ id: "cal-1", name: "Work", color: "" }], not_found: [] }
        : {
            list: [
              {
                event_id: "e1",
                calendar_id: "cal-1",
                recurrence_key: "master",
                starts_at: "2026-11-11T09:00:00Z",
                ends_at: "2026-11-11T10:00:00Z",
                all_day: false,
                summary: "Standup",
                is_exception: false,
              },
            ],
            incomplete,
          },
    );
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={["/calendar"]}>
          <Routes>
            <Route path="/calendar/:view?" element={<Calendar />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Standup")).toBeInTheDocument();
    const notice = screen.queryByText(/not every event is shown/i);
    if (incomplete) expect(notice).toBeInTheDocument();
    else expect(notice).toBeNull();
  });
});

describe("Calendar titles", () => {
  it.each([
    ["/calendar", "November 2026"],
    ["/calendar/week", "Nov 8 - 14, 2026"],
    ["/calendar/day", "November 11, 2026"],
    ["/calendar/agenda", "Nov 8 - 14, 2026"],
  ])("shows the v6 title for %s", (path, title) => {
    renderCalendar(path);
    expectTitle(title);
  });

  it("updates the range when navigating and switching views", () => {
    renderCalendar("/calendar/week");
    fireEvent.click(screen.getByRole("button", { name: /next week/i }));
    expectTitle("Nov 15 - 21, 2026");
    fireEvent.click(screen.getByRole("link", { name: "Day" }));
    expectTitle("November 15, 2026");
    fireEvent.click(screen.getByRole("link", { name: "Month" }));
    expectTitle("November 2026");
  });

  it.each([
    [new Date(2026, 10, 30, 12), "Nov 29 - Dec 5, 2026"],
    [new Date(2026, 11, 31, 12), "Dec 27, 2026 - Jan 2, 2027"],
  ])("shows both endpoints across a boundary at %s", (date, title) => {
    vi.setSystemTime(date);
    renderCalendar("/calendar/week");
    expectTitle(title);
  });
});
