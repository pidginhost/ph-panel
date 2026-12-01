import { render, screen, waitFor } from "@testing-library/react";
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
    mocks.readPrivateKey.mockClear();
    mocks.decryptKey.mockClear();
    mocks.readMessage.mockClear();
    mocks.decrypt.mockClear();
  });

  it("decrypts with the unwrapped private key without decrypting it again", async () => {
    const user = userEvent.setup();
    render(<PgpBody text="-----BEGIN PGP MESSAGE-----\nabc" />);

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
    render(
      <PgpBody
        text={
          "-----BEGIN PGP SIGNED MESSAGE-----\r\n" +
          "Hash: SHA256\r\n" +
          "\r\n" +
          "signed body\r\n" +
          "-----BEGIN PGP SIGNATURE-----\r\nabc"
        }
      />,
    );

    expect(screen.getByText("PGP signed (cleartext)")).toHaveClass(
      "wm-pgp-status--signed",
    );
    expect(screen.getByText("signed body")).toBeInTheDocument();
    expect(screen.queryByText(/PGP SIGNATURE/)).not.toBeInTheDocument();
    await waitFor(() => expect(mocks.call).not.toHaveBeenCalled());
  });

  it("keeps the encrypted prompt legible on the forced light mail surface", () => {
    render(
      <div className="dark">
        <div className="wm-text-body">
          <PgpBody text="-----BEGIN PGP MESSAGE-----\nabc" />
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
