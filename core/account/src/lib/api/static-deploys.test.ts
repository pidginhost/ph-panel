import { afterEach, expect, it, vi } from "vitest";
import { uploadStaticDeploy } from "@phpanel/core-shared/lib/api/static-deploys";

const ticket = {
  id: "deploy",
  ticket: "one-time",
  upload_url: "/api/static-deploys/deploy",
  expires_at: "2030-01-01",
  limits: { archive_bytes: 512 * 2 ** 20, slice_bytes: 2, extracted_bytes: 2 ** 31, entries: 50000 },
};
const chunk = (received_bytes: number) => Response.json({ data: { received_bytes } });
const applied = () => Response.json({ data: { state: "applying" } });
const file = new File(["abc"], "site.zip");

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("resumes a lost reply at the accepted offset, hashing each byte once with the ticket only", async () => {
  const request = vi
    .fn()
    .mockRejectedValueOnce(new TypeError("disconnected"))
    .mockResolvedValueOnce(chunk(1))
    .mockResolvedValueOnce(chunk(3))
    .mockResolvedValueOnce(applied());
  vi.stubGlobal("fetch", request);
  const onProgress = vi.fn();
  expect(await uploadStaticDeploy(ticket, file, { onProgress })).toMatchObject({ state: "applying" });
  expect(request.mock.calls.map(([url, init]) => [url, init.method])).toEqual([
    [ticket.upload_url + "/archive", "PUT"],
    [ticket.upload_url, "GET"],
    [ticket.upload_url + "/archive", "PUT"],
    [ticket.upload_url + "/finish", "POST"],
  ]);
  for (const [, init] of request.mock.calls) {
    expect(new Headers(init.headers).get("Authorization")).toBe("Bearer one-time");
    expect(init).toMatchObject({ credentials: "omit", redirect: "error" });
  }
  expect(new Headers(request.mock.calls[2][1].headers).get("Content-Range")).toBe("bytes 1-2/3");
  expect(onProgress.mock.calls.map(([n]) => n)).toEqual([1, 3]);
  expect(JSON.parse(request.mock.calls[3][1].body).sha256).toBe(
    "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
  );
});

it("waits for Retry-After, reports every slice, and stops on an expired ticket", async () => {
  vi.useFakeTimers();
  const request = vi
    .fn()
    .mockResolvedValueOnce(
      Response.json({ error: "too_many_uploads" }, { status: 429, headers: { "Retry-After": "3" } }),
    )
    .mockResolvedValueOnce(chunk(2))
    .mockResolvedValueOnce(chunk(3))
    .mockResolvedValueOnce(Response.json({ error: "ticket_expired" }, { status: 401 }));
  vi.stubGlobal("fetch", request);
  const onProgress = vi.fn();
  const done = expect(uploadStaticDeploy(ticket, file, { onProgress })).rejects.toMatchObject({
    code: "ticket_expired",
  });
  await vi.advanceTimersByTimeAsync(2999);
  expect(request).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(1);
  await done;
  expect(request).toHaveBeenCalledTimes(4);
  expect(onProgress.mock.calls.map(([n]) => n)).toEqual([2, 3]);
});

it("reads at most 8 MiB from a 512 MiB archive before a cancelled upload", async () => {
  const controller = new AbortController();
  const slice = vi.fn(() => new Blob(["data"]));
  const large = { size: 512 * 2 ** 20, slice, arrayBuffer: vi.fn() } as unknown as File;
  vi.stubGlobal(
    "fetch",
    vi.fn(() => {
      controller.abort();
      throw controller.signal.reason;
    }),
  );
  await expect(
    uploadStaticDeploy({ ...ticket, limits: { ...ticket.limits, slice_bytes: 16 * 2 ** 20 } }, large, {
      signal: controller.signal,
    }),
  ).rejects.toMatchObject({ name: "AbortError" });
  expect(slice).toHaveBeenCalledWith(0, 8 * 2 ** 20);
  expect(large.arrayBuffer).not.toHaveBeenCalled();
});
