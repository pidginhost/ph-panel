import { expect, it, vi } from "vitest";

it("only caches the public shell and static assets", async () => {
  const handlers = new Map<string, (event: Partial<FetchEvent>) => void>();
  vi.stubGlobal("self", {
    location: window.location,
    addEventListener: (type: string, handler: (event: Partial<FetchEvent>) => void) =>
      handlers.set(type, handler),
  });
  vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 404 })));
  try {
    await import("./sw");
    const handle = handlers.get("fetch")!;
    const respondWith = vi.fn();
    for (const path of ["/dav-proxy/blob/file", "/dav/calendar/", "/api/blob/file", "/search?q=mail"]) {
      handle({ request: new Request(new URL(path, window.location.origin)), respondWith });
    }
    expect(respondWith).not.toHaveBeenCalled();
    handle({ request: new Request(new URL("/assets/app.js", window.location.origin)), respondWith });
    expect(respondWith).toHaveBeenCalledTimes(1);
  } finally {
    vi.unstubAllGlobals();
  }
});
