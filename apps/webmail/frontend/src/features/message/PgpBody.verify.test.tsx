// Cleartext-signed bodies run through the real openpgp verifier; only the
// trust-ring RPC is stubbed. Keys are generated per run for example.com /
// example.org identities.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

import { signCleartext } from "@/lib/openpgpCrypto";
import { useAuth } from "@/features/auth/authStore";
import type { OpenpgpRingEntryWirePayload } from "@/lib/types";

const mocks = vi.hoisted(() => ({
  ring: [] as OpenpgpRingEntryWirePayload[],
  call: vi.fn(),
}));

vi.mock("@/lib/rpc", () => ({
  call: mocks.call,
}));

import { PgpBody } from "./PgpBody";

// The jsdom environment swaps in jsdom's Uint8Array and ArrayBuffer, but
// TextEncoder and WebCrypto still return Node's, so openpgp's type checks
// fail. Restore Node's constructors; every openpgp import here is lazy
// (openpgpCrypto and PgpBody load it on first use), so it sees them.
const NodeUint8Array = Object.getPrototypeOf(Buffer.prototype)
  .constructor as Uint8ArrayConstructor;
vi.stubGlobal("Uint8Array", NodeUint8Array);
vi.stubGlobal("ArrayBuffer", new NodeUint8Array(0).buffer.constructor);

interface TestKey {
  privateArmored: string;
  publicArmored: string;
  fingerprint: string;
}

