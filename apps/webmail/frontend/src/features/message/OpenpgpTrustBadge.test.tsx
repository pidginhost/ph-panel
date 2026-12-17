import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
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
  return client;
}

describe("OpenpgpTrustBadge", () => {
  beforeEach(() => {
    mocks.call.mockClear();
  });

  it("matches a display-name From header against the trust ring", async () => {
    renderBadge("Alice Example <alice@example.com>");

    expect(await screen.findByText("PGP key on file")).toBeInTheDocument();
  });

  it("matches a bare From address against the trust ring", async () => {
    renderBadge("alice@example.com");

    expect(await screen.findByText("PGP key on file")).toBeInTheDocument();
  });

  // A spoofed From matches the ring as well as the real sender does, so
  // the badge must not read as proof that the message is authentic.
  it("does not present a trusted ring key as message authenticity", async () => {
    renderBadge("Alice Example <alice@example.com>");

    const badge = await screen.findByText("PGP key on file");
    expect(screen.queryByText(/trusted/i)).not.toBeInTheDocument();
    expect(badge.className).not.toMatch(/emerald|green/);
    expect(badge).toHaveAttribute(
      "title",
      expect.stringContaining("does not verify this message"),
    );
  });

  it("shows nothing when From names more than one address", async () => {
    const client = renderBadge("alice@example.com, Bob <bob@example.org>");

    await waitFor(() =>
      expect(client.getQueryState(["openpgp-ring", null])?.status).toBe(
        "success",
      ),
    );
    expect(screen.queryByText(/PGP/)).not.toBeInTheDocument();
  });
});
