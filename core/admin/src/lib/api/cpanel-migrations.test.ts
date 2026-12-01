/**
 * cPanel migration API client tests.
 *
 * The owner and reseller surfaces are one factory with two base paths, so the
 * thing worth pinning is that each method lands on the route plan 2 exposed
 * under whichever base it was built with. A method pointed at the wrong base
 * would let a reseller's browser call the owner mount, which the server
 * refuses -- but only after the operator has filled in a whole wizard.
 */

import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";

import { createCpanelMigrationsApi } from "@phpanel/core-shared/lib/api/cpanel-migrations";
import i18n from "@phpanel/core-shared/i18n";

interface FetchCall {
  url: string;
  method: string;
  body?: string;
  rawBody?: BodyInit | null;
  headers?: HeadersInit;
}

let calls: FetchCall[] = [];

function stubFetch(payload: unknown = {}) {
  const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({
      url,
      method: init?.method ?? "GET",
      body: typeof init?.body === "string" ? init.body : undefined,
      rawBody: init?.body,
      headers: init?.headers,
    });
    const text = JSON.stringify({ data: payload });
    return {
      ok: true,
      status: 200,
      statusText: "OK",
      headers: new Headers(),
      text: async () => text,
      clone: () => ({ json: async () => JSON.parse(text) }),
    } as unknown as Response;
  });
  globalThis.fetch = fetchMock as unknown as typeof fetch;
}

