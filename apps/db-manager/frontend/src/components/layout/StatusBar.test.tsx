// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { StatusBar } from "./StatusBar";

const bridge = vi.hoisted(() => ({
  on: vi.fn(),
  version: "dev",
  ready: null as Promise<{ Events: { On: ReturnType<typeof vi.fn> } }> | null,
}));

vi.mock("../../lib/runtime", () => ({
  isDesktop: true,
  callService: () => Promise.resolve(bridge.version),
  get wails() { return bridge.ready; },
}));
vi.mock("../../stores/connection.store", () => ({
  useConnectionStore: () => ({ connected: false }),
}));
vi.mock("../../stores/database.store", () => ({
  useDatabaseStore: () => ({ selectedDatabase: null }),
}));
vi.mock("../../stores/table.store", () => ({
  useTableStore: () => ({ activeTable: null }),
}));

describe("desktop progress subscription", () => {
  let host: HTMLDivElement;
  let root: Root;
  let resolveRuntime: (runtime: { Events: { On: typeof bridge.on } }) => void;
  const unsubscribe = vi.fn();

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    bridge.on.mockReset().mockReturnValue(unsubscribe);
    unsubscribe.mockReset();
    bridge.ready = new Promise((resolve) => { resolveRuntime = resolve; });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  });

  it("registers only the live StrictMode effect and unsubscribes on unmount", async () => {
    await act(async () => root.render(<StrictMode><StatusBar /></StrictMode>));
    await act(async () => resolveRuntime({ Events: { On: bridge.on } }));

    expect(bridge.on).toHaveBeenCalledExactlyOnceWith("db:progress", expect.any(Function));
    await act(async () => root.render(null));
    expect(unsubscribe).toHaveBeenCalledOnce();
  });

  it("does not subscribe when the runtime loads after unmount", async () => {
    await act(async () => root.render(<StatusBar />));
    await act(async () => root.render(null));
    await act(async () => resolveRuntime({ Events: { On: bridge.on } }));

    expect(bridge.on).not.toHaveBeenCalled();
  });

  it("shows a tag build version with a single v", async () => {
    bridge.version = "v1.0.0";
    await act(async () => root.render(<StatusBar />));
    expect(host.textContent).toContain("v1.0.0");
    expect(host.textContent).not.toContain("vv");
    bridge.version = "dev";
  });
});
