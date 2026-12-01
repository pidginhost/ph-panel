import { useDropStore } from "../stores/drop.store";

// FilesDropped is the files:dropped event payload sent by the Go side. An
// empty target means the drop was not on a folder: use the current one.
export interface FilesDropped {
  paths: string[] | null;
  target: string;
}

// The Wails runtime puts this class on the [data-file-drop-target] element
// under the cursor while files are dragged in from the OS.
export const NATIVE_DROP_TARGET_ACTIVE = "file-drop-target-active";

// Only Wails owns the native marker. Copying it to every view of a folder
// leaves markers behind when the cursor exits the actual target. Native
// hover uses static CSS variants so its React render does not change className.
export function dropTargetClass(internalActive: boolean): string {
  const native = "[&.file-drop-target-active]:ring-2 [&.file-drop-target-active]:ring-primary [&.file-drop-target-active]:bg-primary/10";
  return internalActive ? `${native} ring-2 ring-primary bg-primary/10` : native;
}

function hadActiveClass(className: string | null): boolean {
  return (className ?? "").split(/\s+/).includes(NATIVE_DROP_TARGET_ACTIVE);
}

// observeNativeDrop mirrors the runtime's active drop target into the drop
// store. On macOS and Linux, Wails takes OS file drags away from the page, so
// no DOM drag events fire and this is what drives the drop overlay and the
// folder highlight. Internal drags keep their DOM handling and are ignored.
// Only marker changes update hover; unrelated React updates must not start
// a new drag.
export function observeNativeDrop(root: Element): () => void {
  let current: Element | null = null;
  const clearTargets = () => {
    current?.classList.remove(NATIVE_DROP_TARGET_ACTIVE);
    root.classList.remove(NATIVE_DROP_TARGET_ACTIVE);
    root.querySelectorAll(`.${NATIVE_DROP_TARGET_ACTIVE}`).forEach((target) => {
      target.classList.remove(NATIVE_DROP_TARGET_ACTIVE);
    });
    current = null;
  };
  // Windows may leave the native marker on the last target after a DOM
  // dragleave. Include pending targets the observer has not seen yet.
  const unsubscribe = useDropStore.subscribe((drop) => {
    if (!drop.isDragging) clearTargets();
  });
  const observer = new MutationObserver((records) => {
    let entered: Element | null = null;
    let left = false;
    for (const record of records) {
      if (record.type !== "attributes") continue;
      const el = record.target as Element;
      if (!root.contains(el) || !el.hasAttribute("data-file-drop-target")) continue;
      const active = el.classList.contains(NATIVE_DROP_TARGET_ACTIVE);
      if (active === hadActiveClass(record.oldValue)) continue;
      if (active) entered = el;
      else if (el === current) left = true;
    }
    const drop = useDropStore.getState();
    if (drop.draggedPaths !== null) return;
    if (entered) {
      current = entered;
      drop.setIsDragging(true);
      drop.setDropTargetPath(entered.getAttribute("data-drop-path"));
    } else if (left || (current && !root.contains(current))) {
      current = null;
      drop.resetDrag();
    }
  });
  observer.observe(root, {
    subtree: true,
    childList: true,
    attributeFilter: ["class"],
    attributeOldValue: true,
  });
  return () => {
    observer.disconnect();
    unsubscribe();
    clearTargets();
    const drop = useDropStore.getState();
    if (drop.draggedPaths === null) drop.resetDrag();
  };
}
