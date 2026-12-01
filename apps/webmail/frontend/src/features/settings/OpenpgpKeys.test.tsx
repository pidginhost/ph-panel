import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => {
  const wrapped = {
    keyID: "abcd1234",
    fingerprintHex: "a".repeat(40),
    pubkeyArmored: "PUBLIC",
    privateKeyCiphertextB64: "Y2lwaGVy",
    privateKeyNonceB64: "bm9uY2U=",
    kdfParams: {
      salt_b64url: "A".repeat(22),
      memory_kib: 65536,
      iterations: 3,
      parallelism: 1,
      version: 19,
    },
  };
  return {
    call: vi.fn(async (name: string, payload?: unknown) => {
      void payload;
      if (name === "Openpgp/key/list") {
        return { keys: [] };
      }
      return { ok: true };
    }),
    generateAndWrapKey: vi.fn(async () => wrapped),
    importAndWrapKey: vi.fn(async () => wrapped),
  };
});

vi.mock("@/lib/openpgpCrypto", () => ({
  generateAndWrapKey: mocks.generateAndWrapKey,
  importAndWrapKey: mocks.importAndWrapKey,
}));

vi.mock("@/lib/rpc", () => ({
  call: mocks.call,
  RpcError: class RpcError extends Error {
    detail: string;

    constructor(detail: string) {
      super(detail);
      this.detail = detail;
    }
  },
}));

import { OpenpgpKeys } from "./OpenpgpKeys";

beforeEach(() => {
  mocks.call.mockClear();
  mocks.generateAndWrapKey.mockClear();
  mocks.importAndWrapKey.mockClear();
});

function renderOpenpgpKeys() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <OpenpgpKeys />
    </QueryClientProvider>,
  );
  return client;
}

function passphraseInput(index: number): HTMLElement {
  const input = screen.getAllByPlaceholderText("Passphrase")[index];
  if (!input) {
    throw new Error(`missing passphrase input ${index}`);
  }
  return input;
}

describe("OpenpgpKeys", () => {
  it("uploads wrapped keys without retaining the passphrase in MutationCache", async () => {
    const user = userEvent.setup();
    const client = renderOpenpgpKeys();
    await screen.findByText("No keys yet.");

    await user.type(screen.getByPlaceholderText("email@example.org"), "u@test");
    await user.type(passphraseInput(0), "secret");
    await user.click(screen.getByRole("button", { name: "Generate" }));

    await waitFor(() => {
      expect(mocks.generateAndWrapKey).toHaveBeenCalledWith(
        expect.objectContaining({ passphrase: "secret" }),
      );
    });
    await waitFor(() => {
      expect(
        mocks.call.mock.calls.some(
          ([name, payload]) =>
            name === "Openpgp/key/upload" &&
            JSON.stringify(payload).includes("secret"),
        ),
      ).toBe(false);
      expect(
        mocks.call.mock.calls.some(([name]) => name === "Openpgp/key/upload"),
      ).toBe(true);
    });
    expect(client.getMutationCache().getAll()).toHaveLength(0);
    expect(passphraseInput(0)).toHaveValue("");
  });

  it("shows import failures without rendering a stack", async () => {
    mocks.importAndWrapKey.mockRejectedValueOnce(
      new Error("private key could not be decrypted\nat openpgp.js:1:2"),
    );
    const user = userEvent.setup();
    renderOpenpgpKeys();
    await screen.findByText("No keys yet.");

    await user.type(
      screen.getByPlaceholderText("-----BEGIN PGP PRIVATE KEY BLOCK-----"),
      "-----BEGIN PGP PRIVATE KEY BLOCK-----",
    );
    await user.type(passphraseInput(1), "secret");
    await user.click(screen.getByRole("button", { name: "Import" }));

    expect(
      await screen.findByText("private key could not be decrypted"),
    ).toBeInTheDocument();
    expect(screen.queryByText(/openpgp\.js/)).not.toBeInTheDocument();
  });
});
