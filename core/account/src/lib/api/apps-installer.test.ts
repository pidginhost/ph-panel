import { afterEach, describe, expect, it, vi } from "vitest";
import { setTokenGetter } from "@phpanel/core-shared/lib/api/client";
import { apps_installer } from "./account";

afterEach(() => {
  vi.restoreAllMocks();
  setTokenGetter(() => null);
});

describe("apps_installer.uninstallApp", () => {
  function requested(fetchMock: ReturnType<typeof vi.spyOn>) {
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    return { url, method: init.method };
  }

  it("asks for a normal uninstall by default", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ data: { status: "uninstalled" } }), { status: 200 }),
    );
    await apps_installer.uninstallApp("domain-1", "install-1");
    expect(requested(fetchMock)).toEqual({ url: "/api/account/domains/domain-1/apps/installs/install-1", method: "DELETE" });
  });

  it("asks the server to keep the files only when told to", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ data: { status: "uninstalled" } }), { status: 200 }),
    );
    await apps_installer.uninstallApp("domain-1", "install-1", { keepFiles: true });
    expect(requested(fetchMock)).toEqual({
      url: "/api/account/domains/domain-1/apps/installs/install-1?keep_files=true",
      method: "DELETE",
    });
  });
});
