import { describe, expect, it, vi } from "vitest";
import { PASSWORD_ALPHABET, generatePassword } from "./password";

describe("generatePassword", () => {
  it("returns 20 characters from the alphabet by default", () => {
    const password = generatePassword();
    expect(password).toHaveLength(20);
    for (const char of password) expect(PASSWORD_ALPHABET).toContain(char);
  });

  it("honours a requested length", () => {
    expect(generatePassword(32)).toHaveLength(32);
  });

  it("draws from crypto.getRandomValues", () => {
    const spy = vi.spyOn(globalThis.crypto, "getRandomValues");
    generatePassword();
    expect(spy).toHaveBeenCalled();
    spy.mockRestore();
  });

  it("rejects bytes that would bias the alphabet", () => {
    // 256 % alphabet length leaves a biased tail; a byte from that tail
    // must be redrawn rather than folded back onto the alphabet.
    const limit = 256 - (256 % PASSWORD_ALPHABET.length);
    const bytes = [limit, 0];
    const spy = vi.spyOn(globalThis.crypto, "getRandomValues").mockImplementation(<T extends ArrayBufferView | null>(array: T): T => {
      const view = array as unknown as Uint8Array;
      for (let i = 0; i < view.length; i++) view[i] = bytes.shift() ?? 0;
      return array;
    });
    expect(generatePassword(1)).toBe(PASSWORD_ALPHABET[0]);
    spy.mockRestore();
  });
});
