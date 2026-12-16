// OpenPGP + AES-GCM wrapping helpers used by the SPA.
//
// Phase 7-D1. The browser owns every plaintext: it generates the
// OpenPGP private key, derives an AES-256-GCM wrapping key from the
// user's passphrase with Argon2id, encrypts the unlocked OpenPGP
// private-key armor, and uploads only the ciphertext + nonce + KDF
// parameters. The panel persists those opaquely; the panel can never
// recover the plaintext key.

import type { Key, KeyID, PrivateKey } from "openpgp";

import {
  type KdfParams,
  b64urlDecode,
  b64urlEncode,
  deriveAesKey,
  newKdfParams,
} from "./argon2id";
import type { OpenpgpRingEntryWirePayload } from "./types";

const GCM_NONCE_BYTES = 12;

export interface NewKeyInput {
  // Mailbox identity. RFC 4880 user-id format is "Name <email>";
  // generateKey takes the parts separately and assembles the user-id
  // itself.
  name: string;
  email: string;
  passphrase: string;
}

export interface NewKeyOutput {
  keyID: string;
  fingerprintHex: string;
  pubkeyArmored: string;
  privateKeyCiphertextB64: string;
  privateKeyNonceB64: string;
  kdfParams: KdfParams;
}

// generateAndWrapKey produces a fresh OpenPGP keypair, wraps the
// private armor under an Argon2id-derived AES-256-GCM key, and
// returns the wire-shape payload Openpgp/key/upload expects.
export async function generateAndWrapKey(
  input: NewKeyInput,
): Promise<NewKeyOutput> {
  // Loading OpenPGP.js requires WebCrypto. Defer it until a crypto
  // operation so ordinary mail still loads when WebCrypto is unavailable.
  const openpgp = await import("openpgp");
  // v4 key with a legacy EdDSA primary and a legacy ECDH Curve25519
  // subkey, not an RFC 9580 key: GnuPG 2.2 and older Thunderbird cannot
  // read the newer formats.
  const { privateKey, publicKey } = await openpgp.generateKey({
    userIDs: [{ name: input.name, email: input.email }],
    type: "ecc",
    curve: "ed25519Legacy",
    format: "armored",
  });
  const parsed = await openpgp.readKey({ armoredKey: publicKey });
  const fingerprintHex = parsed.getFingerprint().toLowerCase();
  const keyID = parsed.getKeyID().toHex().toLowerCase();
  const wrap = await wrapBundle(privateKey, input.passphrase);
  return {
    keyID,
    fingerprintHex,
    pubkeyArmored: publicKey,
    privateKeyCiphertextB64: wrap.ciphertextB64,
    privateKeyNonceB64: wrap.nonceB64,
    kdfParams: wrap.kdfParams,
  };
}

// importAndWrapKey accepts an existing OpenPGP private-key ASCII
// armor (e.g. exported from another client) plus its protection
// passphrase. The armor is decrypted with the passphrase, re-wrapped
// with our Argon2id derived AES-GCM key, and returned as the upload
// payload. This is the path used by the cert manager's "import
// existing key" flow.
export async function importAndWrapKey(
  privateKeyArmored: string,
  passphrase: string,
): Promise<NewKeyOutput> {
  const openpgp = await import("openpgp");
  // The singular readers select the first key in OpenPGP.js 6. An
  // import must not silently discard the rest of an exported keyring.
  const keys = await openpgp.readKeys({
    armoredKeys: privateKeyArmored,
  });
  const parsed = keys[0];
  if (keys.length !== 1 || !parsed?.isPrivate()) {
    throw new Error("Expected exactly one OpenPGP private key");
  }
  const decrypted = await openpgp.decryptKey({
    privateKey: parsed,
    passphrase,
  });
  const publicKey = decrypted.toPublic().armor();
  const wrap = await wrapBundle(decrypted.armor(), passphrase);
  return {
    keyID: decrypted.getKeyID().toHex().toLowerCase(),
    fingerprintHex: decrypted.getFingerprint().toLowerCase(),
    pubkeyArmored: publicKey,
    privateKeyCiphertextB64: wrap.ciphertextB64,
    privateKeyNonceB64: wrap.nonceB64,
    kdfParams: wrap.kdfParams,
  };
}

