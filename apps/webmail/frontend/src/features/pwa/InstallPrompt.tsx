// InstallPrompt — surfaces the browser's PWA install affordance.
//
// Chromium and Edge fire `beforeinstallprompt` when the page meets PWA
// installability criteria. We intercept the event (so the browser does not
// show its own micro-banner), wait ~30 s of in-page activity so we do not
// pester users who just landed on the login screen, then offer an
// Install / Dismiss pair. The dismissed state is per-tab only; the next
// reload may surface the prompt again if the browser still fires the event.
//
// Firefox and Safari do not implement beforeinstallprompt, so this
// component silently renders nothing there. That is deliberate: PWA
// install on those browsers is driven by the browser chrome itself
// (Share -> Add to Home Screen on iOS), and a custom button would mislead.

import { useEffect, useState } from "react";

interface BeforeInstallPromptEvent extends Event {
  prompt(): Promise<void>;
  userChoice: Promise<{ outcome: "accepted" | "dismissed" }>;
}

const PROMPT_DELAY_MS = 30_000;

export function InstallPrompt() {
  const [ev, setEv] = useState<BeforeInstallPromptEvent | null>(null);
  const [show, setShow] = useState(false);

  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | null = null;

    function onPrompt(e: Event) {
      e.preventDefault();
      setEv(e as BeforeInstallPromptEvent);
      timer = setTimeout(() => setShow(true), PROMPT_DELAY_MS);
    }

    function onInstalled() {
      // The user accepted via our prompt or via the browser chrome. Either
      // way, hide and release the event reference; the browser will not
      // fire beforeinstallprompt again until the app is uninstalled.
      setShow(false);
      setEv(null);
    }

    window.addEventListener("beforeinstallprompt", onPrompt);
    window.addEventListener("appinstalled", onInstalled);
    return () => {
      window.removeEventListener("beforeinstallprompt", onPrompt);
      window.removeEventListener("appinstalled", onInstalled);
      if (timer) clearTimeout(timer);
    };
  }, []);

  if (!show || !ev) return null;

  async function onInstall() {
    if (!ev) return;
    await ev.prompt();
    await ev.userChoice;
    setShow(false);
    setEv(null);
  }

  return (
    <div
      role="status"
      aria-live="polite"
      className="fixed bottom-4 right-4 z-50 max-w-xs rounded border bg-popover p-3 text-popover-foreground shadow-lg"
    >
      <p className="text-sm">Install PH Panel Webmail as an app?</p>
      <div className="mt-2 flex gap-2">
        <button
          type="button"
          onClick={onInstall}
          className="rounded bg-primary px-2 py-1 text-sm text-primary-foreground hover:bg-primary/90"
        >
          Install
        </button>
        <button
          type="button"
          onClick={() => setShow(false)}
          className="rounded border px-2 py-1 text-sm hover:bg-muted"
        >
          Dismiss
        </button>
      </div>
    </div>
  );
}
