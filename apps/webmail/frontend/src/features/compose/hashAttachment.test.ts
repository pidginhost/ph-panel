// Unit tests for the SHA-256 helpers used by the hash-first compose
// flow. The browser ships `crypto.subtle.digest` natively; jsdom's
// runtime exposes the same shape under `globalThis.crypto`, so these
// tests run without any polyfill or mock.

import { describe, expect, it } from "vitest";

import { hashBlob, hexLower } from "./hashAttachment";

describe("hexLower", () => {
  it("encodes every byte as two lowercase hex chars", () => {
    const buf = new Uint8Array([0x00, 0x0f, 0xa1, 0xff]).buffer;
    expect(hexLower(buf)).toBe("000fa1ff");
  });

  it("accepts ArrayBufferView and respects byteOffset", () => {
    const backing = new Uint8Array([0xde, 0xad, 0xbe, 0xef, 0xca, 0xfe]);
    const view = new Uint8Array(backing.buffer, 2, 3);
    expect(hexLower(view)).toBe("beefca");
  });

  it("returns an empty string for an empty buffer", () => {
    expect(hexLower(new Uint8Array(0))).toBe("");
  });
});

describe("hashBlob", () => {
  // Known-answer test: SHA-256("abc") == ba7816bf...
  it("returns the canonical SHA-256 of the blob bytes", async () => {
    const blob = new Blob(["abc"]);
    await expect(hashBlob(blob)).resolves.toBe(
      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
    );
  });

  // Empty input has a known SHA-256 too, and the helper must accept
  // it without throwing (an empty attachment is a caller bug we still
  // want to address-with-content rather than silently crash).
  it("hashes an empty blob to the canonical empty digest", async () => {
    const blob = new Blob([]);
    await expect(hashBlob(blob)).resolves.toBe(
      "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    );
  });

  it("does not include filename / mime in the digest", async () => {
    const bytes = new TextEncoder().encode("payload");
    const a = new Blob([bytes], { type: "text/plain" });
    const b = new Blob([bytes], { type: "application/octet-stream" });
    const [ha, hb] = await Promise.all([hashBlob(a), hashBlob(b)]);
    expect(ha).toBe(hb);
  });

  it("produces a 64-char lowercase-hex string", async () => {
    const blob = new Blob(["hello world"]);
    const hex = await hashBlob(blob);
    expect(hex).toHaveLength(64);
    expect(hex).toMatch(/^[0-9a-f]{64}$/);
  });
});