interface WrapResult {
  ciphertextB64: string;
  nonceB64: string;
  kdfParams: KdfParams;
}

async function wrapBundle(
  armored: string,
  passphrase: string,
): Promise<WrapResult> {
  const kdfParams = newKdfParams();
  const aesBytes = await deriveAesKey(passphrase, kdfParams);
  try {
    const cryptoKey = await crypto.subtle.importKey(
      "raw",
      toBuffer(aesBytes),
      { name: "AES-GCM", length: 256 },
      false,
      ["encrypt"],
    );
    const nonce = new Uint8Array(GCM_NONCE_BYTES);
    crypto.getRandomValues(nonce);
    const plaintext = new TextEncoder().encode(armored);
    const ct = new Uint8Array(
      await crypto.subtle.encrypt(
        { name: "AES-GCM", iv: toBuffer(nonce) },
        cryptoKey,
        toBuffer(plaintext),
      ),
    );
    return {
      ciphertextB64: base64FromBytes(ct),
      nonceB64: base64FromBytes(nonce),
      kdfParams,
    };
  } finally {
    aesBytes.fill(0);
  }
}

// unwrapBundle reverses wrapBundle: it derives the AES key, decrypts
// the ciphertext + nonce, and returns the OpenPGP private armor.
// The caller uses this when the user enters the passphrase at compose
// or read time.
export async function unwrapBundle(
  ciphertextB64: string,
  nonceB64: string,
  kdfParams: KdfParams,
  passphrase: string,
): Promise<string> {
  const aesBytes = await deriveAesKey(passphrase, kdfParams);
  try {
    const cryptoKey = await crypto.subtle.importKey(
      "raw",
      toBuffer(aesBytes),
      { name: "AES-GCM", length: 256 },
      false,
      ["decrypt"],
    );
    const ct = bytesFromBase64(ciphertextB64);
    const nonce = bytesFromBase64(nonceB64);
    if (nonce.length !== GCM_NONCE_BYTES) {
      throw new Error(`openpgp: nonce must be 12 bytes, got ${nonce.length}`);
    }
    const pt = new Uint8Array(
      await crypto.subtle.decrypt(
        { name: "AES-GCM", iv: toBuffer(nonce) },
        cryptoKey,
        toBuffer(ct),
      ),
    );
    return new TextDecoder().decode(pt);
  } finally {
    aesBytes.fill(0);
  }
}

// toBuffer copies bytes into a fresh ArrayBuffer the Web Crypto API
// will accept. TypeScript 5.7+ tightened the SubtleCrypto signatures
// to require BufferSource over ArrayBuffer (not ArrayBufferLike), so
// the Uint8Array we produced from a derived key + getRandomValues
// must be re-homed onto a plain ArrayBuffer before being passed in.
function toBuffer(src: Uint8Array): ArrayBuffer {
  const out = new ArrayBuffer(src.byteLength);
  new Uint8Array(out).set(src);
  return out;
}

function bytesFromBase64(s: string): Uint8Array {
  const binary = atob(s);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i);
  return out;
}

function base64FromBytes(bytes: Uint8Array): string {
  let binary = "";
  for (let offset = 0; offset < bytes.length; offset += 0x8000) {
    const chunk = bytes.subarray(offset, offset + 0x8000);
    binary += String.fromCharCode(...chunk);
  }
  return btoa(binary);
}

