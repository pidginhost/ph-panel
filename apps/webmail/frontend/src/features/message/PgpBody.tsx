// PGP-aware message body renderer.
//
// Phase 7-D3. Detects PGP/MIME content in the supplied plain text:
//   - "-----BEGIN PGP MESSAGE-----" -> encrypted body. Prompts the
//     user for their passphrase, unwraps their private key from the
//     panel (Openpgp/key/list), and decrypts in the browser.
//   - "-----BEGIN PGP SIGNED MESSAGE-----" -> cleartext-signed. The
//     signature is checked in the browser against the trusted trust-ring
//     keys and bound to the single From address. Only a verified
//     signature shows the signed text with a verified status; anything
//     else shows the extracted text under a warning or neutral status.
// Anything else falls through to the regular TextBody.

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";

import { call } from "@/lib/rpc";
import {
  unwrapBundle,
  verifyCleartext,
  type KdfParams,
} from "@/lib/openpgpCrypto";
import type { OpenpgpKeyListOut, OpenpgpKeyWirePayload } from "@/lib/types";

import { TextBody } from "./TextBody";
import { useOpenpgpRing } from "./useOpenpgpRing";

interface Props {
  text: string;
  // Displayed From header; the signature must belong to this sender.
  senderEmail: string;
}

type Mode = "idle" | "decrypting" | "decrypted" | "error";

function looksEncrypted(text: string): boolean {
  return text.includes("-----BEGIN PGP MESSAGE-----");
}

function looksCleartextSigned(text: string): boolean {
  return text.includes("-----BEGIN PGP SIGNED MESSAGE-----");
}

function extractCleartext(text: string): string {
  const headerBreak = /\r?\n\r?\n/.exec(text);
  if (!headerBreak || headerBreak.index === undefined) return text;
  const bodyStart = headerBreak.index + headerBreak[0].length;
  const sigStart = text.indexOf("-----BEGIN PGP SIGNATURE-----", bodyStart);
  const body =
    sigStart > bodyStart
      ? text.slice(bodyStart, sigStart)
      : text.slice(bodyStart);
  return body.replace(/\r\n/g, "\n").trimEnd();
}

async function loadKeys(): Promise<OpenpgpKeyWirePayload[]> {
  const res = await call<OpenpgpKeyListOut>("Openpgp/key/list");
  return (res?.keys ?? []).filter((k) => !k.revoked_at);
}

async function decryptWithKey(
  ciphertext: string,
  key: OpenpgpKeyWirePayload,
  passphrase: string,
): Promise<string> {
  const openpgp = await import("openpgp");
  const armored = await unwrapBundle(
    key.private_key_ciphertext,
    key.private_key_nonce,
    key.kdf_params as unknown as KdfParams,
    passphrase,
  );
  const privateKey = await openpgp.readPrivateKey({ armoredKey: armored });
  if (!privateKey.isDecrypted()) {
    throw new Error("OpenPGP private key bundle is locked.");
  }
  const message = await openpgp.readMessage({ armoredMessage: ciphertext });
  const { data } = await openpgp.decrypt({
    message,
    decryptionKeys: privateKey,
    format: "utf8",
  });
  return typeof data === "string" ? data : "";
}

function SignedBody({ text, senderEmail }: Props) {
  const ring = useOpenpgpRing();
  const check = useQuery({
    enabled: ring.isSuccess,
    queryKey: ["openpgp-verify", senderEmail, text, ring.dataUpdatedAt],
    queryFn: () => verifyCleartext(text, ring.data ?? [], senderEmail),
    staleTime: Infinity,
    retry: false,
  });
  const result = check.data;

  if (result?.status === "verified") {
    return (
      <div>
        <div
          className="wm-pgp-status wm-pgp-status--verified mx-4 my-2"
          title={`fp ${result.fingerprint}`}
        >
          {`PGP signature verified: ${result.signer}`}
        </div>
        <TextBody text={result.text} />
      </div>
    );
  }

  let tone = "checking";
  let label = "Checking PGP signature…";
  if (ring.isError || check.isError || result?.status === "invalid") {
    tone = "invalid";
    label = "PGP signature could not be verified";
  } else if (result?.status === "unknown_key") {
    tone = "unknown";
    label = "PGP signed by a key not in your trusted keyring";
  }
  return (
    <div>
      <div className={`wm-pgp-status wm-pgp-status--${tone} mx-4 my-2`}>
        {label}
      </div>
      <TextBody text={extractCleartext(text)} />
    </div>
  );
}

export function PgpBody({ text, senderEmail }: Props) {
  const [mode, setMode] = useState<Mode>("idle");
  const [passphrase, setPassphrase] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [plain, setPlain] = useState<string>("");

  if (looksCleartextSigned(text)) {
    return <SignedBody text={text} senderEmail={senderEmail} />;
  }

  if (!looksEncrypted(text)) {
    return <TextBody text={text} />;
  }

  if (mode === "decrypted") {
    return (
      <div>
        <div className="wm-pgp-status wm-pgp-status--decrypted mx-4 my-2">
          PGP decrypted
        </div>
        <TextBody text={plain} />
      </div>
    );
  }

  async function onDecrypt() {
    setMode("decrypting");
    setError(null);
    const secret = { passphrase };
    setPassphrase("");
    try {
      const keys = await loadKeys();
      if (keys.length === 0) {
        setError("No active OpenPGP key in this mailbox.");
        setMode("error");
        return;
      }
      let lastErr: unknown = null;
      for (const k of keys) {
        try {
          const result = await decryptWithKey(text, k, secret.passphrase);
          setPlain(result);
          setMode("decrypted");
          return;
        } catch (e) {
          lastErr = e;
        }
      }
      throw lastErr ?? new Error("decryption failed");
    } catch (e) {
      setError(
        e instanceof Error ? e.message : "Could not decrypt this message.",
      );
      setMode("error");
    } finally {
      secret.passphrase = "";
    }
  }

  return (
    <div className="space-y-2 p-4 text-sm">
      <div className="wm-pgp-status wm-pgp-status--encrypted">
        PGP encrypted
      </div>
      <p className="wm-pgp-help">
        This message is encrypted with OpenPGP. Enter your private-key
        passphrase to decrypt it locally.
      </p>
      <input
        type="password"
        autoComplete="off"
        value={passphrase}
        onChange={(e) => setPassphrase(e.target.value)}
        placeholder="Passphrase"
        className="wm-pgp-passphrase block w-full max-w-sm rounded border px-2 py-1 text-sm"
      />
      <button
        type="button"
        disabled={mode === "decrypting" || !passphrase}
        onClick={() => {
          void onDecrypt();
        }}
        className="wm-pgp-decrypt-button"
      >
        {mode === "decrypting" ? "Decrypting…" : "Decrypt"}
      </button>
      {error && <p className="wm-pgp-error text-sm">{error}</p>}
    </div>
  );
}
