import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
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

import { useLiveMailboxState } from "./useLiveMailboxState";

// FakeEventSource implements the bits the hook touches. It records
// the URL the hook opened, exposes dispatch for the test to
// fire mailbox_changed / resync from outside, and remembers whether
// close() was called.
class FakeEventSource {
  static instances: FakeEventSource[] = [];
  url: string;
  withCredentials: boolean;
  closed = false;
  listeners: Record<string, ((ev: MessageEvent) => void)[]> = {};

  constructor(url: string, init?: EventSourceInit) {
    this.url = url;
    this.withCredentials = init?.withCredentials ?? false;
    FakeEventSource.instances.push(this);
  }

  addEventListener(type: string, fn: (ev: MessageEvent) => void) {
    (this.listeners[type] ||= []).push(fn);
  }

  dispatch(type: string, data: unknown) {
    const ev = new MessageEvent(type, { data: JSON.stringify(data) });
    (this.listeners[type] ?? []).forEach((fn) => fn(ev));
  }

  close() {
    this.closed = true;
  }
}

function streamToken(token: string, expiresAt?: string) {
  return {
    token,
    expires_at:
      expiresAt ?? new Date(Date.now() + 120_000).toISOString(),
  };
}

function wrapper() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return {
    qc,
    render: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: qc }, children),
  };
}