async function readUnlockedPrivateKey(
  unlockedPrivateArmored: string,
): Promise<PrivateKey> {
  const openpgp = await import("openpgp");
  const parsed = await openpgp.readPrivateKey({
    armoredKey: unlockedPrivateArmored,
  });
  if (!parsed.isDecrypted()) {
    throw new Error("openpgp: private key bundle is locked");
  }
  return parsed;
}

// signCleartext returns the cleartext-signed OpenPGP armor for the
// supplied plaintext. unwrapBundle already returns unlocked armor, so
// this path must not ask openpgpjs to decrypt the key again.
export async function signCleartext(
  plaintext: string,
  unlockedPrivateArmored: string,
): Promise<string> {
  const openpgp = await import("openpgp");
  const signingKey = await readUnlockedPrivateKey(unlockedPrivateArmored);
  const message = await openpgp.createCleartextMessage({ text: plaintext });
  return (await openpgp.sign({
    message,
    signingKeys: signingKey,
    format: "armored",
  })) as string;
}

// encryptArmored OpenPGP-encrypts plaintext to the supplied recipient
// pubkey armors. Used by the compose path to encrypt-on-send.
export async function encryptArmored(
  plaintext: string,
  recipientPubkeysArmored: string[],
  unlockedSigningPrivateArmored?: string,
): Promise<string> {
  if (recipientPubkeysArmored.length === 0) {
    throw new Error("openpgp: encryptArmored requires at least one recipient");
  }
  const openpgp = await import("openpgp");
  const encryptionKeys = await Promise.all(
    recipientPubkeysArmored.map(async (armor) => {
      const keys = await openpgp.readKeys({ armoredKeys: armor });
      const key = keys[0];
      if (keys.length !== 1 || !key) {
        throw new Error("Expected exactly one OpenPGP recipient key");
      }
      return key;
    }),
  );
  const message = await openpgp.createMessage({ text: plaintext });
  if (unlockedSigningPrivateArmored) {
    const signingKey = await readUnlockedPrivateKey(
      unlockedSigningPrivateArmored,
    );
    return (await openpgp.encrypt({
      message,
      encryptionKeys,
      signingKeys: signingKey,
      format: "armored",
    })) as string;
  }
  return (await openpgp.encrypt({
    message,
    encryptionKeys,
    format: "armored",
  })) as string;
}

export type CleartextVerification =
  | { status: "verified"; text: string; signer: string; fingerprint: string }
  | { status: "invalid" }
  | { status: "unknown_key" };

// singleFromAddress returns the lowercased address when the displayed
// From names exactly one mailbox, else null. The server joins several
// From mailboxes with ", " and a display name may itself hold a comma,
// so only one "Name <addr>" or one bare addr counts as a single sender.
export function singleFromAddress(raw: string): string | null {
  const s = raw.trim();
  const lt = s.indexOf("<");
  if (lt < 0) return bareAddress(s);
  if (
    lt !== s.lastIndexOf("<") ||
    s.indexOf(">") !== s.length - 1 ||
    s.slice(0, lt).includes("@")
  ) {
    return null;
  }
  return bareAddress(s.slice(lt + 1, -1));
}

function bareAddress(s: string): string | null {
  const addr = s.toLowerCase();
  return /^[^\s@,<>]+@[^\s@,<>]+$/.test(addr) ? addr : null;
}

