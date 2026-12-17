import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => {
  const privateKey = { isDecrypted: vi.fn(() => true) };
  const message = { kind: "message" };
  return {
    privateKey,
    message,
    call: vi.fn(async (method: string) => {
      if (method === "Openpgp/key/list") {
        return {
          keys: [
            {
              id: "key-1",
              private_key_ciphertext: "cipher",
              private_key_nonce: "nonce",
              kdf_params: {
                salt_b64url: "salt",
                memory_kib: 65536,
                iterations: 3,
                parallelism: 1,
                version: 19,
              },
            },
          ],
        };
      }
      return {};
    }),
    unwrapBundle: vi.fn(async () => "UNLOCKED"),
    verifyCleartext: vi.fn(async () => ({ status: "invalid" })),
    readPrivateKey: vi.fn(async () => privateKey),
    decryptKey: vi.fn(),
    readMessage: vi.fn(async () => message),
    decrypt: vi.fn(async () => ({ data: "decrypted body" })),
  };
});

vi.mock("openpgp", () => ({
  readPrivateKey: mocks.readPrivateKey,
  decryptKey: mocks.decryptKey,
  readMessage: mocks.readMessage,
  decrypt: mocks.decrypt,
}));

vi.mock("@/lib/openpgpCrypto", () => ({
  unwrapBundle: mocks.unwrapBundle,
  verifyCleartext: mocks.verifyCleartext,
}));

vi.mock("@/lib/rpc", () => ({
  call: mocks.call,
}));

import { PgpBody } from "./PgpBody";

describe("PgpBody", () => {
  beforeEach(() => {
    mocks.privateKey.isDecrypted.mockReturnValue(true);
    mocks.call.mockClear();
    mocks.unwrapBundle.mockClear();
    mocks.verifyCleartext.mockClear();
    mocks.readPrivateKey.mockClear();
    mocks.decryptKey.mockClear();
    mocks.readMessage.mockClear();
    mocks.decrypt.mockClear();
  });

  it("decrypts with the unwrapped private key without decrypting it again", async () => {
    const user = userEvent.setup();
    render(<PgpBody text="-----BEGIN PGP MESSAGE-----\nabc" senderEmail="" />);

    await user.type(screen.getByPlaceholderText("Passphrase"), "secret");
    await user.click(screen.getByRole("button", { name: "Decrypt" }));

    expect(await screen.findByText("PGP decrypted")).toHaveClass(
      "wm-pgp-status--decrypted",
    );
    expect(screen.getByText("decrypted body")).toBeInTheDocument();
    expect(mocks.unwrapBundle).toHaveBeenCalledWith(
      "cipher",
      "nonce",
      expect.any(Object),
      "secret",
    );
    expect(mocks.decryptKey).not.toHaveBeenCalled();
    expect(mocks.decrypt).toHaveBeenCalledWith(
      expect.objectContaining({
        message: mocks.message,
        decryptionKeys: mocks.privateKey,
        format: "utf8",
      }),
    );
  });

  it("extracts cleartext-signed bodies with CRLF armor headers", async () => {
    const armored =
      "-----BEGIN PGP SIGNED MESSAGE-----\r\n" +
      "Hash: SHA256\r\n" +
      "\r\n" +
      "signed body\r\n" +
      "-----BEGIN PGP SIGNATURE-----\r\nabc";
    render(
      <QueryClientProvider
        client={
          new QueryClient({ defaultOptions: { queries: { retry: false } } })
        }
      >
        <PgpBody text={armored} senderEmail="alice@example.com" />
      </QueryClientProvider>,
    );

    expect(
      await screen.findByText("PGP signature could not be verified"),
    ).toHaveClass("wm-pgp-status--invalid");
    expect(screen.getByText("signed body")).toBeInTheDocument();
    expect(screen.queryByText(/PGP SIGNATURE/)).not.toBeInTheDocument();
    expect(mocks.verifyCleartext).toHaveBeenCalledWith(
      armored,
      [],
      "alice@example.com",
    );
    // Verification uses the trust ring only, never the private keys.
    expect(mocks.call).toHaveBeenCalledWith("Openpgp/ring/list");
    expect(mocks.call).not.toHaveBeenCalledWith("Openpgp/key/list");
  });

  it("keeps the encrypted prompt legible on the forced light mail surface", () => {
    render(
      <div className="dark">
        <div className="wm-text-body">
          <PgpBody text="-----BEGIN PGP MESSAGE-----\nabc" senderEmail="" />
        </div>
      </div>,
    );

    expect(screen.getByText("PGP encrypted")).toHaveClass(
      "wm-pgp-status--encrypted",
    );
    expect(
      screen.getByText(/Enter your private-key passphrase/),
    ).toHaveClass("wm-pgp-help");
    expect(screen.getByPlaceholderText("Passphrase")).toHaveClass(
      "wm-pgp-passphrase",
    );
  });
});
