// Read-receipts panel tests.
//
// The panel lists inbound MDNs the server matched to outgoing messages
// that requested a read receipt (Receipt/list). Read-only: it shows who
// reported, the disposition, when, and whether it matched a pending
// request.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { axe } from "vitest-axe";
import { type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: callMock,
  RpcError: class RpcError extends Error {},
}));

import { Receipts } from "./Receipts";

function providers(node: ReactNode) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return <QueryClientProvider client={qc}>{node}</QueryClientProvider>;
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe("Receipts", () => {
  it("lists matched receipts with reporter and status", async () => {
    callMock.mockResolvedValue({
      list: [
        {
          id: "11111111-1111-1111-1111-111111111111",
          originating_message_id: "<sent@example.test>",
          reporting_from: "alice@example.com",
          receipt_status: "displayed",
          matched: true,
          received_at: "2026-05-31T10:00:00Z",
        },
      ],
    });
    render(providers(<Receipts />));

    expect(await screen.findByText("alice@example.com")).toBeInTheDocument();
    expect(screen.getByText(/displayed/i)).toBeInTheDocument();
  });

  it("shows an empty state when there are no receipts", async () => {
    callMock.mockResolvedValue({ list: [] });
    render(providers(<Receipts />));

    expect(await screen.findByText(/no read receipts/i)).toBeInTheDocument();
  });

  it("has no detectable accessibility violations", async () => {
    callMock.mockResolvedValue({
      list: [
        {
          id: "11111111-1111-1111-1111-111111111111",
          originating_message_id: "<sent@example.test>",
          reporting_from: "alice@example.com",
          receipt_status: "displayed",
          matched: true,
          received_at: "2026-05-31T10:00:00Z",
        },
      ],
    });
    const { container } = render(providers(<Receipts />));
    await screen.findByText("alice@example.com");
    expect(await axe(container)).toHaveNoViolations();
  });

  it("shows an error state when the call fails", async () => {
    callMock.mockRejectedValue(new Error("boom"));
    render(providers(<Receipts />));

    expect(await screen.findByRole("alert")).toBeInTheDocument();
  });
});
