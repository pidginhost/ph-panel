// Mail-filter panel tests.
//
// The panel reads the account's filters (Filter/get), edits a local
// working copy, and writes the whole set back on Save (Filter/set). It
// surfaces the panel's validation code as a readable message.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: callMock,
  RpcError: class RpcError extends Error {
    detail: string;
    status?: number;
    constructor(method: string, detail: string, opts: { status?: number } = {}) {
      super(`${method}: ${detail}`);
      this.detail = detail;
      this.status = opts.status;
    }
  },
}));

import { Filters } from "./Filters";
import { FILTERS_QUERY_KEY } from "./useFilters";
import { RpcError } from "@/lib/rpc";

function testQueryClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function providers(node: ReactNode, qc = testQueryClient()) {
  return <QueryClientProvider client={qc}>{node}</QueryClientProvider>;
}

function mockGet(filters: unknown[]) {
  callMock.mockImplementation((method: string, args?: { filters?: unknown[] }) => {
    if (method === "Filter/get") return Promise.resolve({ filters });
    if (method === "Filter/set") {
      return Promise.resolve({ filters: args?.filters ?? filters });
    }
    return Promise.resolve({});
  });
}

function lastSetPayload() {
  const set = [...callMock.mock.calls].reverse().find((c) => c[0] === "Filter/set");
  return set?.[1] as { filters: Array<Record<string, unknown>> } | undefined;
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe("Filters", () => {
  it("lists existing filters", async () => {
    mockGet([
      {
        id: "f1",
        name: "Bills",
        enabled: true,
        field: "from",
        operator: "contains",
        value: "billing@x.com",
        action: "fileinto",
        destination: "Bills Folder",
      },
    ]);
    render(providers(<Filters />));

    expect(await screen.findByDisplayValue("Bills")).toBeInTheDocument();
    expect(screen.getByDisplayValue("billing@x.com")).toBeInTheDocument();
    expect(screen.getByDisplayValue("Bills Folder")).toBeInTheDocument();
  });

  it("shows an empty state with no filters", async () => {
    mockGet([]);
    render(providers(<Filters />));

    expect(await screen.findByText(/no filters yet/i)).toBeInTheDocument();
  });

  it("adds a filter and saves the whole set", async () => {
    const user = userEvent.setup();
    mockGet([]);
    render(providers(<Filters />));
    await screen.findByText(/no filters yet/i);

    await user.click(screen.getByRole("button", { name: /add filter/i }));
    await user.type(screen.getByLabelText(/filter 1 name/i), "Newsletters");
    await user.type(screen.getByLabelText(/filter 1 value/i), "news@x.com");
    await user.click(screen.getByRole("button", { name: /save filters/i }));

    await waitFor(() => {
      const payload = lastSetPayload();
      expect(payload?.filters).toHaveLength(1);
      expect(payload?.filters[0]).toMatchObject({
        name: "Newsletters",
        field: "from",
        value: "news@x.com",
        action: "keep",
      });
    });
  });

  it("adopts the normalised filters returned by save", async () => {
    const user = userEvent.setup();
    callMock.mockImplementation((method: string) => {
      if (method === "Filter/get") return Promise.resolve({ filters: [] });
      if (method === "Filter/set") {
        return Promise.resolve({
          filters: [
            {
              id: "gen-1",
              name: "Filter 1",
              enabled: true,
              field: "from",
              operator: "contains",
              value: "news@x.com",
              action: "keep",
            },
          ],
        });
      }
      return Promise.resolve({});
    });
    render(providers(<Filters />));
    await screen.findByText(/no filters yet/i);

    await user.click(screen.getByRole("button", { name: /add filter/i }));
    await user.type(screen.getByLabelText(/filter 1 value/i), "news@x.com");
    await user.click(screen.getByRole("button", { name: /save filters/i }));

    expect(await screen.findByDisplayValue("Filter 1")).toBeInTheDocument();
    expect(screen.queryByText(/unsaved changes/i)).not.toBeInTheDocument();
  });

  it("keeps dirty edits when the filters query refetches", async () => {
    const user = userEvent.setup();
    const qc = testQueryClient();
    let gets = 0;
    callMock.mockImplementation((method: string) => {
      if (method === "Filter/get") {
        gets += 1;
        return Promise.resolve({
          filters: [
            {
              id: "f1",
              name: gets === 1 ? "Bills" : "Server update",
              enabled: true,
              field: "from",
              operator: "contains",
              value: "billing@x.com",
              action: "keep",
            },
          ],
        });
      }
      return Promise.resolve({});
    });
    render(providers(<Filters />, qc));
    const name = await screen.findByDisplayValue("Bills");

    await user.clear(name);
    await user.type(name, "Edited locally");
    await act(async () => {
      await qc.invalidateQueries({ queryKey: FILTERS_QUERY_KEY });
    });
    await waitFor(() => expect(gets).toBe(2));

    expect(screen.getByDisplayValue("Edited locally")).toBeInTheDocument();
    expect(screen.queryByDisplayValue("Server update")).not.toBeInTheDocument();
  });

  it("deletes a filter and saves without it", async () => {
    const user = userEvent.setup();
    mockGet([
      { id: "f1", name: "Keep me", enabled: true, field: "from", operator: "contains", value: "a", action: "keep" },
      { id: "f2", name: "Drop me", enabled: true, field: "to", operator: "is", value: "b", action: "discard" },
    ]);
    render(providers(<Filters />));
    await screen.findByDisplayValue("Drop me");

    await user.click(screen.getByRole("button", { name: /delete filter 2/i }));
    await user.click(screen.getByRole("button", { name: /save filters/i }));

    await waitFor(() => {
      const payload = lastSetPayload();
      expect(payload?.filters).toHaveLength(1);
      expect(payload?.filters[0]).toMatchObject({ name: "Keep me" });
    });
  });

  it("reveals the destination field for forward and move actions", async () => {
    const user = userEvent.setup();
    mockGet([
      { id: "f1", name: "x", enabled: true, field: "from", operator: "contains", value: "a", action: "keep" },
    ]);
    render(providers(<Filters />));
    await screen.findByDisplayValue("x");

    expect(screen.queryByLabelText(/filter 1 destination/i)).not.toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText(/filter 1 action/i), "fileinto");
    expect(screen.getByLabelText(/filter 1 destination/i)).toBeInTheDocument();
  });

  it("shows a readable message when the panel rejects the set", async () => {
    const user = userEvent.setup();
    callMock.mockImplementation((method: string) => {
      if (method === "Filter/get") {
        return Promise.resolve({
          filters: [
            { id: "f1", name: "Bad", enabled: true, field: "from", operator: "contains", value: "a", action: "keep" },
          ],
        });
      }
      return Promise.reject(
        new RpcError("Filter/set", "email_filter_action_invalid", { status: 422 }),
      );
    });
    render(providers(<Filters />));
    await screen.findByDisplayValue("Bad");

    // Make a change so Save is enabled.
    await user.type(screen.getByLabelText(/filter 1 value/i), "z");
    await user.click(screen.getByRole("button", { name: /save filters/i }));

    expect(await screen.findByText(/choose a valid action/i)).toBeInTheDocument();
  });
});
