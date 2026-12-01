import { describe, expect, it } from "vitest";

import {
  b64urlDecode,
  b64urlEncode,
  deriveAesKey,
  KDF_DEFAULTS,
  newKdfParams,
  randomSalt,
} from "./argon2id";

describe("argon2id helpers", () => {
  it("b64url round-trips empty + non-empty inputs", () => {
    const samples: Uint8Array[] = [
      new Uint8Array(0),
      Uint8Array.from([0]),
      Uint8Array.from([0, 1, 2, 3, 250, 251, 252]),
      Uint8Array.from(Array.from({ length: 33 }, (_, i) => i)),
    ];
    for (const s of samples) {
      const round = b64urlDecode(b64urlEncode(s));
      expect(Array.from(round)).toEqual(Array.from(s));
    }
  });

  it("randomSalt returns the requested length", () => {
    expect(randomSalt(16).length).toBe(16);
    expect(randomSalt(32).length).toBe(32);
  });

  it("newKdfParams picks safe defaults", () => {
    const p = newKdfParams();
    expect(p.memory_kib).toBe(KDF_DEFAULTS.memory_kib);
    expect(p.iterations).toBe(KDF_DEFAULTS.iterations);
    expect(p.parallelism).toBe(KDF_DEFAULTS.parallelism);
    expect(p.version).toBe(19);
    const salt = b64urlDecode(p.salt_b64url);
    expect(salt.length).toBeGreaterThanOrEqual(16);
  });

  it("rejects parameters below the migration's CHECK constraints", async () => {
    const p = newKdfParams();
    await expect(
      deriveAesKey("hunter2", { ...p, memory_kib: 1024 }),
    ).rejects.toThrow(/memory_kib/);
    await expect(
      deriveAesKey("hunter2", { ...p, iterations: 1 }),
    ).rejects.toThrow(/iterations/);
    await expect(
      deriveAesKey("hunter2", { ...p, parallelism: 0 }),
    ).rejects.toThrow(/parallelism/);
    await expect(
      deriveAesKey("hunter2", { ...p, salt_b64url: "" }),
    ).rejects.toThrow(/salt/);
  });

  it("rejects parameters that would fail the database KDF CHECK", async () => {
    const p = newKdfParams();
    await expect(
      deriveAesKey("hunter2", { ...p, salt_b64url: "+".repeat(22) }),
    ).rejects.toThrow(/salt/);
    await expect(
      deriveAesKey("hunter2", { ...p, memory_kib: 1048577 }),
    ).rejects.toThrow(/memory_kib/);
    await expect(
      deriveAesKey("hunter2", { ...p, iterations: 17 }),
    ).rejects.toThrow(/iterations/);
    await expect(
      deriveAesKey("hunter2", { ...p, parallelism: 9 }),
    ).rejects.toThrow(/parallelism/);
    await expect(
      deriveAesKey("hunter2", { ...p, version: 18 }),
    ).rejects.toThrow(/version/);
  });
});
