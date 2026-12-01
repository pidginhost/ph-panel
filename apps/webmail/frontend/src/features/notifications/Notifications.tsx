// Notifications settings panel.
//
// The user toggles browser WebPush notifications for the active
// session. We track three pieces of state in parallel:
//   - "support":  whether the runtime + server can do push at all
//                 (SW + PushManager + Notification APIs + VAPID
//                 configured server-side).
//   - "status":   whether this account is currently subscribed.
//   - "busy":     a per-button latch so a click while a permission
//                 prompt is open does not race a second subscribe.

import { useEffect, useState } from "react";
import {
  currentStatus,
  detectPushSupport,
  disableNotifications,
  enableNotifications,
  type PushSubscriptionStatus,
  type PushSupport,
} from "./pushSubscription";

type UIState =
  | { kind: "loading" }
  | { kind: "support"; support: PushSupport; status: PushSubscriptionStatus }
  | { kind: "error"; message: string };

async function readNotificationState(): Promise<UIState> {
  const support = await detectPushSupport();
  if (support.kind !== "supported") {
    return { kind: "support", support, status: { kind: "disabled" } };
  }
  const status = await currentStatus();
  return { kind: "support", support, status };
}

export function Notifications() {
  const [state, setState] = useState<UIState>({ kind: "loading" });
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const next = await readNotificationState();
        if (cancelled) return;
        setState(next);
      } catch (err) {
        if (cancelled) return;
        setState({ kind: "error", message: (err as Error).message });
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  async function refresh() {
    setState(await readNotificationState());
  }

  async function onEnable() {
    if (state.kind !== "support" || state.support.kind !== "supported") return;
    setBusy(true);
    try {
      await enableNotifications(state.support.publicKey);
      await refresh();
    } catch (err) {
      setState({ kind: "error", message: (err as Error).message });
    } finally {
      setBusy(false);
    }
  }

  async function onDisable() {
    setBusy(true);
    try {
      await disableNotifications();
      await refresh();
    } catch (err) {
      setState({ kind: "error", message: (err as Error).message });
    } finally {
      setBusy(false);
    }
  }

  if (state.kind === "loading") {
    return (
      <section className="space-y-4">
        <h2 className="text-lg font-semibold">Notifications</h2>
        <p className="text-sm text-muted-foreground">Checking notification support…</p>
      </section>
    );
  }
  if (state.kind === "error") {
    return (
      <section className="space-y-4">
        <h2 className="text-lg font-semibold">Notifications</h2>
        <p className="text-sm text-destructive" role="alert">
          {state.message}
        </p>
      </section>
    );
  }

  const { support, status } = state;

  return (
    <section className="space-y-4">
      <h2 className="text-lg font-semibold">Notifications</h2>
      <p className="text-sm text-muted-foreground">
        Get a desktop banner when new mail arrives, even when this tab is in the
        background.
      </p>
      {support.kind === "unsupported" && (
        <p className="text-sm text-muted-foreground" role="status">
          Your browser does not support web push notifications.
        </p>
      )}
      {support.kind === "disabled-on-server" && (
        <p className="text-sm text-muted-foreground" role="status">
          Web push notifications are not configured on this server.
        </p>
      )}
      {support.kind === "supported" && status.kind === "denied" && (
        <p className="text-sm text-muted-foreground" role="status">
          Browser notifications are blocked for this site. Re-enable them in
          your browser&apos;s site settings to receive push.
        </p>
      )}
      {support.kind === "supported" && status.kind === "not-subscribed" && (
        <button
          type="button"
          onClick={onEnable}
          disabled={busy}
          className="rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:opacity-50"
        >
          {busy ? "Enabling…" : "Enable notifications"}
        </button>
      )}
      {support.kind === "supported" && status.kind === "subscribed" && (
        <div className="space-y-2">
          <p className="text-sm" role="status">
            Notifications are enabled for this browser.
          </p>
          <button
            type="button"
            onClick={onDisable}
            disabled={busy}
            className="rounded-lg border border-border px-4 py-2 text-sm font-medium transition hover:bg-muted disabled:opacity-50"
          >
            {busy ? "Disabling…" : "Disable notifications"}
          </button>
        </div>
      )}
    </section>
  );
}
