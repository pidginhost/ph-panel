import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";

import { FilterChips } from "./FilterChips";
import { useSearch } from "./useSearch";

beforeEach(() => {
  useSearch.getState().clear();
});

describe("FilterChips", () => {
  it("writes a chip into the store", () => {
    render(<FilterChips />);
    fireEvent.change(screen.getByLabelText("From"), {
      target: { value: "alice" },
    });
    expect(useSearch.getState().from).toBe("alice");
  });

  it("clears a chip with an empty value", () => {
    useSearch.getState().setChip("from", "alice");
    render(<FilterChips />);
    fireEvent.change(screen.getByLabelText("From"), {
      target: { value: "" },
    });
    expect(useSearch.getState().from).toBe("");
  });

  it("cycles attachment three states", () => {
    render(<FilterChips />);
    const select = screen.getByLabelText("Attachment");
    fireEvent.change(select, { target: { value: "yes" } });
    expect(useSearch.getState().hasAttachment).toBe(true);
    fireEvent.change(select, { target: { value: "no" } });
    expect(useSearch.getState().hasAttachment).toBe(false);
    fireEvent.change(select, { target: { value: "any" } });
    expect(useSearch.getState().hasAttachment).toBeUndefined();
  });
});
