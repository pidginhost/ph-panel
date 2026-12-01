// Phase 3 helpers for browser WebPush subscription management.
//
// The runtime flow:
//   1. fetchPublicKey() pulls the server's VAPID public key from
//      GET /api/push/public-key. The endpoint returns 503 when the
//      deployment has no VAPID config; the UI uses that to disable
//      the "Enable notifications" control.
//   2. enableNotifications() requests browser permission if needed,
//      asks the active ServiceWorkerRegistration for a PushManager
//      subscription against the server's key, and registers the
//      result with the backend via PushSubscription/upsert.
//   3. disableNotifications() unsubscribes the browser side and
//      tells the backend to forget the row via PushSubscription/delete.
//
// All RPC calls go through the existing `call` helper which folds in
// the CSRF + session cookies.

import { call } from "@/lib/rpc";

export type PushSupport =
  | { kind: "unsupported"; reason: string }
  | { kind: "disabled-on-server" }
  | { kind: "supported"; publicKey: string };

export type PushPermission = "granted" | "denied" | "default";

export type PushSubscriptionStatus =
  | { kind: "disabled" }
  | { kind: "denied" }
  | { kind: "not-subscribed" }
  | { kind: "subscribed"; endpoint: string };

interface PublicKeyResponse {
  public_key: string;
}

interface UpsertResponse {
  id: string;
  key_id: string;
}

const PUBLIC_KEY_URL = "/api/push/public-key";

// fetchPublicKey returns the server's VAPID public key, or null when
// the deployment has no VAPID configured (HTTP 503).
export async function fetchPublicKey(): Promise<string | null> {
  const res = await fetch(PUBLIC_KEY_URL, {
    method: "GET",
    credentials: "same-origin",
    headers: { Accept: "application/json" },
  });
  if (res.status === 503) {
    return null;
  }
  if (!res.ok) {
    throw new Error(`push public key fetch failed: HTTP ${res.status}`);
  }
  const body = (await res.json()) as PublicKeyResponse;
  if (!body.public_key) {
    throw new Error("push public key fetch: missing public_key field");
  }
  return body.public_key;
}

export async function detectPushSupport(): Promise<PushSupport> {
  if (typeof navigator === "undefined" || !("serviceWorker" in navigator)) {
    return { kind: "unsupported", reason: "no service worker support" };
  }
  if (typeof window === "undefined" || !("PushManager" in window)) {
    return { kind: "unsupported", reason: "no PushManager support" };
  }
  if (!("Notification" in window)) {
    return { kind: "unsupported", reason: "no Notification support" };
  }
  let registration: ServiceWorkerRegistration | undefined;
  try {
    registration = await navigator.serviceWorker.getRegistration();
  } catch (err) {
    return { kind: "unsupported", reason: (err as Error).message };
  }
  if (!registration) {
    return { kind: "unsupported", reason: "service worker is not registered" };
  }
  if (!registration.pushManager) {
    return { kind: "unsupported", reason: "no PushManager registration support" };
  }
  let publicKey: string | null;
  try {
    publicKey = await fetchPublicKey();
  } catch (err) {
    return { kind: "unsupported", reason: (err as Error).message };
  }
  if (publicKey === null) {
    return { kind: "disabled-on-server" };
  }
  return { kind: "supported", publicKey };
}

export async function currentStatus(): Promise<PushSubscriptionStatus> {
  if (
    typeof navigator === "undefined" ||
    !("serviceWorker" in navigator) ||
    typeof window === "undefined" ||
    !("Notification" in window)
  ) {
    return { kind: "disabled" };
  }
  if (Notification.permission === "denied") {
    return { kind: "denied" };
  }
  const reg = await navigator.serviceWorker.getRegistration();
  if (!reg?.pushManager) {
    return { kind: "not-subscribed" };
  }
  const sub = await reg.pushManager.getSubscription();
  if (!sub) {
    return { kind: "not-subscribed" };
  }
  return { kind: "subscribed", endpoint: sub.endpoint };
}

// enableNotifications drives the full subscribe flow. Returns the
// freshly registered endpoint so the caller can echo it back to the
// user.
export async function enableNotifications(publicKey: string): Promise<string> {
  if (Notification.permission !== "granted") {
    const result = await Notification.requestPermission();
    if (result !== "granted") {
      throw new Error(`permission ${result}`);
    }
  }
  const reg = await navigator.serviceWorker.ready;
  // If an old subscription is still attached under a different key
  // (rotation, dev reset), drop it before subscribing again so the
  // browser does not return the stale row.
  const existing = await reg.pushManager.getSubscription();
  if (existing) {
    await unregisterWithBackend(existing.endpoint);
    await existing.unsubscribe();
  }
  const sub = await reg.pushManager.subscribe({
    userVisibleOnly: true,
    applicationServerKey: urlBase64ToUint8Array(publicKey),
  });
  try {
    await registerWithBackend(sub);
  } catch (err) {
    try {
      await sub.unsubscribe();
    } catch {
      /* ignore */
    }
    throw err;
  }
  return sub.endpoint;
}

// disableNotifications tells both halves (browser + server) to drop
// the current subscription. Safe to call when nothing is subscribed.
export async function disableNotifications(): Promise<void> {
  const reg = await navigator.serviceWorker.ready;
  const sub = await reg.pushManager.getSubscription();
  if (!sub) {
    return;
  }
  // Delete server-side first so a refresh that races the browser-side
  // unsubscribe does not leave a phantom row.
  await unregisterWithBackend(sub.endpoint);
  await sub.unsubscribe();
}

async function registerWithBackend(sub: PushSubscription): Promise<void> {
  const json = sub.toJSON();
  const keys = (json.keys ?? {}) as Record<string, string>;
  const payload = {
    endpoint: sub.endpoint,
    p256dh: keys.p256dh ?? "",
    auth: keys.auth ?? "",
    user_agent: navigator.userAgent,
  };
  await call<UpsertResponse>("PushSubscription/upsert", payload);
}

async function unregisterWithBackend(endpoint: string): Promise<void> {
  await call("PushSubscription/delete", { endpoint });
}

// urlBase64ToUint8Array converts the unpadded base64url string the
// server's VAPID public key uses into the raw Uint8Array PushManager
// expects in applicationServerKey.
export function urlBase64ToUint8Array(encoded: string): Uint8Array<ArrayBuffer> {
  const padding = "=".repeat((4 - (encoded.length % 4)) % 4);
  const padded = (encoded + padding).replace(/-/g, "+").replace(/_/g, "/");
  const raw = atob(padded);
  // Allocate a fresh ArrayBuffer (not SharedArrayBuffer) so the
  // PushManager.subscribe BufferSource overload is happy under the
  // current strict lib.dom typings.
  const buffer = new ArrayBuffer(raw.length);
  const out = new Uint8Array(buffer);
  for (let i = 0; i < raw.length; i++) {
    out[i] = raw.charCodeAt(i);
  }
  return out;
}
