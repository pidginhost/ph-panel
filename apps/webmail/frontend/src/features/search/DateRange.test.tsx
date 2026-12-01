import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vitest";

import { DateRange } from "./DateRange";
import { useSearch } from "./useSearch";

beforeEach(() => {
  useSearch.getState().clear();
});

describe("DateRange", () => {
  it("writes after into the store", () => {
    render(<DateRange />);
    fireEvent.change(screen.getByLabelText("After date"), {
      target: { value: "2026-05-01" },
    });
    expect(useSearch.getState().after).toBe("2026-05-01");
  });

  it("clear-dates button resets both", () => {
    useSearch.getState().setDateRange("2026-05-01", "2026-06-01");
    render(<DateRange />);
    fireEvent.click(screen.getByText("clear dates"));
    expect(useSearch.getState().after).toBe("");
    expect(useSearch.getState().before).toBe("");
  });

  it("exposes clear dates as a keyboard button with a focus outline", async () => {
    const user = userEvent.setup();
    useSearch.getState().setDateRange("2026-05-01", "2026-06-01");
    render(<DateRange />);

    const clear = screen.getByRole("button", { name: "clear dates" });
    clear.focus();
    expect(clear).toHaveFocus();
    expect(clear).toHaveClass("focus-visible:outline");

    await user.keyboard("{Enter}");

    expect(useSearch.getState().after).toBe("");
    expect(useSearch.getState().before).toBe("");
  });
});
