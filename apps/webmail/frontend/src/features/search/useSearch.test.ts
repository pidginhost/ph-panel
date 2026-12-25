import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const rpcMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  rpc: rpcMock,
  ref: (callId: string, ...path: string[]) =>
    `#${callId}${path.length > 0 ? "/" + path.join("/") : ""}`,
}));

import {
  buildFilter,
  isFolderOnly,
  useSearch,
  useSearchResults,
} from "./useSearch";

beforeEach(() => {
  rpcMock.mockReset();
  useSearch.getState().clear();
});

function queryWrapper() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return function Wrapper({ children }: { children: ReactNode }) {
    return createElement(QueryClientProvider, { client }, children);
  };
}

describe("useSearch / buildFilter", () => {
  it("returns folder-only filter when nothing is set", () => {
    const f = buildFilter(useSearch.getState());
    expect(f).toEqual({ in_mailbox: "mbox-inbox" });
    expect(isFolderOnly(f)).toBe(true);
  });

  it("text term builds subject OR body sub-tree", () => {
    useSearch.getState().setText("invoice");
    const f = buildFilter(useSearch.getState());
    expect(f.in_mailbox).toBe("mbox-inbox");
    // single condition collapses onto the root: operator OR with two children.
    expect(f.operator).toBe("OR");
    expect(f.conditions?.[0]?.subject).toBe("invoice");
    expect(f.conditions?.[1]?.body).toBe("invoice");
  });

  it("chip + text composes under AND", () => {
    const s = useSearch.getState();
    s.setText("renewal");
    s.setChip("from", "acme.com");
    const f = buildFilter(useSearch.getState());
    expect(f.operator).toBe("AND");
    expect(f.conditions).toHaveLength(2);
  });

  it("has_attachment chip emits the bool", () => {
    useSearch.getState().setHasAttachment(true);
    const f = buildFilter(useSearch.getState());
    expect(f.has_attachment).toBe(true);
    expect(isFolderOnly(f)).toBe(false);
  });

  it("keeps has_attachment root-scoped when combined with free text", () => {
    const s = useSearch.getState();
    s.setText("invoice");
    s.setHasAttachment(true);
    const f = buildFilter(useSearch.getState());
    expect(f.has_attachment).toBe(true);
    expect(f.operator).toBe("OR");
    expect(f.conditions?.some((c) => c.has_attachment !== undefined)).toBe(
      false,
    );
  });

  it("date range serializes as RFC3339 UTC midnight", () => {
    useSearch.getState().setDateRange("2026-05-01", "2026-06-01");
    const f = buildFilter(useSearch.getState());
    expect(f.after).toBe("2026-05-01T00:00:00Z");
    expect(f.before).toBe("2026-06-01T00:00:00Z");
  });

  it("changing a chip clears the saved-search id", () => {
    useSearch
      .getState()
      .hydrateFromFilter({ in_mailbox: "mbox-inbox", subject: "x" }, "ss-1");
    expect(useSearch.getState().savedSearchId).toBe("ss-1");
    useSearch.getState().setText("y");
    expect(useSearch.getState().savedSearchId).toBe("");
  });

  it("hydrateFromFilter pulls fields out", () => {
    useSearch.getState().hydrateFromFilter(
      {
        in_mailbox: "mbox-sent",
        from: "alice",
        has_attachment: true,
        after: "2026-05-01T00:00:00Z",
      },
      "ss-2",
    );
    const s = useSearch.getState();
    expect(s.mailboxId).toBe("mbox-sent");
    expect(s.from).toBe("alice");
    expect(s.hasAttachment).toBe(true);
    expect(s.after).toBe("2026-05-01");
    expect(s.savedSearchId).toBe("ss-2");
  });

  it("hydrates filters produced by buildFilter", () => {
    const s = useSearch.getState();
    s.setMailbox("mbox-sent");
    s.setText("invoice");
    s.setChip("from", "billing@example.com");
    s.setHasAttachment(false);
    s.setDateRange("2026-05-01", "2026-06-01");

    const filter = buildFilter(useSearch.getState());
    useSearch.getState().clear();
    useSearch.getState().hydrateFromFilter(filter, "ss-3");

    const hydrated = useSearch.getState();
    expect(hydrated.mailboxId).toBe("mbox-sent");
    expect(hydrated.text).toBe("invoice");
    expect(hydrated.from).toBe("billing@example.com");
    expect(hydrated.hasAttachment).toBe(false);
    expect(hydrated.after).toBe("2026-05-01");
    expect(hydrated.before).toBe("2026-06-01");
    expect(buildFilter(hydrated)).toEqual(filter);
  });

  it("does not rewrite unsupported OR filters into different UI semantics", () => {
    useSearch.getState().hydrateFromFilter(
      {
        in_mailbox: "mbox-inbox",
        operator: "OR",
        conditions: [{ subject: "invoice" }, { from: "billing@example.com" }],
      },
      "ss-4",
    );
    const s = useSearch.getState();
    expect(s.text).toBe("");
    expect(s.from).toBe("");
    expect(s.savedSearchId).toBe("ss-4");
  });

  it("empty chip value does not activate the base terminal", () => {
    useSearch.getState().setChip("from", "");
    const f = buildFilter(useSearch.getState());
    expect(f).toEqual({ in_mailbox: "mbox-inbox" });
    expect(isFolderOnly(f)).toBe(true);
  });

  it("clear resets to defaults", () => {
    useSearch.getState().setText("x");
    useSearch.getState().setHasAttachment(false);
    useSearch.getState().clear();
    const s = useSearch.getState();
    expect(s.text).toBe("");
    expect(s.hasAttachment).toBeUndefined();
    expect(s.mailboxId).toBe("mbox-inbox");
  });

  it("search results use the dispatcher back-reference and row properties", async () => {
    useSearch.getState().setText("invoice");
    rpcMock.mockResolvedValueOnce([
      [
        "Email/query",
        {
          ids: ["m:mbox-inbox:7:41"],
          total: 1,
        },
        "0",
      ],
      [
        "Email/get",
        {
          list: [
            {
              id: "m:mbox-inbox:7:41",
              thread_id: "t-aa",
              from: "billing@example.com",
              subject: "Invoice",
              preview: "Due soon",
              received_at: "2026-05-23T10:00:00Z",
              flags: ["\\Seen"],
            },
          ],
        },
        "1",
      ],
    ]);

    const { result } = renderHook(() => useSearchResults(25), {
      wrapper: queryWrapper(),
    });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(rpcMock).toHaveBeenCalledTimes(1);
    expect(rpcMock.mock.calls[0]?.[0]).toEqual([
      [
        "Email/query",
        {
          filter: {
            in_mailbox: "mbox-inbox",
            operator: "OR",
            conditions: [
              { in_mailbox: "", subject: "invoice" },
              { in_mailbox: "", body: "invoice" },
            ],
          },
          sort: [{ property: "received_at", is_ascending: false }],
          position: 0,
          limit: 25,
          collapse_threads: true,
        },
        "0",
      ],
      [
        "Email/get",
        {
          ids: "#0/ids",
          properties: [
            "thread_id",
            "from",
            "subject",
            "preview",
            "received_at",
            "flags",
          ],
        },
        "1",
      ],
    ]);
    expect(result.current.data?.pages[0]?.rows).toEqual([
      {
        thread_id: "t-aa",
        email_id: "m:mbox-inbox:7:41",
        from: "billing@example.com",
        subject: "Invoice",
        preview: "Due soon",
        received_at: "2026-05-23T10:00:00Z",
        flags: ["\\Seen"],
      },
    ]);
  });

  it("keeps each hit on its own thread when one id is gone", async () => {
    useSearch.getState().setText("invoice");
    rpcMock.mockResolvedValueOnce([
      [
        "Email/query",
        { ids: ["m3", "m2"], thread_ids: ["t3", "t2"], total: 2 },
        "0",
      ],
      ["Email/get", { list: [{ id: "m2", thread_id: "" }] }, "1"],
    ]);
    const { result } = renderHook(() => useSearchResults(25), {
      wrapper: queryWrapper(),
    });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.pages[0]).toMatchObject({
      rows: [{ thread_id: "t2", email_id: "m2" }],
      next: 2,
    });
  });
});