beforeEach(() => {
  callMock.mockReset();
  FakeEventSource.instances = [];
  // @ts-expect-error — replace the global EventSource with the fake.
  global.EventSource = FakeEventSource;
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("useLiveMailboxState", () => {
  it("mints a token and opens EventSource for the mailbox", async () => {
    callMock.mockResolvedValueOnce(streamToken("tok-1"));
    const { render } = wrapper();
    renderHook(() => useLiveMailboxState("mbox-inbox"), { wrapper: render });
    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));
    expect(callMock).toHaveBeenCalledWith("EventStreamToken/create", {
      mailbox_id: "mbox-inbox",
    });
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
    const es = FakeEventSource.instances[0]!;
    expect(es.url).toContain("stream_token=tok-1");
    expect(es.withCredentials).toBe(true);
  });

  it("mailbox_changed invalidates threadList for that mailbox", async () => {
    callMock.mockResolvedValueOnce(streamToken("t"));
    const { qc, render } = wrapper();
    const invalidate = vi.spyOn(qc, "invalidateQueries");
    renderHook(() => useLiveMailboxState("mbox-inbox"), { wrapper: render });
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
    act(() => {
      FakeEventSource.instances[0]!.dispatch("mailbox_changed", {
        mailbox_id: "mbox-inbox",
        exists: 1,
      });
    });
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: ["threadList", "mbox-inbox"],
    });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["mailboxes"] });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["thread"] });
  });

  it("resync invalidates and records the reason", async () => {
    callMock.mockResolvedValueOnce(streamToken("t"));
    const { qc, render } = wrapper();
    const invalidate = vi.spyOn(qc, "invalidateQueries");
    const { result } = renderHook(
      () => useLiveMailboxState("mbox-inbox"),
      { wrapper: render },
    );
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
    act(() => {
      FakeEventSource.instances[0]!.dispatch("resync", {
        mailbox_id: "mbox-inbox",
        reason: "replay_window_missed",
      });
    });
    expect(result.current.lastResyncReason).toBe("replay_window_missed");
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: ["threadList", "mbox-inbox"],
    });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["mailboxes"] });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["thread"] });
  });

  it("guards malformed event payloads", async () => {
    callMock.mockResolvedValueOnce(streamToken("t"));
    const { qc, render } = wrapper();
    const invalidate = vi.spyOn(qc, "invalidateQueries");
    const { result } = renderHook(
      () => useLiveMailboxState("mbox-inbox"),
      { wrapper: render },
    );
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
    act(() => {
      FakeEventSource.instances[0]!.dispatch("mailbox_changed", {});
    });
    expect(invalidate).not.toHaveBeenCalled();

    act(() => {
      FakeEventSource.instances[0]!.dispatch("resync", {});
    });
    expect(result.current.lastResyncReason).toBeNull();
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: ["threadList", "mbox-inbox"],
    });
  });

  it("empty mailbox keeps the hook idle", () => {
    const { render } = wrapper();
    renderHook(() => useLiveMailboxState(""), { wrapper: render });
    expect(callMock).not.toHaveBeenCalled();
    expect(FakeEventSource.instances).toHaveLength(0);
  });

  it("closes the source on unmount", async () => {
    callMock.mockResolvedValueOnce(streamToken("t"));
    const { render } = wrapper();
    const { unmount } = renderHook(
      () => useLiveMailboxState("mbox-inbox"),
      { wrapper: render },
    );
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
    const es = FakeEventSource.instances[0]!;
    unmount();
    expect(es.closed).toBe(true);
  });

  it("closes the old source and ignores stale events on mailbox switch", async () => {
    callMock
      .mockResolvedValueOnce(streamToken("tok-a"))
      .mockResolvedValueOnce(streamToken("tok-b"));
    const { qc, render } = wrapper();
    const invalidate = vi.spyOn(qc, "invalidateQueries");
    const { rerender } = renderHook(
      ({ mailboxId }) => useLiveMailboxState(mailboxId),
      {
        initialProps: { mailboxId: "mbox-a" },
        wrapper: render,
      },
    );
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
    const first = FakeEventSource.instances[0]!;
    rerender({ mailboxId: "mbox-b" });
    await waitFor(() => expect(first.closed).toBe(true));
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(2));

    act(() => {
      first.dispatch("mailbox_changed", {
        mailbox_id: "mbox-a",
        exists: 1,
      });
    });
    expect(invalidate).not.toHaveBeenCalled();

    act(() => {
      FakeEventSource.instances[1]!.dispatch("mailbox_changed", {
        mailbox_id: "mbox-b",
        exists: 1,
      });
    });
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: ["threadList", "mbox-b"],
    });
  });

  it("remints and opens a fresh source after the token expires", async () => {
    callMock
      .mockResolvedValueOnce(
        streamToken("tok-old", new Date(Date.now() + 200).toISOString()),
      )
      .mockResolvedValueOnce(
        streamToken("tok-new", new Date(Date.now() + 120_000).toISOString()),
      );
    const { render } = wrapper();
    renderHook(() => useLiveMailboxState("mbox-inbox"), { wrapper: render });
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
    const first = FakeEventSource.instances[0]!;

    await waitFor(
      () => expect(FakeEventSource.instances).toHaveLength(2),
      { timeout: 1_000 },
    );
    expect(first.closed).toBe(true);
    expect(FakeEventSource.instances[1]!.url).toContain("stream_token=tok-new");
  });

  it("ignores token mints cancelled by a StrictMode-style cleanup", async () => {
    let resolveCancelled!: (value: ReturnType<typeof streamToken>) => void;
    const cancelledMint = new Promise<ReturnType<typeof streamToken>>(
      (resolve) => {
        resolveCancelled = resolve;
      },
    );
    callMock
      .mockReturnValueOnce(cancelledMint)
      .mockResolvedValueOnce(streamToken("tok-live"));
    const { render } = wrapper();
    const firstMount = renderHook(() => useLiveMailboxState("mbox-inbox"), {
      wrapper: render,
    });
    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));
    firstMount.unmount();
    resolveCancelled(streamToken("tok-cancelled"));
    await act(async () => {
      await cancelledMint;
    });
    expect(FakeEventSource.instances).toHaveLength(0);

    renderHook(() => useLiveMailboxState("mbox-inbox"), { wrapper: render });
    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
    expect(FakeEventSource.instances[0]!.url).toContain("stream_token=tok-live");
  });

  it("retries a transient token mint failure", async () => {
    vi.useFakeTimers();
    callMock
      .mockRejectedValueOnce(new Error("boom"))
      .mockResolvedValueOnce(streamToken("tok-retry"));
    const { render } = wrapper();
    renderHook(() => useLiveMailboxState("mbox-inbox"), { wrapper: render });
    await act(async () => {
      await Promise.resolve();
    });
    expect(callMock).toHaveBeenCalledTimes(1);
    expect(FakeEventSource.instances).toHaveLength(0);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });

    expect(callMock).toHaveBeenCalledTimes(2);
    expect(FakeEventSource.instances).toHaveLength(1);
    expect(FakeEventSource.instances[0]!.url).toContain(
      "stream_token=tok-retry",
    );
  });
});
