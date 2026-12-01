// @vitest-environment jsdom
import { act, createElement, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useDropStore } from "../stores/drop.store";
import { NATIVE_DROP_TARGET_ACTIVE, observeNativeDrop } from "./native-drop";
import { FileList } from "../components/files/FileList";
import { FileGrid } from "../components/files/FileGrid";
import { TreeView } from "../components/layout/TreeView";
import { useConnectionStore } from "../stores/connection.store";
import { useFileStore } from "../stores/file.store";
import type { FileInfo } from "./types";

vi.mock("./runtime", () => ({ isDesktop: true }));
vi.mock("react-i18next", async (importOriginal) => ({
  ...await importOriginal<typeof import("react-i18next")>(),
  useTranslation: () => ({ t: (key: string) => key }),
}));
vi.mock("../hooks/useKeyboardNav", () => ({ useKeyboardNav: () => vi.fn() }));
vi.mock("../components/menus/FileContextMenu", () => ({
  FileContextMenu: ({ children }: { children: ReactNode }) => children,
}));
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: () => ({
    getVirtualItems: () => [{ index: 0, start: 0 }],
    getTotalSize: () => 120,
    scrollToIndex: vi.fn(),
  }),
}));

// MutationObserver callbacks run as microtasks.
const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

describe("observeNativeDrop", () => {
  let stop: () => void;
  let folder: HTMLElement;
  let other: HTMLElement;
  const page = document.documentElement;

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    folder = document.createElement("div");
    folder.setAttribute("data-drop-path", "/docs/sub");
    folder.setAttribute("data-file-drop-target", "");
    other = document.createElement("div");
    document.body.replaceChildren(folder, other);
    page.setAttribute("data-file-drop-target", "");
    useDropStore.getState().resetDrag();
    stop = observeNativeDrop(page);
  });

  afterEach(() => {
    stop();
    page.classList.remove(NATIVE_DROP_TARGET_ACTIVE);
    page.removeAttribute("data-file-drop-target");
    vi.unstubAllGlobals();
  });

  it("clears hover when a virtualized target is removed", async () => {
    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    folder.remove();
    await flush();
    expect(useDropStore.getState()).toMatchObject({ isDragging: false, dropTargetPath: null });
  });

  it("clears external hover when observation stops", async () => {
    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    stop();
    expect(useDropStore.getState()).toMatchObject({ isDragging: false, dropTargetPath: null });
    stop = observeNativeDrop(page);
    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    expect(useDropStore.getState()).toMatchObject({ isDragging: true, dropTargetPath: "/docs/sub" });
  });

  it("clears the runtime highlight when a DOM dragleave resets the drag", async () => {
    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    // Windows can leave the runtime marker behind when relatedTarget is null.
    useDropStore.getState().resetDrag();
    await flush();
    expect(folder.classList.contains(NATIVE_DROP_TARGET_ACTIVE)).toBe(false);

    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    expect(useDropStore.getState()).toMatchObject({ isDragging: true, dropTargetPath: "/docs/sub" });
  });

  it("does not revive a drag ended before the hover mutation was observed", async () => {
    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    useDropStore.getState().resetDrag();
    await flush();
    expect(folder.classList.contains(NATIVE_DROP_TARGET_ACTIVE)).toBe(false);
    expect(useDropStore.getState()).toMatchObject({ isDragging: false, dropTargetPath: null });
  });

  it("clears a pending hover marker when observation stops", async () => {
    page.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    stop();
    await flush();
    expect(page.classList.contains(NATIVE_DROP_TARGET_ACTIVE)).toBe(false);
    expect(useDropStore.getState()).toMatchObject({ isDragging: false, dropTargetPath: null });
  });

  it.each([{ name: "list", View: FileList }, { name: "grid", View: FileGrid }])("keeps the native marker on only the hovered element in $name and the tree", async ({ View }) => {
    vi.stubGlobal("ResizeObserver", class {
      observe() {}
      disconnect() {}
    });
    const previousFiles = useFileStore.getState();
    const previousConnection = useConnectionStore.getState();
    const subfolder: FileInfo = {
      path: "/docs/sub", name: "sub", is_dir: true, size: 0, mode: 0o755,
      mod_time: "2026-01-01T00:00:00Z", mime_type: "inode/directory",
    };
    useFileStore.setState({
      files: [subfolder], treeChildren: { "/": [subfolder] }, currentPath: "/",
      isLoading: false, error: null, fetchTreeDir: vi.fn(),
    });
    useConnectionStore.setState({ connected: true, activeConnection: null });
    const host = document.createElement("div");
    document.body.append(host);
    const reactRoot = createRoot(host);
    try {
      await act(async () => reactRoot.render(createElement("div", null,
        createElement(TreeView), createElement(View),
      )));
      const targets = host.querySelectorAll('[data-drop-path="/docs/sub"]');
      expect(targets).toHaveLength(2);
      await act(async () => {
        targets[0].classList.add(NATIVE_DROP_TARGET_ACTIVE);
        await flush();
      });
      expect(useDropStore.getState().isDragging).toBe(true);
      expect(targets[0].classList.contains(NATIVE_DROP_TARGET_ACTIVE)).toBe(true);
      expect(targets[1].classList.contains(NATIVE_DROP_TARGET_ACTIVE)).toBe(false);
      await act(async () => {
        targets[0].classList.remove(NATIVE_DROP_TARGET_ACTIVE);
        await flush();
      });
      expect(useDropStore.getState().isDragging).toBe(false);

      await act(async () => {
        useDropStore.getState().startInternalDrag(["/docs/a.txt"]);
        useDropStore.getState().setDropTargetPath("/docs/sub");
      });
      expect(targets[0].classList.contains("ring-primary")).toBe(true);
      expect(targets[1].classList.contains("ring-primary")).toBe(true);
      expect(host.querySelector(`.${NATIVE_DROP_TARGET_ACTIVE}`)).toBeNull();
    } finally {
      await act(async () => reactRoot.unmount());
      host.remove();
      useFileStore.setState(previousFiles);
      useConnectionStore.setState(previousConnection);
    }
  });

  it("follows the active target through a drag and resets when it leaves", async () => {
    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    expect(useDropStore.getState()).toMatchObject({ isDragging: true, dropTargetPath: "/docs/sub" });

    // A re-render that keeps the class does not change the target.
    folder.className = `ring-2 ${NATIVE_DROP_TARGET_ACTIVE}`;
    await flush();
    expect(useDropStore.getState()).toMatchObject({ isDragging: true, dropTargetPath: "/docs/sub" });

    folder.classList.remove(NATIVE_DROP_TARGET_ACTIVE);
    page.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    expect(useDropStore.getState()).toMatchObject({ isDragging: true, dropTargetPath: null });

    page.classList.remove(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    expect(useDropStore.getState()).toMatchObject({ isDragging: false, dropTargetPath: null });
  });

  it("leaves internal drags to the DOM handlers", async () => {
    useDropStore.getState().startInternalDrag(["/docs/a.txt"]);
    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    expect(useDropStore.getState()).toMatchObject({
      isDragging: true,
      dropTargetPath: null,
      draggedPaths: ["/docs/a.txt"],
    });
  });

  it("does not revive a target the runtime left behind", async () => {
    page.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    // The DOM dragleave handler ends a drag even when Wails leaves its marker.
    useDropStore.getState().resetDrag();

    other.className = "selected";
    await flush();
    expect(useDropStore.getState().isDragging).toBe(false);

    // An internal drag highlights a folder, then ends.
    useDropStore.getState().startInternalDrag(["/docs/a.txt"]);
    folder.classList.add(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    useDropStore.getState().resetDrag();
    folder.classList.remove(NATIVE_DROP_TARGET_ACTIVE);
    await flush();
    expect(useDropStore.getState()).toMatchObject({ isDragging: false, dropTargetPath: null });
  });
});
