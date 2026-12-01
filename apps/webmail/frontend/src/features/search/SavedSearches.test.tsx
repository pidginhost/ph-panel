import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: callMock,
  rpc: vi.fn(),
  ref: (id: string, ...path: string[]) =>
    `#${id}${path.length > 0 ? "/" + path.join("/") : ""}`,
  RpcError: class extends Error {
    constructor(
      public readonly method: string,
      public readonly detail: string,
    ) {
      super(`${method}: ${detail}`);
    }
  },
}));

import { MaxSavedSearches } from "@/lib/types";

import { SavedSearches } from "./SavedSearches";
import { useSearch } from "./useSearch";

const SAMPLE = {
  id: "ss-1",
  name: "Invoices",
  filter: { in_mailbox: "mbox-inbox", subject: "invoice" },
  created_at: "2026-05-23T00:00:00Z",
  updated_at: "2026-05-23T00:00:00Z",
};

function wrap(node: ReactNode) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return createElement(
    QueryClientProvider,
    { client: qc },
    createElement(MemoryRouter, null, node),
  );
}

function LocationProbe() {
  const location = useLocation();
  return <span data-testid="location">{location.pathname}</span>;
}

beforeEach(() => {
  callMock.mockReset();
  useSearch.getState().clear();
  // window.confirm/prompt defaults
  vi.spyOn(window, "confirm").mockReturnValue(true);
  vi.spyOn(window, "prompt").mockReturnValue("Renamed");
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("SavedSearches", () => {
  it("renders entries from SavedSearch/get", async () => {
    callMock.mockResolvedValueOnce({ list: [SAMPLE] });
    render(wrap(<SavedSearches />));
    expect(await screen.findByText("Invoices")).toBeTruthy();
    expect(callMock).toHaveBeenCalledWith("SavedSearch/get", {});
  });

  it("surfaces SavedSearch/get failures instead of rendering an empty state", async () => {
    callMock.mockRejectedValueOnce(new Error("network down"));
    render(wrap(<SavedSearches />));
    expect(
      await screen.findByText("Could not load saved searches."),
    ).toBeTruthy();
    expect(screen.queryByText("No saved searches yet.")).toBeNull();
  });

  it("save current calls SavedSearch/set with create payload", async () => {
    callMock
      .mockResolvedValueOnce({ list: [] })
      .mockResolvedValueOnce({ created: { local: SAMPLE } })
      .mockResolvedValueOnce({ list: [SAMPLE] });
    render(wrap(<SavedSearches />));
    useSearch.getState().setText("invoice");
    const input = await screen.findByLabelText("New saved search name");
    fireEvent.change(input, { target: { value: "Invoices" } });
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "SavedSearch/set",
        expect.objectContaining({
          create: expect.objectContaining({
            local: expect.objectContaining({ name: "Invoices" }),
          }),
        }),
      ),
    );
  });

  it("keeps the pending name when SavedSearch/set returns a per-item rejection", async () => {
    callMock
      .mockResolvedValueOnce({ list: [] })
      .mockResolvedValueOnce({ not_created: { local: "duplicate_name" } });
    render(wrap(<SavedSearches />));
    const input = await screen.findByLabelText("New saved search name");
    fireEvent.change(input, { target: { value: "Invoices" } });
    fireEvent.click(screen.getByText("Save"));

    expect(await screen.findByText("Could not save. Try again.")).toBeTruthy();
    expect(input).toHaveValue("Invoices");
  });

  it("does not submit another save while a mutation is pending", async () => {
    let resolveSet!: (value: unknown) => void;
    const pendingSet = new Promise((resolve) => {
      resolveSet = resolve;
    });
    callMock
      .mockResolvedValueOnce({ list: [] })
      .mockReturnValueOnce(pendingSet);
    render(wrap(<SavedSearches />));
    const input = await screen.findByLabelText("New saved search name");
    fireEvent.change(input, { target: { value: "Invoices" } });
    fireEvent.click(screen.getByText("Save"));

    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Save" })).toBeDisabled(),
    );
    fireEvent.submit(input.closest("form")!);
    expect(callMock).toHaveBeenCalledTimes(2);

    resolveSet({ created: { local: SAMPLE } });
    await waitFor(() => expect(input).toHaveValue(""));
  });

  it("disables save at the saved-search cap", async () => {
    callMock.mockResolvedValueOnce({
      list: Array.from({ length: MaxSavedSearches }, (_, i) => ({
        ...SAMPLE,
        id: `ss-${i}`,
        name: `Saved ${i}`,
      })),
    });
    render(wrap(<SavedSearches />));

    const input = await screen.findByLabelText("New saved search name");
    fireEvent.change(input, { target: { value: "Another" } });

    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    expect(screen.getByText("Saved-search limit reached.")).toBeTruthy();
    fireEvent.submit(input.closest("form")!);
    expect(callMock).toHaveBeenCalledTimes(1);
  });

  it("delete calls SavedSearch/set with destroy", async () => {
    callMock
      .mockResolvedValueOnce({ list: [SAMPLE] })
      .mockResolvedValueOnce({ destroyed: ["ss-1"] })
      .mockResolvedValueOnce({ list: [] });
    render(wrap(<SavedSearches />));
    fireEvent.click(await screen.findByText("delete"));
    expect(window.confirm).toHaveBeenCalledWith('Delete "Invoices"?');
    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "SavedSearch/set",
        expect.objectContaining({ destroy: ["ss-1"] }),
      ),
    );
  });

  it("rename calls SavedSearch/set with update", async () => {
    callMock
      .mockResolvedValueOnce({ list: [SAMPLE] })
      .mockResolvedValueOnce({ updated: ["ss-1"] })
      .mockResolvedValueOnce({ list: [{ ...SAMPLE, name: "Renamed" }] });
    render(wrap(<SavedSearches />));
    fireEvent.click(await screen.findByText("rename"));
    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "SavedSearch/set",
        expect.objectContaining({
          update: expect.objectContaining({ "ss-1": { name: "Renamed" } }),
        }),
      ),
    );
  });

  it("does not rename to a blank trimmed name", async () => {
    vi.mocked(window.prompt).mockReturnValue("   ");
    callMock.mockResolvedValueOnce({ list: [SAMPLE] });
    render(wrap(<SavedSearches />));
    fireEvent.click(await screen.findByText("rename"));
    expect(callMock).toHaveBeenCalledTimes(1);
  });

  it("run hydrates useSearch and navigates", async () => {
    callMock.mockResolvedValueOnce({ list: [SAMPLE] });
    render(
      wrap(
        <>
          <SavedSearches />
          <LocationProbe />
        </>,
      ),
    );
    fireEvent.click(await screen.findByText("Invoices"));
    expect(useSearch.getState().savedSearchId).toBe("ss-1");
    await waitFor(() =>
      expect(screen.getByTestId("location")).toHaveTextContent("/search/ss-1"),
    );
  });
});
