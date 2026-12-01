import { afterEach, describe, expect, it, vi } from "vitest";
import { impersonationHandoff } from "@phpanel/core-shared/lib/api/auth";
import {
  setOnRefresh,
  setOnUnauthorized,
  setTokenGetter,
  apiPost,
  apiGetBlob,
  apiErrorCode,
} from "@phpanel/core-shared/lib/api/client";

afterEach(() => {
  vi.restoreAllMocks();
  setTokenGetter(() => null);
  setOnRefresh(async () => false);
  setOnUnauthorized(() => {});
});

describe("auth API client", () => {
  it.each(["json", "blob"])("discards an old account's %s body after switching accounts", async (format) => {
    let currentUser = "first";
    setTokenGetter(() => `${currentUser}-access`, () => currentUser);
    const response = new Response("{}");
    let complete!: () => void;
    if (format === "json") {
      vi.spyOn(response, "text").mockImplementation(() => new Promise((resolve) => { complete = () => resolve("{}"); }));
    } else {
      vi.spyOn(response, "blob").mockImplementation(() => new Promise((resolve) => { complete = () => resolve(new Blob()); }));
    }
    vi.spyOn(globalThis, "fetch").mockResolvedValue(response);
    const pending = (format === "json" ? apiPost("/api/account/domains", {}) : apiGetBlob("/api/account/archive"))
      .catch((error: unknown) => error);
    await vi.waitFor(() => expect(complete).toBeDefined());
    currentUser = "second";
    complete();

    expect(await pending).toEqual(new Error("You are now signed in as a different user. Try again."));
  });

  it.each([200, 401])("rejects an old account's response (%s) after switching accounts", async (status) => {
    let currentUser = "first";
    const onRefresh = vi.fn(async () => true);
    const onUnauthorized = vi.fn();
    setTokenGetter(() => `${currentUser}-access`, () => currentUser);
    setOnRefresh(onRefresh);
    setOnUnauthorized(onUnauthorized);
    let respond!: (response: Response) => void;
    const fetchMock = vi.spyOn(globalThis, "fetch")
      .mockResolvedValue(new Response(JSON.stringify({ data: {} }), { status: 200 }))
      .mockImplementationOnce(() => new Promise((resolve) => { respond = resolve; }));
    const result = apiPost("/api/account/domains", {}).catch((error: unknown) => error);
    await vi.waitFor(() => expect(respond).toBeDefined());
    currentUser = "second";
    respond(new Response(JSON.stringify({ data: {} }), { status }));

    expect(await result).toEqual(new Error("You are now signed in as a different user. Try again."));
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(onRefresh).not.toHaveBeenCalled();
    expect(onUnauthorized).not.toHaveBeenCalled();
  });

  it("does not retry a write for another account after waiting for refresh", async () => {
    let currentUser = "first";
    setTokenGetter(() => `${currentUser}-access`, () => currentUser);
    setOnRefresh(async () => {
      currentUser = "second";
      return true;
    });
    const onUnauthorized = vi.fn();
    setOnUnauthorized(onUnauthorized);
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("{}", { status: 401 }));

    const result = await apiPost("/api/account/domains", {}).catch((error: unknown) => error);
    expect(result).toEqual(new Error("You are now signed in as a different user. Try again."));

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(onUnauthorized).not.toHaveBeenCalled();
  });

  it("does not turn a rejected handoff code into a session logout", async () => {
    const onRefresh = vi.fn(async () => false);
    const onUnauthorized = vi.fn();
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ error: "invalid_handoff_code" }), {
        status: 401,
        headers: { "Content-Type": "application/json" },
      }),
    );

    setTokenGetter(() => "existing-session-token");
    setOnRefresh(onRefresh);
    setOnUnauthorized(onUnauthorized);

    let caught: unknown;
    try {
      await impersonationHandoff("consumed");
    } catch (err) {
      caught = err;
    }
    expect(caught).toBeInstanceOf(Error);
    // Callers branch on the code; the message is a sentence, not the code.
    expect(apiErrorCode(caught)).toBe("invalid_handoff_code");
    expect((caught as Error).message).toBe(
      "This sign-in link has expired or was already used. Open the account again from the panel you came from.",
    );
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(onRefresh).not.toHaveBeenCalled();
    expect(onUnauthorized).not.toHaveBeenCalled();
  });

  it("does not turn a wrong 2FA code into a session logout", async () => {
    const onRefresh = vi.fn(async () => true);
    const onUnauthorized = vi.fn();
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ error: "invalid_2fa_code" }), { status: 401 }),
    );
    setTokenGetter(() => "existing-session-token");
    setOnRefresh(onRefresh);
    setOnUnauthorized(onUnauthorized);

    const error = await apiPost("/api/auth/2fa/disable", { code: "000000" }).catch((err: unknown) => err);

    expect(apiErrorCode(error)).toBe("invalid_2fa_code");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(onRefresh).not.toHaveBeenCalled();
    expect(onUnauthorized).not.toHaveBeenCalled();
  });
});
