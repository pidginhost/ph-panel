import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, apiErrorCode, apiPost, fetchAllPages, setTokenGetter } from "@phpanel/core-shared/lib/api/client";
import i18n from "@phpanel/core-shared/i18n";

afterEach(() => {
  vi.restoreAllMocks();
  setTokenGetter(() => null);
});

describe("API error detail", () => {
  it("keeps the code and shows the server's detail after the message", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ error: "git_create_failed", detail: "fatal: repository not found" }), { status: 422 }),
    );
    const error = await apiPost("/api/account/git/repositories", {}).catch((err: unknown) => err);

    expect(error).toBeInstanceOf(ApiError);
    expect((error as ApiError).code).toBe("git_create_failed");
    expect(apiErrorCode(error)).toBe("git_create_failed");
    expect((error as ApiError).status).toBe(422);
    expect((error as ApiError).message).toBe("Could not create the repository: fatal: repository not found");
  });

  it("shows only the message when there is no detail", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ error: "git_create_failed" }), { status: 422 }),
    );
    const error = await apiPost("/api/account/git/repositories", {}).catch((err: unknown) => err);

    expect((error as ApiError).code).toBe("git_create_failed");
    expect((error as ApiError).message).toBe("Could not create the repository");
  });

  it.each(["", null, 42, { reason: "not found" }])("ignores invalid detail %j", async (detail) => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ error: "git_create_failed", detail }), { status: 422 }),
    );
    const error = await apiPost("/api/account/git/repositories", {}).catch((err: unknown) => err);

    expect(apiErrorCode(error)).toBe("git_create_failed");
    expect((error as ApiError).message).toBe("Could not create the repository");
  });

  it.each([false, true])("discards a previous account's error after reading its body (invalid JSON: %s)", async (invalidJSON) => {
    let currentUser = "first";
    setTokenGetter(() => `${currentUser}-access`, () => currentUser);
    const response = new Response(null, { status: 422 });
    const body = response.clone();
    vi.spyOn(response, "clone").mockReturnValue(body);
    let complete!: () => void;
    vi.spyOn(body, "json").mockImplementation(() => new Promise((resolve, reject) => {
      complete = () => invalidJSON
        ? reject(new SyntaxError("Invalid JSON"))
        : resolve({ error: "git_create_failed", detail: "fatal: private repository not found" });
    }));
    vi.spyOn(globalThis, "fetch").mockResolvedValue(response);
    const pending = apiPost("/api/account/git/repositories", {}).catch((err: unknown) => err);
    await vi.waitFor(() => expect(complete).toBeDefined());
    currentUser = "second";
    complete();

    expect(await pending).toEqual(new Error("You are now signed in as a different user. Try again."));
  });
});

describe("API error codes that carry a colon", () => {
  // i18next reads a colon as a namespace separator unless told otherwise.
  it.each([
    ["invalid_ip: 300.1.1.1", "Not a valid IP address: 300.1.1.1"],
    ["invalid_ip: 2001:db8::zz", "Not a valid IP address: 2001:db8::zz"],
    ["exceeds_cap:memory_limit", "The value is above the maximum allowed for this setting: memory_limit"],
    ["name: must start with a letter; username: required", "name: must start with a letter; username: required"],
    ["dnssec_update_rejected: zone is not served here", "The node refused the DNSSEC change: zone is not served here"],
    ["dnssec_status_failed: rpc error: code = Unavailable", "Could not read the DNSSEC status from the node: rpc error: code = Unavailable"],
    ["dns_promote_rejected: zone is managed by the DNS cluster", "The node refused to promote the zone: zone is managed by the DNS cluster"],
    ["agent_dial_failed: dial tcp 10.0.0.5:9443: i/o timeout", "Could not reach the hosting server: dial tcp 10.0.0.5:9443: i/o timeout"],
    // A code with no translation still shows what the server said.
    ["zone_frobnicate_failed: disk full", "zone_frobnicate_failed: disk full"],
  ])("shows %s in full", async (code, message) => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify({ error: code }), { status: 422 }));
    const error = await apiPost("/api/account/databases", {}).catch((err: unknown) => err);

    expect(apiErrorCode(error)).toBe(code);
    expect((error as ApiError).message).toBe(message);
  });
});

