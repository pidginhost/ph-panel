// UpdatePrompt — surfaces a "new version available" banner.
//
// The flow:
//   1. The current service worker (the one controlling the page) detects
//      that a newer worker has been registered. The Service Worker spec
//      fires `updatefound` on the existing registration.
//   2. The new worker installs; on `statechange === "installed"` it sits
//      in the `waiting` slot because there is still an active controller.
//   3. We expose a "Reload" button. Clicking it posts SKIP_WAITING to the
//      waiting worker (sw.ts listens for that message), then reloads the
//      tab so the new worker takes over as the controller.
//
// Without this flow users would only ever get the new shell after closing
// every tab of the app, which on a daily-use webmail can mean weeks of
// stale code.

import { useEffect, useState } from "react";

export function UpdatePrompt() {
  const [waiting, setWaiting] = useState<ServiceWorker | null>(null);

  useEffect(() => {
    if (typeof navigator === "undefined") return;
    if (!("serviceWorker" in navigator)) return;

    let cancelled = false;

    navigator.serviceWorker
      .getRegistration()
      .then((reg) => {
        if (!reg || cancelled) return;

        // A worker may already be in the waiting slot when we mount; if so,
        // surface the banner immediately.
        if (reg.waiting && navigator.serviceWorker.controller) {
          setWaiting(reg.waiting);
        }

        reg.addEventListener("updatefound", () => {
          const nw = reg.installing;
          if (!nw) return;
          nw.addEventListener("statechange", () => {
            if (
              nw.state === "installed" &&
              navigator.serviceWorker.controller
            ) {
              setWaiting(nw);
            }
          });
        });
      })
      .catch(() => {
        /* registration lookup is best-effort */
      });

    return () => {
      cancelled = true;
    };
  }, []);

  if (!waiting) return null;

  function onReload() {
    if (!waiting) return;
    waiting.postMessage({ type: "SKIP_WAITING" });
    window.location.reload();
  }

  return (
    <div
      role="status"
      aria-live="polite"
      className="fixed bottom-4 left-4 z-50 max-w-xs rounded border bg-popover p-3 text-popover-foreground shadow-lg"
    >
      <p className="text-sm">A new version is available.</p>
      <button
        type="button"
        onClick={onReload}
        className="mt-2 rounded bg-primary px-2 py-1 text-sm text-primary-foreground hover:bg-primary/90"
      >
        Reload
      </button>
    </div>
  );
}
