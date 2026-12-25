import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../i18n", () => ({ default: { t: (key: string) => key } }));
const toast = vi.hoisted(() => ({ error: vi.fn() }));
vi.mock("sonner", () => ({ toast }));

import { createWebDatabaseAPI, createWebPreferencesAPI } from "./web-api";
import { setSessionAccount } from "./csrf";
import { getPanelURL, getStoredSession } from "./web-session";

describe("cookie-scoped database API", () => {
  beforeEach(() => {
    vi.stubGlobal("document", { cookie: "phpanel_db-manager_csrf=token%2Bvalue" });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
  });

  // deploy/combined builds the SPA with --base=/db-manager/ and serves it
  // there; the session cookie is scoped to that prefix, so every API call
  // must carry it.
  it("prefixes API calls with the base the SPA is served under", async () => {
    vi.stubEnv("BASE_URL", "/db-manager/");
    const fetchMock = vi.fn().mockImplementation(async () => new Response("[]", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await createWebDatabaseAPI().listDatabases();
    await createWebPreferencesAPI().getPreferences();

    expect(fetchMock.mock.calls.map((call) => call[0])).toEqual([
      "/db-manager/api/databases",
      "/db-manager/api/preferences",
    ]);
  });

  it("keeps session IDs out of URLs and authenticates mutations with CSRF", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response("[]", { status: 200 }))
      .mockResolvedValueOnce(new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const api = createWebDatabaseAPI();

    await api.listDatabases();
    await api.createDatabase("example", "utf8mb4", "utf8mb4_unicode_ci");

    expect(fetchMock.mock.calls[0][0]).toBe("/api/databases");
    expect(fetchMock.mock.calls[1][0]).toBe("/api/databases");
    const init = fetchMock.mock.calls[1][1] as RequestInit;
    expect(init.credentials).toBe("include");
    expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("token+value");
  });

  it("reads exports as text", async () => {
    vi.stubGlobal("fetch", vi.fn()
      .mockResolvedValueOnce(new Response("id,name\n1,Ada\n"))
      .mockResolvedValueOnce(new Response("INSERT INTO `users` VALUES (1);\n")));
    const api = createWebDatabaseAPI();

    expect(await api.exportTableCSV("shop", "users")).toBe("id,name\n1,Ada\n");
    expect(await api.exportTableSQL("shop", "users")).toBe("INSERT INTO `users` VALUES (1);\n");
  });

  it("retains the return URL after session expiry", () => {
    const removeItem = vi.fn();
    vi.stubGlobal("sessionStorage", {
      getItem: () => JSON.stringify({ panelURL: "https://panel.example", expiresAt: "2000-01-01T00:00:00Z" }),
      removeItem,
    });
    expect(getStoredSession()).toBeNull();
    expect(removeItem).not.toHaveBeenCalled();
    expect(getPanelURL()).toBe("https://panel.example");
  });
});

// The three managers share one session cookie per app and browser, so a second
// launch can point this page's cookie at another account.
describe("a page opened for one account", () => {
  afterEach(() => {
    setSessionAccount(undefined);
    vi.unstubAllGlobals();
    toast.error.mockClear();
  });

  it("names its account on reads and writes, and stays open when refused", async () => {
    vi.stubGlobal("document", { cookie: "" });
    const location = { href: "/" };
    vi.stubGlobal("window", { location });
    const fetchMock = vi.fn().mockImplementation(async () =>
      new Response('{"error":"account_changed"}', { status: 409 }));
    vi.stubGlobal("fetch", fetchMock);
    setSessionAccount("account-1");
    const api = createWebDatabaseAPI();

    await expect(api.listDatabases()).rejects.toThrow("accountChanged");
    await expect(api.dropTable("example", "posts")).rejects.toThrow("accountChanged");
    await expect(api.disconnect()).rejects.toThrow("accountChanged");

    for (const [, init] of fetchMock.mock.calls) {
      expect(new Headers(init.headers).get("X-Account-ID")).toBe("account-1");
    }
    expect(toast.error).toHaveBeenCalledTimes(3);
    expect(toast.error).toHaveBeenLastCalledWith("accountChanged", { id: "account-changed", duration: Infinity });
    expect(location.href).toBe("/");
  });

  it("sends no account when the server reports none", async () => {
    vi.stubGlobal("document", { cookie: "" });
    const fetchMock = vi.fn().mockImplementation(async () => new Response("[]", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    setSessionAccount(undefined);

    await createWebDatabaseAPI().listDatabases();

    expect(new Headers(fetchMock.mock.calls[0][1].headers).has("X-Account-ID")).toBe(false);
  });
});
