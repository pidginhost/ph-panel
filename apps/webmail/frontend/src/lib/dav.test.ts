import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  attachmentBlobBase,
  getDAVProxyBase,
  loadDAVLocality,
  resetDAVLocalityCache,
} from "./dav";

const originalFetch = globalThis.fetch;

function mockInfoResponse(body: unknown, status = 200) {
  globalThis.fetch = vi.fn(async () =>
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

beforeEach(() => {
  resetDAVLocalityCache();
});

afterEach(() => {
  globalThis.fetch = originalFetch;
});

describe("getDAVProxyBase", () => {
  it("returns null under panel locality", async () => {
    mockInfoResponse({ version: "phase-6", storage_locality: "panel" });
    await expect(getDAVProxyBase("calendar")).resolves.toBeNull();
    await expect(getDAVProxyBase("contacts")).resolves.toBeNull();
  });

  it("returns /dav-proxy/{kind} under agent locality", async () => {
    mockInfoResponse({ version: "phase-6", storage_locality: "agent" });
    await expect(getDAVProxyBase("calendar")).resolves.toBe(
      "/dav-proxy/calendar",
    );
    await expect(getDAVProxyBase("contacts")).resolves.toBe(
      "/dav-proxy/contacts",
    );
  });

  it("defaults to panel when /api/info omits storage_locality", async () => {
    mockInfoResponse({ version: "phase-6" });
    await expect(getDAVProxyBase("calendar")).resolves.toBeNull();
  });

  it("defaults to panel when /api/info returns an unknown locality", async () => {
    mockInfoResponse({ version: "phase-6", storage_locality: "hybrid" });
    await expect(getDAVProxyBase("calendar")).resolves.toBeNull();
  });

  it("defaults to panel when /api/info returns malformed locality", async () => {
    mockInfoResponse({ version: "phase-6", storage_locality: 7 });
    await expect(getDAVProxyBase("calendar")).resolves.toBeNull();
  });

  it("caches the locality for the SPA lifetime", async () => {
    const spy = vi.fn(async () =>
      new Response(
        JSON.stringify({ version: "phase-6", storage_locality: "agent" }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );
    globalThis.fetch = spy;
    await loadDAVLocality();
    await loadDAVLocality();
    await getDAVProxyBase("calendar");
    expect(spy).toHaveBeenCalledTimes(1);
  });

  it("propagates a HTTP error so the caller can decide a fallback", async () => {
    mockInfoResponse({}, 500);
    await expect(loadDAVLocality()).rejects.toThrow(/HTTP 500/);
  });
});

describe("attachmentBlobBase", () => {
  it("returns null under panel locality", async () => {
    mockInfoResponse({ version: "phase-6", storage_locality: "panel" });
    await expect(attachmentBlobBase()).resolves.toBeNull();
  });

  it("returns /dav-proxy/blob under agent locality", async () => {
    mockInfoResponse({ version: "phase-6", storage_locality: "agent" });
    await expect(attachmentBlobBase()).resolves.toBe("/dav-proxy/blob");
  });

  it("defaults to panel when /api/info omits storage_locality", async () => {
    mockInfoResponse({ version: "phase-6" });
    await expect(attachmentBlobBase()).resolves.toBeNull();
  });
});
