import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../i18n", () => ({ default: { t: (key: string) => key } }));
const toast = vi.hoisted(() => ({ error: vi.fn() }));
vi.mock("sonner", () => ({ toast }));

import { createWebFileAPI, createWebPreferencesAPI } from "./web-api";
import { setSessionAccount } from "./csrf";
import { getPanelURL, getStoredSession } from "./web-session";

describe("cookie-scoped file API", () => {
  beforeEach(() => {
    vi.stubGlobal("document", { cookie: "phpanel_file-manager_csrf=file-token" });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
  });

  // deploy/combined builds the SPA with --base=/file-manager/ and serves it
  // there; the session cookie is scoped to that prefix, so every API call
  // must carry it.
  it("prefixes API calls with the base the SPA is served under", async () => {
    vi.stubEnv("BASE_URL", "/file-manager/");
    const fetchMock = vi.fn().mockImplementation(async () => new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal("window", { location: { href: "" } });
    const removeItem = vi.fn();
    vi.stubGlobal("sessionStorage", {
      getItem: () => JSON.stringify({ panelURL: "https://panel.example" }),
      removeItem,
    });

    await createWebFileAPI().getCapabilities();
    await createWebPreferencesAPI().getPreferences();
    await createWebFileAPI().disconnect();

    expect(fetchMock.mock.calls.map((call) => call[0])).toEqual([
      "/file-manager/api/files/capabilities",
      "/file-manager/api/preferences",
      "/file-manager/api/session/logout",
    ]);
    expect(removeItem).toHaveBeenCalledWith("phpanel-fm-session");
    expect(window.location.href).toBe("https://panel.example");
  });

  it("creates a file only under a free name, and saves over the open one", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response('{"error":"already_exists"}', { status: 409 }))
      .mockResolvedValueOnce(new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const api = createWebFileAPI();

    // The translation mock returns the key, which web-api shows as the code.
    await expect(api.createFile("/index.php")).rejects.toThrow("already_exists");
    await api.writeFile("/index.php", "saved");

    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toMatchObject({ path: "/index.php", create: true });
    expect(JSON.parse(fetchMock.mock.calls[1][1].body)).not.toHaveProperty("create");
  });

  it("keeps session IDs out of URLs and authenticates mutations with CSRF", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response("[]", { status: 200 }))
      .mockResolvedValueOnce(new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const api = createWebFileAPI();

    await api.listDirectory("/", false);
    await api.createDirectory("/example");

    expect(fetchMock.mock.calls[0][0]).toBe("/api/files/list?path=%2F&hidden=false");
    expect(fetchMock.mock.calls[1][0]).toBe("/api/files/mkdir");
    const init = fetchMock.mock.calls[1][1] as RequestInit;
    expect(init.credentials).toBe("include");
    expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("file-token");
  });

  // POST /api/files/move takes one {from, to} pair; the desktop build and the
  // clipboard paste move each file into the directory one by one. A bulk
  // {paths, to} body is rejected by the server as from_and_to_required.
  it("moves files into a directory with the server's from/to contract", async () => {
    const fetchMock = vi.fn().mockImplementation(async () => new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const api = createWebFileAPI();

    await api.moveFiles(["/docs/a.txt", "/docs/sub"], "/archive");
    await api.moveFiles(["/docs/b.txt"], "/");

    const moves = fetchMock.mock.calls.map(([url, init]) => [
      url,
      JSON.parse((init as RequestInit).body as string),
    ]);
    expect(moves).toEqual([
      ["/api/files/move", { from: "/docs/a.txt", to: "/archive/a.txt" }],
      ["/api/files/move", { from: "/docs/sub", to: "/archive/sub" }],
      ["/api/files/move", { from: "/docs/b.txt", to: "/b.txt" }],
    ]);
  });

  it("stops moving at the first failure", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response('{"error":"move failed"}', { status: 500 }))
      .mockResolvedValue(new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(createWebFileAPI().moveFiles(["/a", "/b"], "/dest")).rejects.toThrow();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("saves UTF-8 content as base64 without JSON expansion", async () => {
    const fetchMock = vi.fn().mockImplementation(async () => new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const content = "\u00e9\n\"\x01";

    await createWebFileAPI().writeFile("/file.txt", content);

    const body = JSON.parse(fetchMock.mock.calls[0][1].body as string);
    expect(body).toEqual({ path: "/file.txt", content: "w6kKIgE=", encoding: "base64" });
  });

  it("keeps a preview-sized save below the request cap", async () => {
    const fetchMock = vi.fn().mockImplementation(async () => new Response("{}", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const content = "\x01".repeat(16 << 20);

    await createWebFileAPI().writeFile("/file.txt", content);

    const encoded = fetchMock.mock.calls[0][1].body as string;
    expect(new TextEncoder().encode(encoded).length).toBeLessThan(32 << 20);
    const body = JSON.parse(encoded);
    expect(atob(body.content)).toBe(content);
  });

  it("discovers capabilities and forwards directory scan cancellation", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response('{"entries":[]}', { status: 200 }))
      .mockResolvedValueOnce(new Response('{"directory_usage":true}', { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const api = createWebFileAPI();
    const controller = new AbortController();

    await api.directoryUsage("/example", controller.signal);
    const capabilities = await api.getCapabilities();

    expect(fetchMock.mock.calls[0][0]).toBe(
      "/api/files/directory-usage?path=%2Fexample",
    );
    const usageInit = fetchMock.mock.calls[0][1] as RequestInit;
    expect(usageInit.signal).toBe(controller.signal);
    expect(fetchMock.mock.calls[1][0]).toBe("/api/files/capabilities");
    expect(capabilities.directory_usage).toBe(true);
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
    const api = createWebFileAPI();

    await expect(api.listDirectory("/", false)).rejects.toThrow("account_changed");
    await expect(api.writeFile("/index.php", "x")).rejects.toThrow("account_changed");
    await expect(api.disconnect()).rejects.toThrow("account_changed");

    for (const [, init] of fetchMock.mock.calls) {
      expect(new Headers(init.headers).get("X-Account-ID")).toBe("account-1");
    }
    expect(toast.error).toHaveBeenCalledTimes(3);
    expect(toast.error).toHaveBeenLastCalledWith("account_changed", { id: "account-changed", duration: Infinity });
    expect(location.href).toBe("/");
  });

  it("sends no account when the server reports none", async () => {
    vi.stubGlobal("document", { cookie: "" });
    const fetchMock = vi.fn().mockImplementation(async () => new Response("[]", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    setSessionAccount(undefined);

    await createWebFileAPI().listDirectory("/", false);

    expect(new Headers(fetchMock.mock.calls[0][1].headers).has("X-Account-ID")).toBe(false);
  });
});
