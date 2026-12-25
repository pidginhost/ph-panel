// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import App from "./App";

const setMode = vi.hoisted(() => vi.fn());
vi.mock("@phpanel/ui/theme", () => ({ useTheme: () => ({ setMode }) }));
vi.mock("./components/layout/AppShell", () => ({ AppShell: () => null }));

afterEach(() => vi.unstubAllGlobals());

it("uses the account it was opened for in every request that follows", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const fetchMock = vi.fn().mockImplementation(async (url: string) => new Response(
    url === "/api/session/me" ? JSON.stringify({ panel_url: "", account_id: "account-1" }) : "[]",
  ));
  vi.stubGlobal("fetch", fetchMock);

  const root = createRoot(document.createElement("div"));
  await act(async () => root.render(<App />));
  await vi.waitFor(() => expect(fetchMock.mock.calls.length).toBeGreaterThan(1));

  for (const [, init] of fetchMock.mock.calls.slice(1)) {
    expect(new Headers(init.headers).get("X-Account-ID")).toBe("account-1");
  }
  await act(async () => root.unmount());
});