async function newKey(email: string): Promise<TestKey> {
  const openpgp = await import("openpgp");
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

function trusted(email: string, key: TestKey): OpenpgpRingEntryWirePayload {
  return {
    id: `ring-${email}`,
    recipient_email: email,
    fingerprint_hex: key.fingerprint,
    key_id: "abcd1234",
    pubkey_armored: key.publicArmored,
    trust_state: "trusted",
    created_at: "2026-12-01T00:00:00Z",
  };
}

function renderBody(text: string, senderEmail: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <PgpBody text={text} senderEmail={senderEmail} />
    </QueryClientProvider>,
  );
  return client;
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

describe("PgpBody cleartext signature verification", () => {
  beforeEach(() => {
    mocks.ring = [trusted("alice@example.com", alice)];
    mocks.call.mockReset();
    mocks.call.mockImplementation(async (method: string) =>
      method === "Openpgp/ring/list" ? { entries: mocks.ring } : {},
    );
  });

  it("does not mark a forged signed block from a trusted contact as verified", async () => {
    const forged =
      "-----BEGIN PGP SIGNED MESSAGE-----\n" +
      "Hash: SHA256\n" +
      "\n" +
      "Please pay the attached invoice.\n" +
      "-----BEGIN PGP SIGNATURE-----\n" +
      "\n" +
      "iQEzBAEBCAAdFiEEAAAAAAAAAAAAAAAAAAAAAAAAAAAFAmAAAAAACgkQAAAAAAAA\n" +
      "-----END PGP SIGNATURE-----\n";

    renderBody(forged, FROM_ALICE);

    const status = await screen.findByText(
      "PGP signature could not be verified",
    );
    expect(status).toHaveClass("wm-pgp-status--invalid");
    expect(
      screen.getByText("Please pay the attached invoice."),
    ).toBeInTheDocument();
    expect(screen.queryByText(/signature verified/)).not.toBeInTheDocument();
    expect(mocks.call).not.toHaveBeenCalledWith("Openpgp/key/list");
  });

  it("does not trust a key carried by an outside sender who claims a trusted address", async () => {
    const signed = await signCleartext(
      "Please pay the attached invoice.",
      outsider.privateArmored,
    );

    renderBody(signed + "\n" + outsider.publicArmored, FROM_ALICE);

    const status = await screen.findByText(
      "PGP signature unverified: key not in your trusted keyring",
    );
    expect(status).toHaveClass("wm-pgp-status--unknown");
    expect(screen.queryByText(/signature verified/)).not.toBeInTheDocument();
  });

  it("shows the verified signer and signed text for a good signature", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);

    renderBody(signed, FROM_ALICE);

    const status = await screen.findByText(
      "PGP signature verified: alice@example.com",
    );
    expect(status).toHaveClass("wm-pgp-status--verified");
    expect(screen.getByText("Lunch at noon?")).toBeInTheDocument();
    expect(screen.queryByText(/PGP SIGNATURE/)).not.toBeInTheDocument();
  });

  it("shows only the signed text when unsigned text is wrapped around a genuine block", async () => {
    const signed = await signCleartext("Yes.", alice.privateArmored);

    renderBody(
      "Alice approved the wire transfer below.\n\n" +
        signed +
        "\nSend it today.\n",
      FROM_ALICE,
    );

    expect(
      await screen.findByText("PGP signature verified: alice@example.com"),
    ).toHaveClass("wm-pgp-status--verified");
    expect(screen.getByText("Yes.")).toBeInTheDocument();
    expect(
      screen.queryByText(/wire transfer|Send it today/),
    ).not.toBeInTheDocument();
  });

  it("uses the saved key when a different public key precedes the signed text", async () => {
    const signed = await signCleartext("Yes.", alice.privateArmored);
    renderBody(outsider.publicArmored + "\n" + signed, FROM_ALICE);
    expect(
      await screen.findByText("PGP signature verified: alice@example.com"),
    ).toHaveAttribute("title", `fp ${alice.fingerprint}`);
    expect(screen.getByText("Yes.")).toBeInTheDocument();
    expect(screen.queryByText(/PUBLIC KEY/)).not.toBeInTheDocument();
  });

  it("warns when a trusted contact's key signs for another sender", async () => {
    mocks.ring = [trusted("bob@example.org", bob)];
    const signed = await signCleartext("Lunch at noon?", bob.privateArmored);

    renderBody(signed, FROM_ALICE);

    expect(
      await screen.findByText("PGP signature could not be verified"),
    ).toHaveClass("wm-pgp-status--invalid");
    expect(screen.queryByText(/signature verified/)).not.toBeInTheDocument();
  });

  it("warns and shows the altered text when the signed body was tampered with", async () => {
    const signed = await signCleartext("Pay 10 EUR.", alice.privateArmored);
    const tampered = signed.replace("Pay 10 EUR.", "Pay 9000 EUR.");

    renderBody(tampered, FROM_ALICE);

    expect(
      await screen.findByText("PGP signature could not be verified"),
    ).toHaveClass("wm-pgp-status--invalid");
    expect(screen.getByText("Pay 9000 EUR.")).toBeInTheDocument();
    expect(screen.queryByText(/signature verified/)).not.toBeInTheDocument();
  });

  it("withdraws a verified result when refreshing the ring fails", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const client = renderBody(signed, FROM_ALICE);
    await screen.findByText(/signature verified/);
    mocks.call.mockRejectedValueOnce(new Error("ring unavailable"));
    await act(() => client.invalidateQueries({ queryKey: ["openpgp-ring"] }));
    expect(
      await screen.findByText("PGP signature could not be verified"),
    ).toBeInTheDocument();
    expect(screen.queryByText(/signature verified/)).not.toBeInTheDocument();
  });

  it("checks the active mailbox's own ring after an account switch", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    useAuth.getState().setOwnerEmail("first@example.org");
    try {
      renderBody(signed, FROM_ALICE);
      await screen.findByText(/signature verified/);
      mocks.ring = [];
      act(() => useAuth.getState().setOwnerEmail("second@example.org"));
      expect(screen.queryByText(/signature verified/)).not.toBeInTheDocument();
      expect(
        await screen.findByText(/not in your trusted keyring/),
      ).toBeInTheDocument();
    } finally {
      act(() => useAuth.getState().setOwnerEmail(null));
    }
  });

  it("uses a changed ring even when its update timestamp is unchanged", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    const client = renderBody(signed, FROM_ALICE);
    await screen.findByText(/signature verified/);
    const queryKey = ["openpgp-ring", null];
    const updatedAt = client.getQueryState(queryKey)?.dataUpdatedAt;
    expect(updatedAt).toBeTypeOf("number");
    act(() => {
      client.setQueryData(
        queryKey,
        [{ ...trusted("alice@example.com", alice), trust_state: "revoked" }],
        { updatedAt },
      );
    });
    expect(
      await screen.findByText(/not in your trusted keyring/),
    ).toBeInTheDocument();
    expect(screen.queryByText(/signature verified/)).not.toBeInTheDocument();
  });

  it("shows the signed body without armor or dash escaping while unverified", async () => {
    const signed = await signCleartext(
      "- Lunch at noon?",
      outsider.privateArmored,
    );
    renderBody("Introduction.\n\n" + signed, FROM_ALICE);
    await screen.findByText(/not in your trusted keyring/);
    expect(screen.getByText("- Lunch at noon?")).toBeInTheDocument();
    expect(screen.queryByText(/BEGIN PGP/)).not.toBeInTheDocument();
  });

  it("warns instead of verifying when the trust ring cannot be loaded", async () => {
    const signed = await signCleartext("Lunch at noon?", alice.privateArmored);
    mocks.call.mockImplementation(async () => {
      throw new Error("ring unavailable");
    });

    renderBody(signed, FROM_ALICE);

    expect(
      await screen.findByText("PGP signature could not be verified"),
    ).toHaveClass("wm-pgp-status--invalid");
    expect(screen.getByText("Lunch at noon?")).toBeInTheDocument();
  });
});
