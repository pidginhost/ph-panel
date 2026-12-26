// Tests for the calendar invitation card + RSVP flow.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
  RpcError: class RpcError extends Error {},
}));

import { InviteCard } from "./InviteCard";

const FOUND_INVITE = {
  found: true,
  uid: "evt-9@x",
  summary: "Standup",
  location: "Room 5",
  organizer: "alice@example.org",
  organizer_name: "Alice",
  start: "2026-06-12T09:00:00Z",
  end: "2026-06-12T09:15:00Z",
  all_day: false,
  attendees: [{ email: "bob@example.net", part_stat: "NEEDS-ACTION" }],
  your_part_stat: "NEEDS-ACTION",
};

function renderCard(emailId = "m:mbox-inbox:42:7") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  function Wrapper({ children }: { children: ReactNode }) {
    return createElement(QueryClientProvider, { client }, children);
  }
  return render(<InviteCard emailId={emailId} />, { wrapper: Wrapper });
}

beforeEach(() => {
  callMock.mockReset();
});

describe("InviteCard", () => {
  it("renders nothing for a non-invite message", async () => {
    callMock.mockResolvedValue({ found: false, attendees: [] });
    const { container } = renderCard();
    await waitFor(() => expect(callMock).toHaveBeenCalled());
    expect(container).toBeEmptyDOMElement();
  });

  it("shows the invite details and accepts", async () => {
    callMock.mockImplementation((method: string) => {
      if (method === "Calendar/invite") return Promise.resolve(FOUND_INVITE);
      return Promise.resolve({ ok: true, part_stat: "accepted" });
    });
    renderCard();

    expect(await screen.findByText("Standup")).toBeInTheDocument();
    expect(screen.getByText(/Alice/)).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Accept" }));

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith("Calendar/rsvp", {
        email_id: "m:mbox-inbox:42:7",
        part_stat: "accepted",
      }),
    );
    expect(await screen.findByText(/You accepted/i)).toBeInTheDocument();
  });

  it("says when the invitation could not change the calendar", async () => {
    callMock.mockImplementation((method: string) =>
      Promise.resolve(
        method === "Calendar/invite"
          ? FOUND_INVITE
          : { ok: true, part_stat: "accepted", calendar_unchanged: true },
      ),
    );
    renderCard();
    await userEvent.click(await screen.findByRole("button", { name: "Accept" }));
    expect(await screen.findByRole("status")).toHaveTextContent(/calendar was not changed/i);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("surfaces an error when the RSVP fails", async () => {
    callMock.mockImplementation((method: string) => {
      if (method === "Calendar/invite") return Promise.resolve(FOUND_INVITE);
      return Promise.reject(new Error("smtp down"));
    });
    renderCard();
    await userEvent.click(await screen.findByRole("button", { name: "Decline" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/could not send/i);
  });
});
