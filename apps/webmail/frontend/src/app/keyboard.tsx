import { useEffect } from "react";
import { useLocation } from "react-router";
import { keyboard } from "@/lib/keyboard";

// Top-level keyboard layer. Listens for keydown on document and dispatches
// to the shared keyboard registry under a scope derived from the current
// route. Feature components call `keyboard.register({ scope, combo, ... })`
// at mount time and rely on this layer to deliver events.
//
// A handler registered with scope '*' fires in every scope; anything else
// only fires when the current path matches the scope. The listener is
// re-attached on every pathname change so the closed-over scope is fresh.
export function KeyboardLayer() {
  const loc = useLocation();
  useEffect(() => {
    const scope = scopeFromPath(loc.pathname);
    const onKey = (e: KeyboardEvent) => {
      keyboard.dispatch(e, scope);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [loc.pathname]);
  return null;
}

function scopeFromPath(path: string): string {
  if (path.startsWith("/inbox")) return "inbox";
  if (path.startsWith("/compose")) return "compose";
  if (path.startsWith("/settings")) return "settings";
  return "*";
}
