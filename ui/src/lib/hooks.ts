import { useState, useEffect, useRef } from "react";

export function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(() =>
    typeof window !== "undefined" ? window.matchMedia(query).matches : false,
  );

  useEffect(() => {
    const mql = window.matchMedia(query);
    const handler = (e: MediaQueryListEvent) => setMatches(e.matches);
    mql.addEventListener("change", handler);
    return () => mql.removeEventListener("change", handler);
  }, [query]);

  return matches;
}

/**
 * Handlers for a Radix dialog content that send focus back to the element that
 * had it when the dialog opened. Radix only knows its own Trigger, so a dialog
 * opened from page state would otherwise leave focus on the page body.
 */
export function useReturnFocus(
  onOpenAutoFocus?: (event: Event) => void,
  onCloseAutoFocus?: (event: Event) => void,
) {
  const opener = useRef<Element | null>(null);
  return {
    onOpenAutoFocus: (event: Event) => {
      opener.current = document.activeElement;
      onOpenAutoFocus?.(event);
    },
    onCloseAutoFocus: (event: Event) => {
      onCloseAutoFocus?.(event);
      const element = opener.current;
      // A caller that handled it, or an opener that is gone, keeps the Radix behaviour.
      if (event.defaultPrevented || !(element instanceof HTMLElement) || !element.isConnected) return;
      if (element === document.body) return;
      event.preventDefault();
      element.focus();
    },
  };
}
