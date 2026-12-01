import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  call: vi.fn(async () => ({
    entries: [
      {
        id: "ring-1",
        recipient_email: "alice@example.com",
        fingerprint_hex: "a".repeat(40),
        key_id: "abcd1234",
        pubkey_armored: "PUB",
        trust_state: "trusted",
        created_at: "2026-05-28T00:00:00Z",
      },
    ],
  })),
}));

vi.mock("@/lib/rpc", () => ({
  call: mocks.call,
}));

import { OpenpgpTrustBadge } from "./OpenpgpTrustBadge";

function renderBadge(senderEmail: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <OpenpgpTrustBadge senderEmail={senderEmail} />
    </QueryClientProvider>,
  );
}

describe("OpenpgpTrustBadge", () => {
  beforeEach(() => {
    mocks.call.mockClear();
  });

  it("matches a display-name From header against the trust ring", async () => {
    renderBadge("Alice Example <alice@example.com>");

    expect(await screen.findByText("PGP trusted")).toBeInTheDocument();
  });

  it("matches a bare From address against the trust ring", async () => {
    renderBadge("alice@example.com");

    expect(await screen.findByText("PGP trusted")).toBeInTheDocument();
  });
});
