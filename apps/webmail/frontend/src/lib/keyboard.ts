// Global keyboard shortcut registry.
//
// Features call `keyboard.register({ combo, handler, scope, description })`
// and a top-level `<KeyboardLayer />` invokes `keyboard.dispatch(event, scope)`
// on every keydown. The layer scope is derived from the route (inbox,
// compose, settings, ...). A handler with scope '*' fires in every scope.
//
// We never fire while the user is typing into an editable element
// (<input>, <textarea>, <select>, or [contenteditable]).
//
// Combo grammar: modifiers joined by '+', then the Key. The modifier order
// is fixed: Meta+Ctrl+Alt+Shift+Key. Examples:
//   "c", "Meta+k", "Ctrl+Shift+a"

export type KeyboardHandler = (e: KeyboardEvent) => void;
export type KeyboardPredicate = () => boolean;

export interface KeyboardRegistration {
  combo: string;
  handler: KeyboardHandler;
  predicate?: KeyboardPredicate;
  scope?: string;
  description: string;
}

export class KeyboardRegistry {
  private items: KeyboardRegistration[] = [];

  register(r: KeyboardRegistration): () => void {
    this.items.push(r);
    return () => {
      this.items = this.items.filter((x) => x !== r);
    };
  }

  dispatch(e: KeyboardEvent, scope: string): boolean {
    if (isEditable(e.target)) return false;
    const combo = comboString(e);
    for (const r of this.items) {
      if (r.combo !== combo) continue;
      if (r.scope && r.scope !== scope && r.scope !== "*") continue;
      if (r.predicate && !r.predicate()) continue;
      e.preventDefault();
      r.handler(e);
      return true;
    }
    return false;
  }

  list(): KeyboardRegistration[] {
    return this.items.slice();
  }

  clear(): void {
    this.items = [];
  }
}

export const keyboard = new KeyboardRegistry();

function isEditable(t: EventTarget | null): boolean {
  const el = t as HTMLElement | null;
  if (!el) return false;
  if (el.isContentEditable) return true;
  const tag = el.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";
}

export function comboString(e: KeyboardEvent): string {
  const parts: string[] = [];
  if (e.metaKey) parts.push("Meta");
  if (e.ctrlKey) parts.push("Ctrl");
  if (e.altKey) parts.push("Alt");
  if (e.shiftKey) parts.push("Shift");
  parts.push(e.key);
  return parts.join("+");
}
