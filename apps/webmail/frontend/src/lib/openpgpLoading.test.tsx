import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

// OpenPGP.js 6 throws during module initialization in browsers without
// SubtleCrypto. Ordinary mail must remain usable in those contexts.
vi.mock("openpgp", () => {
  throw new Error("The WebCrypto API is not available");
});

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

    render(<PgpBody text="An ordinary message" />);

    expect(screen.getByText("An ordinary message")).toBeInTheDocument();
  });
});
