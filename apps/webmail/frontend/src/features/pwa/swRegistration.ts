// Service worker registration helper.
//
// Centralises the navigator.serviceWorker.register call so main.tsx, the
// install prompt, and the update prompt all share one source of truth for
// where /sw.js lives and what conditions gate registration. Doing this in a
// dedicated module also lets us unit-test the gating (PROD only, feature
// detection) without touching the bootstrap entry.
//
// We only register in production builds: the Vite dev server serves a
// non-precaching stub and a cached SW would break HMR by intercepting
// asset requests with stale responses. The /sw.js path is produced by the
// Rollup input declared in vite.config.ts.

export interface RegisterOptions {
  /**
   * Override the script URL. Defaults to "/sw.js" which matches the Vite
   * build output. Mainly exists for tests.
   */
  scriptUrl?: string;
}

export async function registerServiceWorker(
  opts: RegisterOptions = {},
): Promise<ServiceWorkerRegistration | null> {
  if (!import.meta.env.PROD) return null;
  if (typeof navigator === "undefined") return null;
  if (!("serviceWorker" in navigator)) return null;

  const url = opts.scriptUrl ?? "/sw.js";
  try {
    return await navigator.serviceWorker.register(url);
  } catch (err) {
    // A failed registration must not crash the SPA. Log and carry on; the
    // app works without the service worker, only the offline shell is
    // unavailable.
    console.warn("sw register failed", err);
    return null;
  }
}