// verifyCleartext checks a cleartext-signed armor against the trusted,
// unrevoked keys in the mailbox's ring. Keys carried in the message are
// never used. "verified" needs a good signature from a ring key that is
// filed under the single From address and has a valid user ID for it,
// matching the S/MIME signer-to-From binding. A bad signature, a ring
// key signing for another address, or unreadable armor is "invalid"; a
// signature from no trusted ring key is "unknown_key".
export async function verifyCleartext(
  armored: string,
  ring: OpenpgpRingEntryWirePayload[],
  from: string,
): Promise<CleartextVerification> {
  const openpgp = await import("openpgp");
  let message;
  try {
    message = await openpgp.readCleartextMessage({ cleartextMessage: armored });
  } catch {
    return { status: "invalid" };
  }
  const signerIDs = message.getSigningKeyIDs();
  if (signerIDs.length === 0) return { status: "invalid" };

  const sender = singleFromAddress(from);
  if (!sender) return { status: "invalid" };

  // Copies of the same primary key may carry different user IDs or
  // revocations. Check the certificate filed for this mailbox.
  const groups = new Map<
    string,
    { copies: Key[]; matched: boolean; senderKey?: Key }
  >();
  const trusted = new Set(
    ring.filter((e) => !e.revoked_at && e.trust_state === "trusted"),
  );
  for (const entry of trusted) {
    groups.set(entry.fingerprint_hex.toLowerCase(), {
      copies: [],
      matched: false,
    });
  }
  for (const entry of ring) {
    const fp = entry.fingerprint_hex.toLowerCase();
    const group = groups.get(fp);
    if (!group) continue;
    let keys: Key[];
    try {
      keys = await openpgp.readKeys({ armoredKeys: entry.pubkey_armored });
    } catch {
      continue;
    }
    const key = keys[0];
    if (keys.length !== 1 || !key || key.isPrivate()) continue;
    if (fp !== key.getFingerprint()) continue;
    group.copies.push(key);
    if (!trusted.has(entry)) continue;
    if (!signerIDs.some((id) => key.getKeys(id).length > 0)) continue;
    group.matched = true;
    if (entry.recipient_email.trim().toLowerCase() === sender) {
      group.senderKey = key;
    }
  }

  let verified: CleartextVerification | null = null;
  for (const [fp, { copies, matched, senderKey: key }] of groups) {
    if (!matched) continue;
    if (!key || !(await hasValidUserID(key, sender, copies))) {
      return { status: "invalid" };
    }
    try {
      const result = await openpgp.verify({ message, verificationKeys: key });
      for (const sig of result.signatures) {
        if (key.getKeys(sig.keyID).length === 0) continue;
        await sig.verified;
        if (await signingKeyRevoked(key, sig.keyID, copies)) {
          return { status: "invalid" };
        }
        verified = {
          status: "verified",
          text: result.data,
          signer: sender,
          fingerprint: fp,
        };
      }
    } catch {
      return { status: "invalid" };
    }
  }
  return verified ?? { status: "unknown_key" };
}

// OpenPGP verifies the key at signing time. Check current revocations
// too, including signed revocations saved with another copy of this key.
async function signingKeyRevoked(
  key: Key,
  id: KeyID,
  copies: Key[],
): Promise<boolean> {
  const signingSubkey = key.getSubkeys(id)[0];
  for (const copy of copies) {
    if (await copy.isRevoked()) return true;
    if (!signingSubkey) continue;
    for (const subkey of copy.getSubkeys(id)) {
      if (subkey.getFingerprint() !== signingSubkey.getFingerprint()) continue;
      for (const binding of signingSubkey.bindingSignatures) {
        if (await subkey.isRevoked(binding, key.keyPacket)) return true;
      }
    }
  }
  return false;
}

async function hasValidUserID(
  key: Key,
  email: string,
  copies: Key[],
): Promise<boolean> {
  for (const user of key.users) {
    if (user.userID?.email.toLowerCase() !== email) continue;
    // Only revocations can come from other copies. The self-certification
    // must be present on the sender's own trusted entry.
    for (const copy of copies) {
      if (copy === key) continue;
      for (const other of copy.users) {
        if (other.userID?.userID === user.userID.userID) {
          user.revocationSignatures.push(...other.revocationSignatures);
        }
      }
    }
    try {
      await user.verify();
      return true;
    } catch {
      // A forged or revoked user ID does not bind; try the next one.
    }
  }
  return false;
}

// Re-export the KDF helpers callers commonly want alongside the
// wrap/unwrap surface so the import surface stays small.
export { type KdfParams, b64urlDecode, b64urlEncode, newKdfParams };
