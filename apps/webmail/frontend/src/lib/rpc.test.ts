import { deferred } from "@/test/deferred";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// The module remembers the session of its tab, so every test loads its own.
let { call, ref, rpc, RpcError } = await import("./rpc");

function mockFetchOnce(body: unknown, init: ResponseInit = { status: 200 }): void {
  vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
    new Response(typeof body === "string" ? body : JSON.stringify(body), {
      status: init.status ?? 200,
      headers: { "Content-Type": "application/json", ...(init.headers ?? {}) },
    }),
  );
}

async function freshRpcModule() {
  vi.resetModules();
  return import("./rpc");
}

type JsdomVirtualConsole = {
  emit: (event: string | symbol, ...args: unknown[]) => boolean;
};

function captureJsdomNavigationErrors(): unknown[][] {
  // Vitest exposes the environment's JSDOM instance as the `jsdom` global.
  const virtualConsole = (globalThis as unknown as {
    jsdom?: { virtualConsole?: JsdomVirtualConsole };
  }).jsdom?.virtualConsole;
  if (!virtualConsole) {
    throw new Error("jsdom virtual console is unavailable");
  }
  const originalEmit = virtualConsole.emit.bind(virtualConsole);
  const errors: unknown[][] = [];
  vi.spyOn(virtualConsole, "emit").mockImplementation((event, ...args) => {
    const first = args[0];
    const message = first instanceof Error ? first.message : String(first);
    if (
      event === "jsdomError" &&
      message.includes("Not implemented: navigation to another Document")
    ) {
      errors.push(args);
      return false;
    }
    return originalEmit(event, ...args);
  });
  return errors;
}

