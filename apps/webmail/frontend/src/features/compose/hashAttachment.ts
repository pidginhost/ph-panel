// SHA-256 helpers for the hash-first attachment flow.
//
// The Compose flow needs two operations:
//   - hashBlob(blob): compute the lowercase-hex SHA-256 digest of an
//     attachment so the SPA can ask the panel whether the agent has
//     it before uploading the bytes.
//   - hexLower(buffer): turn an ArrayBuffer into lowercase hex; used
//     internally and exported for tests / call sites that already
//     have a digest in hand.
//
// We deliberately rely on `crypto.subtle.digest` (Web Crypto) rather
// than a userland SHA library: every supported browser ships it,
// it runs in WebWorker-compatible context for free, and avoids
// pulling in a 30 KB JS hash implementation on the critical compose
// path. `crypto.subtle` is only available in secure contexts
// (https:// and localhost); the SPA already requires same-origin
// HTTPS in production, so a non-secure-context environment is a
// caller bug -- we surface it as a thrown Error rather than silently
// returning a wrong hash.

/**
 * hexLower converts an ArrayBuffer / ArrayBufferView to a
 * lowercase-hex string. The output length is exactly twice the
 * buffer's byte length. No prefix, no separators.
 *
 * Why duck-type rather than `instanceof ArrayBuffer`: Node's
 * `crypto.subtle.digest` (which jsdom delegates to in vitest) hands
 * back an ArrayBuffer minted in the worker realm, so `instanceof`
 * against the test realm's prototype returns false. Reading
 * `byteOffset`/`buffer` lets us treat ArrayBufferView and ArrayBuffer
 * uniformly without realm fights.
 */
export function hexLower(buf: ArrayBuffer | ArrayBufferView): string {
  const view = buf as ArrayBufferView;
  let bytes: Uint8Array;
  if (typeof view.byteOffset === "number" && view.buffer) {
    bytes = new Uint8Array(view.buffer, view.byteOffset, view.byteLength);
  } else {
    bytes = new Uint8Array(buf as ArrayBuffer);
  }
  let out = "";
  for (let i = 0; i < bytes.length; i++) {
    const b = bytes[i] ?? 0;
    if (b < 0x10) out += "0";
    out += b.toString(16);
  }
  return out;
}

/**
 * hashBlob returns the lowercase-hex SHA-256 digest of blob's full
 * contents. Caller-supplied filename / mime are NOT part of the
 * digest -- the hash addresses content only, so two attachments
 * with identical bytes share one server-side blob regardless of how
 * the user named them in the composer.
 *
 * Throws when `crypto.subtle` is unavailable. The Compose surface
 * only ever calls this in the browser tab, so a missing subtle.crypto
 * means the SPA was loaded over plain http -- a deployment bug worth
 * surfacing loudly.
 */
export async function hashBlob(blob: Blob): Promise<string> {
  if (
    typeof crypto === "undefined" ||
    typeof crypto.subtle === "undefined" ||
    typeof crypto.subtle.digest !== "function"
  ) {
    throw new Error(
      "hashBlob: crypto.subtle.digest is not available (non-secure context?)",
    );
  }
  const bytes = await blob.arrayBuffer();
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  return hexLower(digest);
}
