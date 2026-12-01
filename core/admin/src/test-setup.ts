// vitest setup: pulls in jest-dom matchers (toBeInTheDocument etc.)
// and bootstraps i18next so component tests assert against the same
// translated strings the app renders. Keeping i18n in sync between
// app and tests means a copy-edit to en.json doesn't silently invalidate
// every snapshot.

import "@testing-library/jest-dom/vitest";
import "@phpanel/core-shared/i18n";

// findBy* and waitFor give up after Testing Library's 1s default, which
// the shared CI runners exceed under load while testTimeout has plenty
// left. Raise the async query budget to match; a missing element still
// fails, only later.
import { configure } from "@testing-library/react";

configure({ asyncUtilTimeout: 10000 });

// jsdom does not implement ResizeObserver, but Radix UI components
// (used inside dialogs / popovers in the page tests) construct one in
// a layout effect. Without this stub the component throws synchronously
// during mount and the whole test file aborts. The no-op observer is
// fine because the tests don't assert on resize-driven layout — they
// assert on rendered text and click outcomes.
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
if (typeof globalThis.ResizeObserver === "undefined") {
  globalThis.ResizeObserver = ResizeObserverStub as unknown as typeof ResizeObserver;
}

// The auth store persists through zustand's localStorage middleware.
// This runner has no localStorage, so any store write (e.g. the
// impersonation handoff) would throw on setItem. A Map-backed stub
// gives the persisted store a working, per-run storage.
if (typeof globalThis.localStorage === "undefined") {
  const store = new Map<string, string>();
  globalThis.localStorage = {
    getItem: (k: string) => (store.has(k) ? store.get(k)! : null),
    setItem: (k: string, v: string) => {
      store.set(k, String(v));
    },
    removeItem: (k: string) => {
      store.delete(k);
    },
    clear: () => store.clear(),
    key: (i: number) => Array.from(store.keys())[i] ?? null,
    get length() {
      return store.size;
    },
  } as Storage;
}

if (typeof globalThis.sessionStorage === "undefined") {
  const store = new Map<string, string>();
  globalThis.sessionStorage = {
    getItem: (k: string) => (store.has(k) ? store.get(k)! : null),
    setItem: (k: string, v: string) => {
      store.set(k, String(v));
    },
    removeItem: (k: string) => {
      store.delete(k);
    },
    clear: () => store.clear(),
    key: (i: number) => Array.from(store.keys())[i] ?? null,
    get length() {
      return store.size;
    },
  } as Storage;
}