beforeEach(async () => {
  window.history.replaceState({}, "", "/inbox");
  ({ call, ref, rpc, RpcError } = await freshRpcModule());
  document.cookie = "phpanel_webmail_csrf=tok; Path=/";
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("rpc batch", () => {
  it("posts JMAP envelope with CSRF and returns method_responses", async () => {
    const spy = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(
        JSON.stringify({
          method_responses: [["Mailbox/get", { list: [] }, "0"]],
          session_state: "S",
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );
    const out = await rpc([["Mailbox/get", {}, "0"]]);
    expect(out).toEqual([["Mailbox/get", { list: [] }, "0"]]);

    expect(spy).toHaveBeenCalledTimes(1);
    const [url, init] = spy.mock.calls[0]!;
    expect(url).toBe("/api/rpc");
    const headers = init?.headers as Record<string, string>;
    expect(headers["X-CSRF-Token"]).toBe("tok");
    expect(headers["Content-Type"]).toBe("application/json");
    const sentBody = JSON.parse(String(init?.body));
    expect(sentBody.using).toEqual(["urn:phpanel:webmail:core"]);
    expect(sentBody.method_calls).toEqual([["Mailbox/get", {}, "0"]]);
  });

  it("throws RpcError('auth', 'unauthorized') on 401 without redirecting from login", async () => {
    window.history.pushState({}, "", "/login");
    const navigationErrors = captureJsdomNavigationErrors();
    mockFetchOnce("", { status: 401 });
    await expect(rpc([["Email/get", {}, "0"]])).rejects.toMatchObject({
      name: "RpcError",
      method: "auth",
      detail: "unauthorized",
      status: 401,
    });
    expect(navigationErrors).toHaveLength(0);
  });

  it("redirects once on 401 and clears the latch once login is reached", async () => {
    const { rpc } = await freshRpcModule();
    const navigationErrors = captureJsdomNavigationErrors();

    window.history.pushState({}, "", "/inbox");
    mockFetchOnce("", { status: 401 });
    await expect(rpc([["Email/get", {}, "0"]])).rejects.toMatchObject({
      method: "auth",
      status: 401,
    });
    expect(navigationErrors).toHaveLength(1);

    window.history.pushState({}, "", "/login");
    mockFetchOnce("", { status: 401 });
    await expect(rpc([["Session/login", {}, "1"]])).rejects.toMatchObject({
      method: "auth",
      status: 401,
    });
    expect(navigationErrors).toHaveLength(1);

    window.history.pushState({}, "", "/inbox");
    mockFetchOnce("", { status: 401 });
    await expect(rpc([["Mailbox/get", {}, "2"]])).rejects.toMatchObject({
      method: "auth",
      status: 401,
    });
    expect(navigationErrors).toHaveLength(2);
  });

  it("reloads instead of calling once another login replaced the session", async () => {
    window.history.pushState({}, "", "/compose/draft-1");
    const errors = captureJsdomNavigationErrors();
    const spy = vi
      .spyOn(globalThis, "fetch")
      .mockImplementation(async () =>
        new Response(JSON.stringify({ method_responses: [] })),
      );
    await rpc([["Session/me", {}, "0"]]);
    document.cookie = "phpanel_webmail_csrf=other; Path=/";
    await expect(rpc([["Draft/set", {}, "0"]])).rejects.toThrow(/session/i);
    expect(spy).toHaveBeenCalledTimes(1);
    expect(errors).toHaveLength(1);
  });

  it("accepts the new session after a login in this tab", async () => {
    const spy = vi.spyOn(globalThis, "fetch").mockImplementation(async (_, init) => {
      const [[method]] = JSON.parse(String(init?.body)).method_calls;
      if (method === "Session/login") {
        document.cookie = "phpanel_webmail_csrf=mine; Path=/";
      }
      return Response.json({ method_responses: [[method, {}, "0"]] });
    });
    await rpc([["Session/me", {}, "0"]]);
    document.cookie = "phpanel_webmail_csrf=other; Path=/";
    await rpc([["Session/login", {}, "0"]]);
    await rpc([["Mailbox/get", {}, "0"]]);
    expect(spy).toHaveBeenCalledTimes(3);
  });

  it("primes csrf on cold load: empty header first, then the re-minted token", async () => {
    // Deep-link hard refresh: the csrf cookie is gone, so the first
    // Session/me request goes out with an empty X-CSRF-Token. The
    // backend's Session/me re-mints the readable cookie; because
    // readCsrfToken reads document.cookie on demand, the next call in
    // the same page load carries it. We simulate the Set-Cookie by
    // writing the cookie between the two calls.
    document.cookie =
      "phpanel_webmail_csrf=; Path=/; expires=Thu, 01 Jan 1970 00:00:00 GMT";

    const first = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify({ method_responses: [["Session/me", {}, "0"]] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await rpc([["Session/me", {}, "0"]]);
    const firstHeaders = first.mock.calls[0]![1]!.headers as Record<string, string>;
    expect(firstHeaders["X-CSRF-Token"]).toBe("");

    // Backend re-issued the cookie on the Session/me response.
    document.cookie = "phpanel_webmail_csrf=reminted-token; Path=/";

    const second = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify({ method_responses: [["Mailbox/get", {}, "0"]] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await rpc([["Mailbox/get", {}, "0"]]);
    const secondHeaders = second.mock.calls.at(-1)![1]!.headers as Record<string, string>;
    expect(secondHeaders["X-CSRF-Token"]).toBe("reminted-token");
  });

  it("throws when method_responses is missing", async () => {
    mockFetchOnce({ session_state: "S" });
    await expect(rpc([["Email/get", {}, "0"]])).rejects.toBeInstanceOf(RpcError);
  });

  // Regression: the server answers HTTP 200 and puts per-method
  // failures in the args slot. rpc() used to hand those straight back as
  // data, so useFolderList's `body?.list ?? []` turned a 500 into an
  // empty folder list that TanStack cached as a SUCCESS for five
  // minutes -- a blank sidebar with no error and no retry.
  it("throws on a method-level problem in the batch", async () => {
    mockFetchOnce({
      method_responses: [
        [
          "Mailbox/get",
          {
            type: "urn:phpanel:webmail:problem:internalError",
            title: "could not read mailbox state",
            status: 500,
          },
          "0",
        ],
      ],
    });
    await expect(rpc([["Mailbox/get", {}, "0"]])).rejects.toMatchObject({
      name: "RpcError",
      method: "Mailbox/get",
      detail: "could not read mailbox state",
      status: 500,
    });
  });

  it("throws when any call in a multi-call batch fails", async () => {
    mockFetchOnce({
      method_responses: [
        ["Email/query", { ids: ["e1"] }, "0"],
        [
          "Email/get",
          {
            type: "urn:phpanel:webmail:problem:backReference",
            title: "back-reference resolution failed",
          },
          "1",
        ],
      ],
    });
    await expect(
      rpc([
        ["Email/query", {}, "0"],
        ["Email/get", {}, "1"],
      ]),
    ).rejects.toMatchObject({ name: "RpcError", method: "Email/get" });
  });

  it("returns responses untouched when every call succeeds", async () => {
    mockFetchOnce({
      method_responses: [["Mailbox/get", { list: [{ id: "mbox-1" }] }, "0"]],
    });
    const out = await rpc([["Mailbox/get", {}, "0"]]);
    expect(out).toEqual([["Mailbox/get", { list: [{ id: "mbox-1" }] }, "0"]]);
  });

  it("throws on non-2xx with HTTP status", async () => {
    mockFetchOnce("boom", { status: 500 });
    await expect(rpc([["Email/get", {}, "0"]])).rejects.toMatchObject({
      method: "http",
    });
  });
});

describe("call", () => {
  it("returns the single response body matching the id", async () => {
    mockFetchOnce({
      method_responses: [["Email/get", { list: [{ id: "a" }] }, "0"]],
    });
    const body = await call<{ list: { id: string }[] }>("Email/get", {}, "0");
    expect(body.list[0]?.id).toBe("a");
  });

  it("surfaces method-level error envelopes", async () => {
    mockFetchOnce({
      method_responses: [["Email/get", { type: "error", detail: "no" }, "0"]],
    });
    await expect(call("Email/get")).rejects.toBeInstanceOf(RpcError);
  });

  it("surfaces RFC 7807 method-level problems", async () => {
    const redirects = captureJsdomNavigationErrors();
    mockFetchOnce({
      method_responses: [
        [
          "Session/me",
          {
            type: "urn:phpanel:webmail:problem:unauthenticated",
            title: "unauthenticated",
            status: 401,
            detail: "request has no active webmail session",
          },
          "0",
        ],
      ],
    });

    await expect(call("Session/me")).rejects.toMatchObject({
      method: "Session/me",
      detail: "request has no active webmail session",
      status: 401,
      problemType: "urn:phpanel:webmail:problem:unauthenticated",
    });
    expect(redirects).toHaveLength(1);
  });

  it("throws RpcError when id is not echoed back", async () => {
    mockFetchOnce({
      method_responses: [["Email/get", {}, "9"]],
    });
    await expect(call("Email/get", {}, "0")).rejects.toMatchObject({
      method: "Email/get",
      detail: "no response",
    });
  });
});

describe("ref", () => {
  it("returns just #id with no path", () => {
    expect(ref("0")).toBe("#0");
  });
  it("joins a single path segment", () => {
    expect(ref("0", "ids")).toBe("#0/ids");
  });
  it("joins multiple path segments", () => {
    expect(ref("0", "list", "2", "thread_id")).toBe("#0/list/2/thread_id");
  });
});

describe("mailbox session boundaries", () => {
  function respond(name: string, body: unknown) {
    mockFetchOnce({ method_responses: [[name, body, "0"]] });
  }

  it("remembers a session across a gap in the readable cookie", async () => {
    const redirects = captureJsdomNavigationErrors();
    window.history.pushState({}, "", "/compose");
    respond("Session/me", { csrf_token: "tok" });
    await call("Session/me");
    document.cookie = "phpanel_webmail_csrf=; Max-Age=0; Path=/";
    respond("Session/me", {});
    await call("Session/me");
    document.cookie = "phpanel_webmail_csrf=other; Path=/";
    respond("Draft/set", {});
    await expect(call("Draft/set")).rejects.toThrow(/session/i);
    await expect(call("Draft/set")).rejects.toThrow(/session/i);
    expect(redirects).toHaveLength(1);
    expect(fetch).toHaveBeenCalledTimes(2);
  });

  it("binds the tab to the cold load response before the next request", async () => {
    captureJsdomNavigationErrors();
    document.cookie = "phpanel_webmail_csrf=; Max-Age=0; Path=/";
    respond("Session/me", { csrf_token: "first" });
    await call("Session/me");
    document.cookie = "phpanel_webmail_csrf=other; Path=/";
    respond("Mailbox/get", {});
    await expect(call("Mailbox/get")).rejects.toThrow(/session/i);
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it("does not adopt another tab's session after failed login", async () => {
    window.history.pushState({}, "", "/login");
    const redirects = captureJsdomNavigationErrors();
    respond("Session/me", {});
    await call("Session/me");
    document.cookie = "phpanel_webmail_csrf=other; Path=/";
    respond("Session/login", { type: "error", detail: "failed" });
    await expect(call("Session/login")).rejects.toThrow("failed");
    respond("Draft/set", {});
    await expect(call("Draft/set")).rejects.toThrow(/session/i);
    expect(redirects).toHaveLength(0);
  });

  it("rejects a response from before a successful login", async () => {
    const old = deferred<Response>();
    vi.spyOn(globalThis, "fetch").mockReturnValueOnce(old.promise);
    const pending = call("Email/get");
    document.cookie = "phpanel_webmail_csrf=other; Path=/";
    respond("Session/login", { csrf_token: "other" });
    await call("Session/login");
    old.resolve(Response.json({ method_responses: [["Email/get", {}, "0"]] }));
    await expect(pending).rejects.toThrow(/session/i);
  });
});

it("recovers a lost cookie on the login screen without repeated login attempts", async () => {
  window.history.pushState({}, "", "/login");
  document.cookie = "phpanel_webmail_csrf=; Max-Age=0; Path=/";
  const spy = vi.spyOn(globalThis, "fetch").mockImplementation(async (_, init) => {
    const [[method]] = JSON.parse(String(init?.body)).method_calls;
    const token = (init?.headers as Record<string, string>)["X-CSRF-Token"];
    if (method === "Session/login" && !token) {
      return new Response(null, { status: 403 });
    }
    const current = method === "Session/me" ? "restored" : "new";
    document.cookie = `phpanel_webmail_csrf=${current}; Path=/`;
    return Response.json({ method_responses: [[method, { csrf_token: current }, "0"]] });
  });
  await expect(call("Session/login")).resolves.toMatchObject({ csrf_token: "new" });
  expect(spy.mock.calls.length).toBeLessThanOrEqual(3);
});

it("does not accept an unrelated successful response as a login", async () => {
  captureJsdomNavigationErrors();
  mockFetchOnce({ method_responses: [["Session/me", {}, "0"]] });
  await call("Session/me");
  document.cookie = "phpanel_webmail_csrf=other; Path=/";
  mockFetchOnce({ method_responses: [] });
  await expect(call("Session/login")).rejects.toThrow("no response");
  mockFetchOnce({ method_responses: [["Draft/set", {}, "0"]] });
  await expect(call("Draft/set")).rejects.toThrow(/session/i);
});

it("restores the same session before sending an attachment", async () => {
  const { uploadCsrfToken } = await import("./rpc");
  mockFetchOnce({ method_responses: [["Session/me", { csrf_token: "tok" }, "0"]] });
  await call("Session/me");
  document.cookie = "phpanel_webmail_csrf=; Max-Age=0; Path=/";
  vi.spyOn(globalThis, "fetch").mockImplementationOnce(async () => {
    document.cookie = "phpanel_webmail_csrf=tok; Path=/";
    return Response.json({ method_responses: [["Session/me", { csrf_token: "tok" }, "0"]] });
  });
  await expect(uploadCsrfToken()).resolves.toBe("tok");
  expect(fetch).toHaveBeenCalledTimes(2);
  document.cookie = "phpanel_webmail_csrf=other; Path=/";
  captureJsdomNavigationErrors();
  await expect(uploadCsrfToken()).rejects.toThrow(/session/i);
});

it("recovers a stale readable cookie before login", async () => {
  window.history.pushState({}, "", "/login");
  const spy = vi.spyOn(globalThis, "fetch").mockImplementation(async (_, init) => {
    const [[method]] = JSON.parse(String(init?.body)).method_calls;
    const token = (init?.headers as Record<string, string>)["X-CSRF-Token"];
    if (method === "Session/login" && token !== "restored") {
      return new Response(null, { status: 403 });
    }
    const current = method === "Session/me" ? "restored" : "new";
    document.cookie = `phpanel_webmail_csrf=${current}; Path=/`;
    return Response.json({ method_responses: [[method, { csrf_token: current }, "0"]] });
  });
  await expect(call("Session/login")).resolves.toMatchObject({ csrf_token: "new" });
  expect(spy).toHaveBeenCalledTimes(3);
});
