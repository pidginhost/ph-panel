import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.fn();

vi.mock("@/lib/rpc", () => ({
  call: (method: string, args?: Record<string, unknown>) =>
    callMock(method, args),
}));

import { SmimeBadge } from "./SmimeBadge";
import type { SignatureRecordWire } from "@/lib/types";

function renderBadge() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <SmimeBadge mailbox="mbox-inbox" uidvalidity={42} uid={10} />
    </QueryClientProvider>,
  );
}

function signature(status: string): SignatureRecordWire {
  return {
    id: "11111111-1111-4111-8111-111111111111",
    mailbox: "mbox-inbox",
    uidvalidity: 42,
    uid: 10,
    signature_sha256_hex:
      "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f",
    status,
    reason_code: "ok",
    verified_at: "2026-05-28T12:00:00Z",
  };
}

describe("SmimeBadge", () => {
  beforeEach(() => {
    callMock.mockReset();
  });

  it("hides when Signature/get has no row", async () => {
    callMock.mockResolvedValue({ found: false });

    renderBadge();

    await waitFor(() => expect(callMock).toHaveBeenCalled());
    expect(screen.queryByText("Signed")).not.toBeInTheDocument();
    expect(screen.queryByText("Unsigned")).not.toBeInTheDocument();
  });

  it("renders unsupported records instead of treating them as absent", async () => {
    callMock.mockResolvedValue({
      found: true,
      record: signature("unsupported"),
    });

    renderBadge();

    expect(await screen.findByText("Unsigned")).toBeVisible();
  });
});
