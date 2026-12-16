import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

// OpenPGP.js 6 throws during module initialization in browsers without
// SubtleCrypto. Ordinary mail must remain usable in those contexts.
vi.mock("openpgp", () => {
  throw new Error("The WebCrypto API is not available");
});

vi.mock("@/lib/rpc", () => ({
  call: vi.fn(async () => ({ entries: [] })),
}));

describe("unavailable browser crypto", () => {
  it("loads the compose and key-management helpers before crypto is requested", async () => {
    const helpers = await import("./openpgpCrypto");

    expect(helpers.generateAndWrapKey).toBeTypeOf("function");
    expect(helpers.importAndWrapKey).toBeTypeOf("function");
    expect(helpers.signCleartext).toBeTypeOf("function");
    expect(helpers.encryptArmored).toBeTypeOf("function");
    await expect(helpers.signCleartext("body", "unused")).rejects.toMatchObject({
      cause: { message: "The WebCrypto API is not available" },
    });
  });

  it("renders ordinary mail without initializing OpenPGP", async () => {
    const { PgpBody } = await import("@/features/message/PgpBody");

    render(<PgpBody text="An ordinary message" senderEmail="" />);

    expect(screen.getByText("An ordinary message")).toBeInTheDocument();
  });

  it("shows a signed message with a warning when its signature cannot be checked", async () => {
    const { PgpBody } = await import("@/features/message/PgpBody");

    render(
      <QueryClientProvider
        client={
          new QueryClient({ defaultOptions: { queries: { retry: false } } })
        }
      >
        <PgpBody
          text={
            "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\n" +
            "signed body\n-----BEGIN PGP SIGNATURE-----\nabc"
          }
          senderEmail="alice@example.com"
        />
      </QueryClientProvider>,
    );

    expect(
      await screen.findByText("PGP signature could not be verified"),
    ).toHaveClass("wm-pgp-status--invalid");
    expect(screen.getByText("signed body")).toBeInTheDocument();
  });
});
