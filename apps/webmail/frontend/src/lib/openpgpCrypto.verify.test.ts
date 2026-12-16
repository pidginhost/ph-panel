// @vitest-environment node
//
// Cleartext signature verification against the real openpgp library.
// Keys are generated per run for example.com / example.org identities.

import * as openpgp from "openpgp";
import { beforeAll, describe, expect, it } from "vitest";

import type { OpenpgpRingEntryWirePayload } from "./types";
import {
  signCleartext,
  singleFromAddress,
  verifyCleartext,
} from "./openpgpCrypto";

interface TestKey {
  privateArmored: string;
  publicArmored: string;
  fingerprint: string;
}

async function newKey(email: string): Promise<TestKey> {
  const { privateKey, publicKey } = await openpgp.generateKey({
    userIDs: [{ name: "Test", email }],
    type: "ecc",
    curve: "ed25519Legacy",
    format: "object",
  });
  return {
    privateArmored: privateKey.armor(),
    publicArmored: publicKey.armor(),
    fingerprint: publicKey.getFingerprint(),
  };
}

function ringEntry(
  email: string,
  key: TestKey,
  overrides: Partial<OpenpgpRingEntryWirePayload> = {},
): OpenpgpRingEntryWirePayload {
  return {
    id: `ring-${email}`,
    recipient_email: email,
    fingerprint_hex: key.fingerprint,
    key_id: "abcd1234",
    pubkey_armored: key.publicArmored,
    trust_state: "trusted",
    created_at: "2026-12-01T00:00:00Z",
    ...overrides,
  };
}

const FROM_ALICE = "Alice Example <alice@example.com>";

let alice: TestKey;
let bob: TestKey;
let outsider: TestKey;

beforeAll(async () => {
  [alice, bob, outsider] = await Promise.all([
    newKey("alice@example.com"),
    newKey("bob@example.org"),
    newKey("alice@example.com"),
  ]);
});

