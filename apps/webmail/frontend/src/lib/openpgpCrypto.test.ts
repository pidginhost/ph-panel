import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => {
  const privateKey = { isDecrypted: vi.fn(() => true) };
  const message = { kind: "message" };
  const cleartext = { kind: "cleartext" };
  return {
    privateKey,
    message,
    cleartext,
    decryptKey: vi.fn(),
    readPrivateKey: vi.fn(async () => privateKey),
    createCleartextMessage: vi.fn(async () => cleartext),
    createMessage: vi.fn(async () => message),
    readKeys: vi.fn(async ({ armoredKeys }: { armoredKeys: string }) => [
      { armoredKey: armoredKeys },
    ]),
    sign: vi.fn(async () => "SIGNED"),
    encrypt: vi.fn(async () => "ENCRYPTED"),
  };
});

vi.mock("hash-wasm", () => ({ argon2id: vi.fn() }));

vi.mock("openpgp", () => ({
  decryptKey: mocks.decryptKey,
  readPrivateKey: mocks.readPrivateKey,
  createCleartextMessage: mocks.createCleartextMessage,
  createMessage: mocks.createMessage,
  readKeys: mocks.readKeys,
  sign: mocks.sign,
  encrypt: mocks.encrypt,
}));

import { encryptArmored, signCleartext } from "./openpgpCrypto";

describe("openpgpCrypto", () => {
  beforeEach(() => {
    mocks.privateKey.isDecrypted.mockReturnValue(true);
    mocks.decryptKey.mockClear();
    mocks.readPrivateKey.mockClear();
    mocks.createCleartextMessage.mockClear();
    mocks.createMessage.mockClear();
    mocks.readKeys.mockClear();
    mocks.sign.mockClear();
    mocks.encrypt.mockClear();
  });

  it("signs with the unwrapped private key without decrypting it again", async () => {
    await expect(signCleartext("body", "UNLOCKED")).resolves.toBe("SIGNED");

    expect(mocks.readPrivateKey).toHaveBeenCalledWith({
      armoredKey: "UNLOCKED",
    });
    expect(mocks.decryptKey).not.toHaveBeenCalled();
    expect(mocks.sign).toHaveBeenCalledWith(
      expect.objectContaining({
        message: mocks.cleartext,
        signingKeys: mocks.privateKey,
        format: "armored",
      }),
    );
  });

  it("encrypts and signs in one OpenPGP message when a signing key is supplied", async () => {
    await expect(
      encryptArmored("body", ["PUB1", "PUB2"], "UNLOCKED"),
    ).resolves.toBe("ENCRYPTED");

    expect(mocks.decryptKey).not.toHaveBeenCalled();
    expect(mocks.readKeys).toHaveBeenCalledTimes(2);
    expect(mocks.encrypt).toHaveBeenCalledWith(
      expect.objectContaining({
        message: mocks.message,
        encryptionKeys: [{ armoredKey: "PUB1" }, { armoredKey: "PUB2" }],
        signingKeys: mocks.privateKey,
        format: "armored",
      }),
    );
  });

  it("rejects a private-key bundle that is still locked", async () => {
    mocks.privateKey.isDecrypted.mockReturnValueOnce(false);

    await expect(signCleartext("body", "LOCKED")).rejects.toThrow(
      "private key bundle is locked",
    );
    expect(mocks.decryptKey).not.toHaveBeenCalled();
  });
});
