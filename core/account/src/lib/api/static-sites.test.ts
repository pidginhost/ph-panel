import { afterEach, expect, it, vi } from "vitest";
import { staticSites } from "./static-sites";

afterEach(() => vi.unstubAllGlobals());

it("confirms a deletion of versions, and an incomplete version, only when asked to", async () => {
  const request = vi.fn<typeof fetch>(async () => Response.json({ data: {} }));
  vi.stubGlobal("fetch", request);
  await staticSites.earlierVersions();
  await staticSites.keepEarlierVersions();
  await staticSites.deleteEarlierVersions();
  await staticSites.activate("d 1", "v1");
  await staticSites.activateIncomplete("d 1", "v1");

  const setting = "/api/account/static-revisions";
  const activate = "/api/account/domains/d%201/static-site/releases/v1/activate";
  expect(request.mock.calls.map(([url, init]) => [init?.method ?? "GET", url, init?.body && JSON.parse(String(init.body))])).toEqual([
    ["GET", setting, undefined],
    ["PUT", setting, { enabled: true }],
    ["PUT", setting, { enabled: false, delete_versions: true }],
    ["POST", activate, {}],
    ["POST", activate, { accept_incomplete: true }],
  ]);
});
