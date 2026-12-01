// Argon2id key derivation for OpenPGP private-key wrapping.
//
// Phase 7-D1. The panel persists only AES-GCM ciphertext + nonce +
// the KDF parameters. The plaintext OpenPGP private key never leaves
// the browser. The KDF parameter set the server validates is:
//   - kdf_name: "argon2id" (the only supported value)
//   - salt_b64url: 16+ bytes of CSPRNG salt, base64url-encoded
//   - memory_kib: >= 65536 (64 MiB)
//   - iterations: >= 3
//   - parallelism: >= 1
//   - version: 19
//
// The actual Argon2id work runs in hash-wasm, which compiles into a
// WebAssembly module so the derivation is fast enough for interactive
// unlock (~300 ms on a modern laptop with the default parameters).

import { argon2id as argon2idHash } from "hash-wasm";

export interface KdfParams {
  salt_b64url: string;
  memory_kib: number;
  iterations: number;
  parallelism: number;
  version: number;
}

export const KDF_DEFAULTS: Omit<KdfParams, "salt_b64url"> = {
  memory_kib: 65536,
  iterations: 3,
  parallelism: 1,
  version: 19,
};

const SALT_B64URL_RE = /^[A-Za-z0-9_-]{22,256}={0,2}$/;

// b64urlEncode encodes a Uint8Array as URL-safe base64 without
// padding so the wire shape stays clean.
export function b64urlEncode(bytes: Uint8Array): string {
  let binary = "";
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i] as number);
  }
  return btoa(binary)
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/, "");
}

// b64urlDecode decodes a URL-safe base64 string back to bytes.
export function b64urlDecode(s: string): Uint8Array {
  if (s !== "" && !/^[A-Za-z0-9_-]+={0,2}$/.test(s)) {
    throw new Error("base64url: invalid alphabet");
  }
  let padded = s.replace(/-/g, "+").replace(/_/g, "/");
  while (padded.length % 4 !== 0) padded += "=";
  const binary = atob(padded);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i);
  return out;
}

// randomSalt returns 16 bytes of CSPRNG salt. The migration's CHECK
// constraint requires at least 16 bytes; this matches the OWASP
// recommendation for Argon2id.
export function randomSalt(length = 16): Uint8Array {
  const out = new Uint8Array(length);
  crypto.getRandomValues(out);
  return out;
}

// newKdfParams builds a fresh KDF parameter set with a random salt
// and the validated defaults.
export function newKdfParams(): KdfParams {
  return {
    salt_b64url: b64urlEncode(randomSalt()),
    memory_kib: KDF_DEFAULTS.memory_kib,
    iterations: KDF_DEFAULTS.iterations,
    parallelism: KDF_DEFAULTS.parallelism,
    version: KDF_DEFAULTS.version,
  };
}

// deriveAesKey runs Argon2id with the supplied parameters and returns
// 32 raw bytes suitable for AES-256-GCM. The passphrase is consumed
// as a string; the caller is responsible for not retaining it after
// the derivation completes.
export async function deriveAesKey(
  passphrase: string,
  params: KdfParams,
): Promise<Uint8Array> {
  if (
    !params.salt_b64url ||
    !SALT_B64URL_RE.test(params.salt_b64url) ||
    params.salt_b64url.length < 22 ||
    params.salt_b64url.length > 258
  ) {
    throw new Error("argon2id: salt_b64url must be a valid base64url salt");
  }
  if (
    !Number.isInteger(params.memory_kib) ||
    params.memory_kib < 65536 ||
    params.memory_kib > 1048576
  ) {
    throw new Error(
      "argon2id: memory_kib must be an integer between 65536 and 1048576",
    );
  }
  if (
    !Number.isInteger(params.iterations) ||
    params.iterations < 3 ||
    params.iterations > 16
  ) {
    throw new Error("argon2id: iterations must be an integer between 3 and 16");
  }
  if (
    !Number.isInteger(params.parallelism) ||
    params.parallelism < 1 ||
    params.parallelism > 8
  ) {
    throw new Error("argon2id: parallelism must be an integer between 1 and 8");
  }
  if (params.version !== 19) {
    throw new Error("argon2id: version must be 19");
  }
  const salt = b64urlDecode(params.salt_b64url);
  const hex = await argon2idHash({
    password: passphrase,
    salt,
    memorySize: params.memory_kib,
    iterations: params.iterations,
    parallelism: params.parallelism,
    hashLength: 32,
    outputType: "hex",
  });
  // hash-wasm returns hex. Convert to bytes here so callers receive
  // a Uint8Array regardless of the underlying library detail.
  if (hex.length !== 64) {
    throw new Error(`argon2id: expected 32-byte hex, got ${hex.length / 2}`);
  }
  const out = new Uint8Array(32);
  for (let i = 0; i < 32; i++) {
    out[i] = parseInt(hex.substr(i * 2, 2), 16);
  }
  return out;
}
