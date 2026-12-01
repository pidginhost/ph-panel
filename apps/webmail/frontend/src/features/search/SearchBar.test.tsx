import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { SearchBar } from "./SearchBar";
import { useSearch } from "./useSearch";

beforeEach(() => {
  vi.useFakeTimers();
  useSearch.getState().clear();
});

afterEach(() => {
  vi.useRealTimers();
});

describe("SearchBar", () => {
  it("debounces input into the store", () => {
    render(<SearchBar />);
    const input = screen.getByLabelText("Search mail");
    fireEvent.change(input, { target: { value: "invoice" } });
    expect(useSearch.getState().text).toBe("");
    act(() => {
      vi.advanceTimersByTime(249);
    });
    expect(useSearch.getState().text).toBe("");
    act(() => {
      vi.advanceTimersByTime(1);
    });
    expect(useSearch.getState().text).toBe("invoice");
  });

  it("commits the draft on blur before the debounce expires", () => {
    render(<SearchBar />);
    const input = screen.getByLabelText("Search mail");
    fireEvent.change(input, { target: { value: "renewal" } });

    fireEvent.blur(input);

    expect(useSearch.getState().text).toBe("renewal");
    act(() => {
      vi.advanceTimersByTime(250);
    });
    expect(useSearch.getState().text).toBe("renewal");
  });

  it("exposes the global search focus target", () => {
    render(<SearchBar />);
    expect(screen.getByLabelText("Search mail")).toHaveAttribute(
      "id",
      "search-input",
    );
  });

  it("reflects external store changes (saved-search hydrate)", () => {
    render(<SearchBar />);
    act(() => {
      useSearch.getState().setText("renewal");
    });
    const input = screen.getByLabelText("Search mail") as HTMLInputElement;
    expect(input.value).toBe("renewal");
  });
});