beforeEach(() => {
  calls = [];
  stubFetch();
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("createCpanelMigrationsApi", () => {
  it.each(["/api/admin" as const, "/api/reseller" as const])("streams the raw range under %s", async (base) => {
    stubFetch({ offset: 8, total: 12 });
    const api = createCpanelMigrationsApi(base);
    const slice = new Blob(["data"]);
    await api.archiveOffset("id");
    await expect(api.uploadArchiveRange("id", slice, { start: 4, end: 8, total: 12 })).resolves.toEqual({ offset: 8, total: 12 });
    expect(calls.map((call) => `${call.method} ${call.url}`)).toEqual([
      `GET ${base}/cpanel-migrations/id/archive`,
      `POST ${base}/cpanel-migrations/id/archive`,
    ]);
    expect(calls[1].rawBody).toBe(slice);
    expect(new Headers(calls[1].headers).get("Content-Range")).toBe("bytes 4-7/12");
    expect(new Headers(calls[1].headers).get("Content-Type")).toBe("application/octet-stream");
  });

  it("does not fabricate archive progress from an empty response", async () => {
    stubFetch(null);
    const api = createCpanelMigrationsApi("/api/admin");
    await expect(api.archiveOffset("id")).rejects.toMatchObject({ message: expect.stringMatching(/offset/i) });
    await expect(api.uploadArchiveRange("id", new Blob(["data"]), { start: 0, end: 4, total: 4 })).rejects.toMatchObject({ message: expect.stringMatching(/acknowledge/i) });
  });

  it("reports an empty archive answer in the panel language", async () => {
    stubFetch(null);
    const api = createCpanelMigrationsApi("/api/admin");
    await i18n.changeLanguage("ro");
    try {
      await expect(api.archiveOffset("id")).rejects.toThrow(/^Panoul nu a comunicat/);
      await expect(api.uploadArchiveRange("id", new Blob(["data"]), { start: 0, end: 4, total: 4 })).rejects.toThrow(/^Panoul nu a confirmat/);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
  it.each([
    ["/api/admin" as const],
    ["/api/reseller" as const],
  ])("routes every method under %s", async (base) => {
    // No data, as the panel answers an empty list: list() walks pages of rows.
    stubFetch(null);
    const api = createCpanelMigrationsApi(base);
    const id = "8f1d6a2e-0000-4000-8000-000000000001";

    await api.probe({ source_host: "cpanel.example.com", source_username: "bob", source_token: "t" });
    await api.list();
    await api.get(id);
    await api.plan(id);
    await api.create({ source_kind: "remote" });
    await api.apply(id);
    await api.cancel(id);
    await api.credentials(id);
    await api.remove(id);

    expect(calls.map((c) => `${c.method} ${c.url.split("?")[0]}`)).toEqual([
      `POST ${base}/cpanel-migrations/probe`,
      `GET ${base}/cpanel-migrations`,
      `GET ${base}/cpanel-migrations/${id}`,
      `GET ${base}/cpanel-migrations/${id}/plan`,
      `POST ${base}/cpanel-migrations`,
      `POST ${base}/cpanel-migrations/${id}/apply`,
      `POST ${base}/cpanel-migrations/${id}/cancel`,
      `GET ${base}/cpanel-migrations/${id}/credentials`,
      `DELETE ${base}/cpanel-migrations/${id}`,
    ]);
  });

  // Lists come 25 rows a page; reading only the first hides every older job.
  it("reads every page when listing", async () => {
    const pages = [
      { data: [{ id: "a" }], meta: { page: 1, per_page: 1, total: 2 } },
      { data: [{ id: "b" }], meta: { page: 2, per_page: 1, total: 2 } },
    ];
    globalThis.fetch = vi.fn(async (url: string) => {
      const text = JSON.stringify(pages[calls.length]);
      calls.push({ url, method: "GET" });
      return {
        ok: true,
        status: 200,
        statusText: "OK",
        headers: new Headers(),
        text: async () => text,
        clone: () => ({ json: async () => JSON.parse(text) }),
      } as unknown as Response;
    }) as unknown as typeof fetch;

    const api = createCpanelMigrationsApi("/api/admin");
    await expect(api.list()).resolves.toEqual([{ id: "a" }, { id: "b" }]);
    expect(calls.map((call) => call.url)).toEqual([
      "/api/admin/cpanel-migrations?page=1&per_page=100",
      "/api/admin/cpanel-migrations?page=2&per_page=100",
    ]);
  });

  it("defaults to the first page", async () => {
    stubFetch(null);
    const api = createCpanelMigrationsApi("/api/admin");
    await api.list();
    expect(calls[0].url).toContain("page=1");
  });

  it("sends the source token in the probe body and never in the url", async () => {
    // The token is the source account's password in effect. A query string
    // reaches proxy logs and browser history; a body does not.
    const api = createCpanelMigrationsApi("/api/admin");
    await api.probe({
      source_host: "cpanel.example.test",
      source_username: "bob",
      source_token: "s3cret-token",
      source_port: 2083,
      insecure_skip_tls: false,
    });
    expect(calls[0].url).not.toContain("s3cret-token");
    expect(JSON.parse(calls[0].body ?? "{}")).toMatchObject({
      source_host: "cpanel.example.test",
      source_username: "bob",
      source_token: "s3cret-token",
      source_port: 2083,
      insecure_skip_tls: false,
    });
  });

  it("unwraps the envelope the panel wraps every response in", async () => {
    stubFetch([{ id: "one" }]);
    const api = createCpanelMigrationsApi("/api/reseller");
    await expect(api.list()).resolves.toEqual([{ id: "one" }]);
  });

  it("returns an empty list rather than undefined when the panel sends no data", async () => {
    // RespondList omits `data` entirely when there are no rows, and a page
    // that maps over undefined crashes instead of rendering its empty state.
    const fetchMock = vi.fn(async () => ({
      ok: true,
      status: 200,
      statusText: "OK",
      headers: new Headers(),
      text: async () => JSON.stringify({ meta: { page: 1, per_page: 25, total: 0 } }),
      clone: () => ({ json: async () => ({}) }),
    }) as unknown as Response);
    globalThis.fetch = fetchMock as unknown as typeof fetch;

    const api = createCpanelMigrationsApi("/api/admin");
    await expect(api.list()).resolves.toEqual([]);
  });
});

describe("error reporting", () => {
  it("carries the panel's error code, not just its prose", async () => {
    // A caller has to tell "already revealed" from "not ready yet". Matching
    // on the message would break the moment the panel is read in Romanian.
    const fetchMock = vi.fn(async () => ({
      ok: false,
      status: 410,
      statusText: "Gone",
      headers: new Headers(),
      text: async () => "",
      clone: () => ({ json: async () => ({ error: "credentials_already_revealed" }) }),
    }) as unknown as Response);
    globalThis.fetch = fetchMock as unknown as typeof fetch;

    const api = createCpanelMigrationsApi("/api/admin");
    await expect(api.credentials("id")).rejects.toMatchObject({
      code: "credentials_already_revealed",
      status: 410,
    });
  });

  it.each([
    ["seconds", () => "7", (after: number) => expect(after).toBe(7)],
    [
      "an HTTP date",
      () => new Date(Date.now() + 30_000).toUTCString(),
      (after: number) => {
        expect(after).toBeGreaterThan(28);
        expect(after).toBeLessThanOrEqual(30);
      },
    ],
  ])("carries a rate limit's Retry-After given as %s", async (_form, header, check) => {
    // The uploader waits out a refused slice. Without the server's own wait
    // it can only guess, and guessing short is another refusal.
    const fetchMock = vi.fn(async () => ({
      ok: false,
      status: 429,
      statusText: "Too Many Requests",
      headers: new Headers({ "Retry-After": header() }),
      text: async () => "",
      clone: () => ({ json: async () => ({ error: "rate limit exceeded" }) }),
    }) as unknown as Response);
    globalThis.fetch = fetchMock as unknown as typeof fetch;

    const api = createCpanelMigrationsApi("/api/admin");
    const err = await api
      .uploadArchiveRange("id", new Blob(["data"]), { start: 0, end: 4, total: 4 })
      .catch((e: unknown) => e);
    expect(err).toMatchObject({ status: 429 });
    check((err as { retryAfter: number }).retryAfter);
  });
});