describe("API errors without a JSON body", () => {
  // HTTP/2 responses have no reason phrase, so a proxy's plain-text error
  // arrives with an empty statusText.
  it.each([413, 502, 504])("names the status of a plain-text %i", async (status) => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response("<html>Bad Gateway</html>", { status, statusText: "" }),
    );
    const error = await apiPost("/api/account/files", {}).catch((err: unknown) => err);

    expect(error).toBeInstanceOf(ApiError);
    expect((error as ApiError).status).toBe(status);
    expect((error as ApiError).message).toBe(`Request failed (HTTP ${status})`);
  });

  it("keeps the reason phrase when the server sends one", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response("down", { status: 503, statusText: "Service Unavailable" }),
    );
    const error = await apiPost("/api/account/files", {}).catch((err: unknown) => err);

    expect((error as ApiError).message).toBe("Service Unavailable");
  });
});

describe("fetchAllPages", () => {
  it("rejects a later page failure without returning partial rows", async () => {
    const error = new Error("Remaining rows unavailable");
    const load = vi.fn()
      .mockResolvedValueOnce({ data: ["first"], meta: { page: 1, per_page: 1, total: 3 } })
      .mockRejectedValueOnce(error);

    await expect(fetchAllPages(load)).rejects.toBe(error);
    expect(load.mock.calls).toEqual([[1], [2]]);
  });

  it("stops before loading if the caller has already left", async () => {
    const controller = new AbortController();
    controller.abort();
    const load = vi.fn();

    await expect(fetchAllPages(load, controller.signal)).rejects.toMatchObject({ name: "AbortError" });
    expect(load).not.toHaveBeenCalled();
  });

  it("stops after the pending page if the caller leaves", async () => {
    const controller = new AbortController();
    const load = vi.fn(async (page: number) => {
      controller.abort();
      return { data: [page], meta: { page, per_page: 1, total: 3 } };
    });

    await expect(fetchAllPages(load, controller.signal)).rejects.toMatchObject({ name: "AbortError" });
    expect(load.mock.calls).toEqual([[1]]);
  });

  it("discards the whole list when the signed-in user changes between pages", async () => {
    let currentUser = "first";
    setTokenGetter(() => null, () => currentUser);
    const load = vi.fn(async (page: number) => {
      // A session switch can run after a request's own user check.
      queueMicrotask(() => { currentUser = "second"; });
      return { data: [page], meta: { page, per_page: 1, total: 3 } };
    });

    await expect(fetchAllPages(load)).rejects.toEqual(new Error("You are now signed in as a different user. Try again."));
    expect(load.mock.calls).toEqual([[1]]);
  });

  it("reads every page until the total is reached", async () => {
    const load = vi.fn(async (page: number) => ({
      data: page < 3 ? [page * 10 + 1, page * 10 + 2] : [31],
      meta: { page, per_page: 2, total: 5 },
    }));

    expect(await fetchAllPages(load)).toEqual([11, 12, 21, 22, 31]);
    expect(load.mock.calls.map(([page]) => page)).toEqual([1, 2, 3]);
  });

  it("stops on a response without pagination or with an empty page", async () => {
    expect(await fetchAllPages(async () => ({ data: ["only"] }))).toEqual(["only"]);
    const load = vi.fn(async (page: number) => ({
      data: page === 1 ? ["a"] : [],
      meta: { page, per_page: 1, total: 10 },
    }));
    expect(await fetchAllPages(load)).toEqual(["a"]);
    expect(load).toHaveBeenCalledTimes(2);
  });
});

describe("migration and archive upload codes", () => {
  it.each([
    ["plan_not_assignable", "You can only use a plan you created. Choose one of your own plans."],
    ["node_not_allowed", "You cannot place accounts on this server. Choose another server or let the panel pick one."],
    ["archive_upload_busy", "The previous part of this archive is still being saved. Wait a moment, then resume the upload."],
    ["archive_total_mismatch", "This file is not the same size as the archive already partly uploaded. Select the original archive."],
    ["archive_upload_not_accepted", "This migration is not waiting for an archive. Go back to the list to see where it stands."],
    ["archive_range_length_mismatch", "Part of the archive did not arrive whole. Resume the upload."],
    ["invalid_content_range", "The server could not read which part of the archive was sent. Reload the page and resume the upload."],
    ["archive_upload_failed", "The server could not save this part of the archive. Resume the upload."],
  ])("explains %s in both languages", async (code, message) => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify({ error: code }), { status: 409 }));
    const error = await apiPost("/api/admin/cpanel-migrations", {}).catch((err: unknown) => err);

    expect(apiErrorCode(error)).toBe(code);
    expect((error as ApiError).message).toBe(message);
    expect(i18n.exists(`errors.${code}`, { lng: "ro", fallbackLng: [] })).toBe(true);
  });
});
