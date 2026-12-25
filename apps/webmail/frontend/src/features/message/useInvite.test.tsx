import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { CalendarInviteOut } from "@/lib/types";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
}));

import { inviteQueryKey, useRsvp } from "./useInvite";

function wrapper(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return createElement(QueryClientProvider, { client }, children);
  };
}

beforeEach(() => {
  callMock.mockReset();
});

describe("useRsvp", () => {
  it("updates the cached invite status without refetching the immutable message", async () => {
    const emailId = "m:mbox-inbox:42:7";
    const client = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });
    client.setQueryData<CalendarInviteOut>(inviteQueryKey(emailId), {
      found: true,
      uid: "evt-9@x",
      summary: "Standup",
      all_day: false,
      attendees: [{ email: "bob@example.net", part_stat: "NEEDS-ACTION" }],
      your_part_stat: "NEEDS-ACTION",
    });
    callMock.mockResolvedValue({ ok: true, part_stat: "accepted" });

    const { result } = renderHook(() => useRsvp(emailId), {
      wrapper: wrapper(client),
    });
    await act(async () => {
      await result.current.mutateAsync("accepted");
    });

    expect(callMock).toHaveBeenCalledWith("Calendar/rsvp", {
      email_id: emailId,
      part_stat: "accepted",
    });
    expect(
      client.getQueryData<CalendarInviteOut>(inviteQueryKey(emailId))
        ?.your_part_stat,
    ).toBe("ACCEPTED");
  });

  it("refetches the calendar grid after an answer", async () => {
    const client = new QueryClient();
    const events = ["calendar", "events", "cal-1", "from", "to"];
    client.setQueryData(events, []);
    callMock.mockResolvedValue({ ok: true, part_stat: "declined" });
    const { result } = renderHook(() => useRsvp("m:mbox-inbox:42:7"), {
      wrapper: wrapper(client),
    });
    await act(async () => {
      await result.current.mutateAsync("declined");
    });
    expect(client.getQueryState(events)?.isInvalidated).toBe(true);
  });
});