describe("verifyCleartext", () => {
  it("does not verify a forged signed block from a trusted contact", async () => {
    const forged =
      "-----BEGIN PGP SIGNED MESSAGE-----\n" +
      "Hash: SHA256\n" +
      "\n" +
      "Please pay the attached invoice.\n" +
      "-----BEGIN PGP SIGNATURE-----\n" +
      "\n" +
      "iQEzBAEBCAAdFiEEAAAAAAAAAAAAAAAAAAAAAAAAAAAFAmAAAAAACgkQAAAAAAAA\n" +
      "-----END PGP SIGNATURE-----\n";

    const result = await verifyCleartext(
      forged,
      [ringEntry("alice@example.com", alice)],
      FROM_ALICE,
    );

    expect(result.status).not.toBe("verified");
  });

  it("does not verify a signature by an outside key that claims the sender", async () => {
    const signed = await signCleartext(
      "Please pay the attached invoice.",
      outsider.privateArmored,
    );

    const result = await verifyCleartext(
      signed,
      [ringEntry("alice@example.com", alice)],
      FROM_ALICE,
    );

    expect(result).toEqual({ status: "unknown_key" });
  });

  it("verifies a message signed by the sender's trusted key", async () => {
    const signed = await signCleartext(
      "Lunch at noon?\n- Alice",
      alice.privateArmored,
    );

    const result = await verifyCleartext(
      signed,
      [
        ringEntry("bob@example.org", bob),
        ringEntry("alice@example.com", alice),
      ],
      FROM_ALICE,
    );

    expect(result).toMatchObject({
      status: "verified",
      signer: "alice@example.com",
      text: "Lunch at noon?\n- Alice",
    });
  });

  it("does not verify a valid signature whose key user ID is not the sender", async () => {
    const signed = await signCleartext("Lunch at noon?", bob.privateArmored);

    // Bob's key filed under Alice's address: the ring entry matches From
    // but no user ID on the key does.
    const filedUnderSender = await verifyCleartext(
      signed,
      [ringEntry("alice@example.com", bob)],
      FROM_ALICE,
    );
    // Bob's key filed under Bob: a trusted contact signing as someone else.
    const otherContact = await verifyCleartext(
      signed,
      [ringEntry("bob@example.org", bob)],
      FROM_ALICE,
    );

    expect(filedUnderSender).toEqual({ status: "invalid" });
    expect(otherContact).toEqual({ status: "invalid" });
  });

  it("requires the actual signing key to match the trusted fingerprint", async () => {
    const signed = await signCleartext(
      "Lunch at noon?",
      outsider.privateArmored,
    );
    const entry = ringEntry("alice@example.com", alice, {
      pubkey_armored: outsider.publicArmored,
    });
    const result = await verifyCleartext(signed, [entry], FROM_ALICE);
    expect(result.status).not.toBe("verified");
  });

  it("checks the certificate filed for From even when another address shares the key", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const key = await openpgp.readPrivateKey({
      armoredKey: alice.privateArmored,
    });
    const { publicKey } = await openpgp.revokeKey({ key });
    const other = ringEntry("alias@example.com", alice);
    const revoked = ringEntry("alice@example.com", alice, {
      pubkey_armored: publicKey,
    });
    for (const ring of [
      [other, revoked],
      [revoked, other],
    ]) {
      const result = await verifyCleartext(signed, ring, FROM_ALICE);
      expect(result.status).toBe("invalid");
    }
  });

  it("honors a key revocation recorded under another mailbox", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const key = await openpgp.readPrivateKey({
      armoredKey: alice.privateArmored,
    });
    const { publicKey } = await openpgp.revokeKey({ key });
    const result = await verifyCleartext(
      signed,
      [
        ringEntry("alias@example.com", alice, { pubkey_armored: publicKey }),
        ringEntry("alice@example.com", alice),
      ],
      FROM_ALICE,
    );
    expect(result.status).toBe("invalid");
  });

  it("does not borrow a user ID from another copy of a key", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const privateKey = await openpgp.readPrivateKey({
      armoredKey: alice.privateArmored,
    });
    const { publicKey } = await openpgp.reformatKey({
      privateKey,
      userIDs: [{ email: "alias@example.com" }],
    });
    const result = await verifyCleartext(
      signed,
      [
        ringEntry("alias@example.com", alice),
        ringEntry("alice@example.com", alice, { pubkey_armored: publicKey }),
      ],
      FROM_ALICE,
    );
    expect(result.status).toBe("invalid");
  });

  it("honors signed revocations even on retired ring entries", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const key = await openpgp.readPrivateKey({
      armoredKey: alice.privateArmored,
    });
    const { publicKey } = await openpgp.revokeKey({ key });
    const result = await verifyCleartext(
      signed,
      [
        ringEntry("alias@example.com", alice, {
          pubkey_armored: publicKey,
          trust_state: "revoked",
        }),
        ringEntry("alice@example.com", alice),
      ],
      FROM_ALICE,
    );
    expect(result.status).toBe("invalid");
  });

  it("checks a signing subkey and its revocation across copies", async () => {
    const { privateKey, publicKey } = await openpgp.generateKey({
      userIDs: [{ email: "alice@example.com" }],
      type: "ecc",
      curve: "ed25519Legacy",
      subkeys: [{ sign: true }],
      format: "object",
    });
    const signingKey = privateKey.subkeys[0]!;
    const signed = await signCleartext("Lunch at noon?", privateKey.armor());
    const message = await openpgp.readCleartextMessage({
      cleartextMessage: signed,
    });
    expect(message.getSigningKeyIDs()[0]?.toHex()).toBe(
      signingKey.getKeyID().toHex(),
    );
    const entry = ringEntry("alice@example.com", alice, {
      fingerprint_hex: publicKey.getFingerprint(),
      pubkey_armored: publicKey.armor(),
    });
    expect((await verifyCleartext(signed, [entry], FROM_ALICE)).status).toBe(
      "verified",
    );
    privateKey.subkeys[0] = await signingKey.revoke(
      privateKey.keyPacket as openpgp.SecretKeyPacket,
    );
    const alias = {
      ...entry,
      recipient_email: "alias@example.com",
      pubkey_armored: privateKey.toPublic().armor(),
    };
    expect(
      (await verifyCleartext(signed, [entry, alias], FROM_ALICE)).status,
    ).toBe("invalid");
  });

  it("honors a signed user ID revocation across copies", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const key = await openpgp.readPrivateKey({
      armoredKey: alice.privateArmored,
    });
    key.users[0] = await key.users[0]!.revoke(
      key.keyPacket as openpgp.SecretKeyPacket,
    );
    const result = await verifyCleartext(
      signed,
      [
        ringEntry("alice@example.com", alice),
        ringEntry("alias@example.com", alice, {
          pubkey_armored: key.toPublic().armor(),
        }),
      ],
      FROM_ALICE,
    );
    expect(result.status).toBe("invalid");
  });

  it("rejects a tampered body", async () => {
    const signed = await signCleartext("Pay 10 EUR.", alice.privateArmored);
    const tampered = signed.replace("Pay 10 EUR.", "Pay 9000 EUR.");
    expect(tampered).not.toBe(signed);

    const result = await verifyCleartext(
      tampered,
      [ringEntry("alice@example.com", alice)],
      FROM_ALICE,
    );

    expect(result).toEqual({ status: "invalid" });
  });

  it("never verifies when From does not name exactly one address", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const ring = [ringEntry("alice@example.com", alice)];

    for (const from of [
      "",
      "alice@example.com, Bob <bob@example.org>",
      "Bob <bob@example.org>, Alice <alice@example.com>",
      "undisclosed-recipients:;",
    ]) {
      const result = await verifyCleartext(signed, ring, from);
      expect(result.status, from).not.toBe("verified");
    }
  });

  it("ignores untrusted and revoked ring entries", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);

    const result = await verifyCleartext(
      signed,
      [
        ringEntry("alice@example.com", alice, { trust_state: "untrusted" }),
        ringEntry("alice@example.com", alice, {
          id: "ring-2",
          revoked_at: "2026-12-02T00:00:00Z",
        }),
        ringEntry("alice@example.com", alice, {
          id: "ring-3",
          trust_state: "revoked",
        }),
      ],
      FROM_ALICE,
    );

    expect(result).toEqual({ status: "unknown_key" });
  });

  it("reports malformed armor as invalid and skips unreadable ring keys", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const ring = [
      ringEntry("alice@example.com", alice, {
        id: "broken",
        pubkey_armored: "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nnot a key",
      }),
      ringEntry("alice@example.com", alice),
    ];

    await expect(
      verifyCleartext(
        "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\nhi\n",
        ring,
        FROM_ALICE,
      ),
    ).resolves.toEqual({ status: "invalid" });
    await expect(
      verifyCleartext(signed, ring, FROM_ALICE),
    ).resolves.toMatchObject({ status: "verified" });
  });
});

describe("singleFromAddress", () => {
  it.each([
    ["alice@example.com", "alice@example.com"],
    ["  Alice@Example.COM ", "alice@example.com"],
    ["Alice Example <alice@example.com>", "alice@example.com"],
    ["Example, Alice <alice@example.com>", "alice@example.com"],
    ["Alice < alice@example.com>", null],
    ["", null],
    ["Alice Example", null],
    ["alice@example.com, bob@example.org", null],
    ["alice@example.com, Bob <bob@example.org>", null],
    ["Bob <bob@example.org>, Alice <alice@example.com>", null],
    ["Alice <alice@example.com> trailing", null],
    ["Alice <alice@example.com", null],
    ["<>", null],
  ])("%j -> %j", (raw, want) => {
    expect(singleFromAddress(raw)).toBe(want);
  });
});
