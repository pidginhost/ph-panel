// Accessibility helpers.
//
// trapFocus(container) keeps Tab / Shift+Tab cycling inside `container`.
// Use it for modal dialogs, command palette, etc. It returns a cleanup
// function that removes the listener — call it in the unmount path.

const FOCUSABLE_SELECTOR = [
  "a[href]",
  "button:not([disabled])",
  "input:not([disabled])",
  "select:not([disabled])",
  "textarea:not([disabled])",
  '[tabindex]:not([tabindex="-1"])',
].join(",");

export function trapFocus(container: HTMLElement): () => void {
  function focusable(): HTMLElement[] {
    return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR));
  }

  function onKey(e: KeyboardEvent): void {
    if (e.key !== "Tab") return;
    const items = focusable();
    if (items.length === 0) return;
    const first = items[0]!;
    const last = items[items.length - 1]!;
    if (e.shiftKey && document.activeElement === first) {
      last.focus();
      e.preventDefault();
    } else if (!e.shiftKey && document.activeElement === last) {
      first.focus();
      e.preventDefault();
    }
  }

  container.addEventListener("keydown", onKey);
  return () => container.removeEventListener("keydown", onKey);
}
