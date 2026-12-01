// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useFileDrop } from "./useFileDrop";
import { NATIVE_DROP_TARGET_ACTIVE, type FilesDropped } from "../lib/native-drop";
import { useConnectionStore } from "../stores/connection.store";
import { useFileStore } from "../stores/file.store";
import { useDropStore } from "../stores/drop.store";

const bridge = vi.hoisted(() => ({ on: vi.fn(), importFiles: vi.fn() }));
vi.mock("../lib/runtime", () => ({
  isDesktop: true,
  wails: Promise.resolve({ Events: { On: bridge.on } }),
}));
vi.mock("../lib/client", () => ({ getFileAPI: () => ({ importFiles: bridge.importFiles }) }));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

function DropListener() {
  useFileDrop();
  return null;
}

describe("native file imports", () => {
  let root: Root;
  let host: HTMLDivElement;
  let previousConnection: ReturnType<typeof useConnectionStore.getState>;
  let previousFiles: ReturnType<typeof useFileStore.getState>;

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    bridge.on.mockReset().mockReturnValue(vi.fn());
    bridge.importFiles.mockReset();
    previousConnection = useConnectionStore.getState();
    previousFiles = useFileStore.getState();
    useConnectionStore.setState({ connected: true });
    useFileStore.setState({ currentPath: "/docs", refreshCurrentDirectory: vi.fn().mockResolvedValue(undefined) });
    useDropStore.getState().resetDrag();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    useConnectionStore.setState(previousConnection);
    useFileStore.setState(previousFiles);
    useDropStore.getState().resetDrag();
    vi.unstubAllGlobals();
  });

  it.each(["success", "failure"])("keeps a newer drag active when an earlier import finishes with %s", async (outcome) => {
    const pending = Promise.withResolvers<void>();
    bridge.importFiles.mockReturnValue(pending.promise);
    await act(async () => root.render(<DropListener />));
    const listener = bridge.on.mock.calls.find(([name]) => name === "files:dropped")?.[1] as
      (event: { data: FilesDropped }) => Promise<void>;
    expect(listener).toBeTypeOf("function");

    let importing: Promise<void>;
    await act(async () => {
      importing = listener({ data: { paths: ["/local/a.txt"], target: "/docs/sub" } });
    });
    expect(bridge.importFiles).toHaveBeenCalledWith(["/local/a.txt"], "/docs/sub");

    await act(async () => {
      document.documentElement.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    });
    expect(useDropStore.getState().isDragging).toBe(true);

    await act(async () => {
      if (outcome === "success") pending.resolve();
      else pending.reject(new Error("import failed"));
      await importing;
    });
    expect(useDropStore.getState().isDragging).toBe(true);
    expect(document.documentElement.classList.contains(NATIVE_DROP_TARGET_ACTIVE)).toBe(true);
  });

  it("keeps a newer drag active when an earlier drop notification arrives late", async () => {
    bridge.importFiles.mockResolvedValue(undefined);
    await act(async () => root.render(<DropListener />));
    const listener = bridge.on.mock.calls.find(([name]) => name === "files:dropped")?.[1] as
      (event: { data: FilesDropped }) => Promise<void>;
    expect(listener).toBeTypeOf("function");

    await act(async () => {
      document.documentElement.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    });
    expect(useDropStore.getState().isDragging).toBe(true);

    await act(async () => {
      await listener({ data: { paths: ["/local/a.txt"], target: "/docs/sub" } });
    });
    expect(bridge.importFiles).toHaveBeenCalledWith(["/local/a.txt"], "/docs/sub");
    expect(useDropStore.getState().isDragging).toBe(true);
    expect(document.documentElement.classList.contains(NATIVE_DROP_TARGET_ACTIVE)).toBe(true);
  });
});
