import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createWebDNSAPI } from "./web-api";
import { getPanelURL, getStoredSession } from "./web-session";

describe("cookie-scoped DNS API", () => {
  beforeEach(() => {
    vi.stubGlobal("document", { cookie: "phpanel_dns-manager_csrf=dns-token" });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
  });

  // deploy/combined builds the SPA with --base=/dns-manager/ and serves it
  // there; the session cookie is scoped to that prefix, so every API call
  // must carry it.
  it("prefixes API calls with the base the SPA is served under", async () => {
    vi.stubEnv("BASE_URL", "/dns-manager/");
    const fetchMock = vi.fn().mockImplementation(async () => new Response("[]", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await createWebDNSAPI().listZones();

    expect(fetchMock.mock.calls.map((call) => call[0])).toEqual(["/dns-manager/api/zones"]);
  });

  it("keeps session IDs out of URLs and authenticates mutations with CSRF", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response("[]", { status: 200 }))
      .mockResolvedValueOnce(new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const api = createWebDNSAPI();

    await api.listZones();
    await api.createRecord("zone-1", { type: "A", name: "www", content: "192.0.2.1", ttl: 300 });

    expect(fetchMock.mock.calls[0][0]).toBe("/api/zones");
    expect(fetchMock.mock.calls[1][0]).toBe("/api/zones/zone-1/records");
    const init = fetchMock.mock.calls[1][1] as RequestInit;
    expect(init.credentials).toBe("include");
    expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("dns-token");
  });

  it("retains the return URL after session expiry", () => {
    const removeItem = vi.fn();
    vi.stubGlobal("sessionStorage", {
      getItem: () => JSON.stringify({ panelUrl: "https://panel.example", expiresAt: "2000-01-01T00:00:00Z" }),
      removeItem,
    });
    expect(getStoredSession()).toBeNull();
    expect(removeItem).not.toHaveBeenCalled();
    expect(getPanelURL()).toBe("https://panel.example");
  });
});
