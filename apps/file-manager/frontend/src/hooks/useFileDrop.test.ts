import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { EffectCallback } from "react";
import type { StateCreator } from "zustand";
import { toast } from "sonner";
import { initWebSession } from "../lib/client";
import type { FileInfo } from "../lib/types";
import { useConnectionStore } from "../stores/connection.store";
import { useDropStore } from "../stores/drop.store";
import { useFileStore } from "../stores/file.store";
import { useFileDrop } from "./useFileDrop";

const effects = vi.hoisted(() => [] as EffectCallback[]);

// Run browser handlers with vanilla stores instead of React subscriptions.
// Store actions and the transport stay real so a refresh must replace files.
vi.mock("zustand", async () => {
  const { createStore } = await import("zustand/vanilla");
  const create = <T,>(initializer: StateCreator<T>) => {
    const store = createStore(initializer);
    return Object.assign((select: (state: T) => unknown) => select(store.getState()), store);
  };
  return {
    create: <T,>(initializer?: StateCreator<T>) => initializer ? create(initializer) : create,
  };
});
vi.mock("react", async (importOriginal) => ({
  ...await importOriginal<typeof import("react")>(),
  useEffect: (effect: EffectCallback) => { effects.push(effect); },
  useRef: (current: unknown) => ({ current }),
  useCallback: (callback: unknown) => callback,
}));
vi.mock("react-i18next", async (importOriginal) => ({
  ...await importOriginal<typeof import("react-i18next")>(),
  useTranslation: () => ({ t: (key: string) => key }),
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

describe("web file drops", () => {
  const cleanups: (() => void)[] = [];
  const listeners = new Map<string, (event: DragEvent) => Promise<void>>();
  const paths = ["/docs/a.txt", "/docs/b.txt", "/docs/c.txt"];
  const files: FileInfo[] = paths.map((path) => ({
    path, name: path.split("/").pop()!, is_dir: false, size: 1,
    mode: 0o644, mod_time: "2026-01-01T00:00:00Z", mime_type: "text/plain",
  }));

  beforeEach(() => {
    vi.clearAllMocks();
    effects.length = 0;
    listeners.clear();
    vi.stubGlobal("window", {
      addEventListener: (name: string, listener: (event: DragEvent) => Promise<void>) => listeners.set(name, listener),
      removeEventListener: (name: string) => listeners.delete(name),
    });
    vi.stubGlobal("document", {
      cookie: "phpanel_file-manager_csrf=file-token",
      elementsFromPoint: () => [{ getAttribute: () => "/archive" }],
    });
    initWebSession();
    useConnectionStore.setState({ connected: true });
    useFileStore.setState({ currentPath: "/docs", files, error: null });
    useDropStore.getState().startInternalDrag(paths);
    useFileDrop();
    for (const effect of effects) {
      const cleanup = effect();
      if (cleanup) cleanups.push(cleanup);
    }
  });

  afterEach(() => {
    for (const cleanup of cleanups.splice(0)) cleanup();
    useFileStore.getState().reset();
    useDropStore.getState().resetDrag();
    useConnectionStore.setState({ connected: false });
    vi.unstubAllGlobals();
  });

  it.each([
    { outcome: "success", fail: false },
    { outcome: "partial failure", fail: true },
  ])("refreshes committed moves after $outcome", async ({ fail }) => {
    let remaining = [...files];
    const moves: string[] = [];
    const fetchMock = vi.fn(async (url: string, init: RequestInit) => {
      if (url === "/api/files/move") {
        const { from, to } = JSON.parse(init.body as string);
        expect(from).toBe(paths[moves.length]);
        expect(to).toBe(`/archive/${from.split("/").pop()}`);
        moves.push(from);
        if (fail && moves.length === 2) {
          return new Response('{"error":"permission denied"}', { status: 500 });
        }
        remaining = remaining.filter((file) => file.path !== from);
        return new Response("{}", { status: 200 });
      }
      expect(url).toBe("/api/files/list?path=%2Fdocs&hidden=false");
      return new Response(JSON.stringify(remaining), { status: 200 });
    });
    vi.stubGlobal("fetch", fetchMock);

    await listeners.get("drop")!({ preventDefault() {}, clientX: 0, clientY: 0 } as DragEvent);

    expect(moves).toEqual(fail ? paths.slice(0, 2) : paths);
    expect(remaining).toEqual(fail ? files.slice(1) : []);
    expect(useFileStore.getState().files).toEqual(remaining);
    expect(fetchMock).toHaveBeenCalledTimes(moves.length + 1);
    expect(toast.error).toHaveBeenCalledTimes(fail ? 1 : 0);
    expect(toast.success).toHaveBeenCalledTimes(fail ? 0 : 1);
    expect(useDropStore.getState().draggedPaths).toBeNull();
  });
});
