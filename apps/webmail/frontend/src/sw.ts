/// <reference lib="webworker" />

import { inboxMailboxURL } from "@/lib/mailboxRoutes";
import {
  mailboxIDFromPushPayload,
  notificationBodyForMailbox,
  notificationTagForMailbox,
  readWebmailPushPayload,
  webmailPushPayloadFrom,
} from "@/features/notifications/pushPayload";

// Webmail PWA service worker. Replaces the Task 21 buildable stub.
//
// Strategy:
//   - Precache the app shell on install (root, /inbox, /compose, /offline.html)
//     so a cold start with no network can still render the chrome and the
//     fallback page. The cache key embeds VITE_BUILD_ID so each deploy gets a
//     fresh cache and the activate step can purge older versions.
//   - At fetch time we run a network-first strategy for navigations and
//     public shell assets: hitting the network keeps mail data fresh, and on a
//     successful response we mirror it back into the precache for the next
//     offline boot. Network failures fall back to whatever is in the cache,
//     and finally to /offline.html for navigation requests so the user always
//     sees something, never a chrome error page.
//   - API and DAV responses are never cached. Mail state is too dynamic; caching would risk
//     showing stale message bodies or letting CSRF-bearing POST replays
//     surface as cache hits. Returning early lets the request go straight to
//     the network.
//   - SKIP_WAITING messages from UpdatePrompt let users opt in to the new
//     worker immediately, instead of waiting for every tab to close.

const sw = self as unknown as ServiceWorkerGlobalScope;

const BUILD_ID = (import.meta.env.VITE_BUILD_ID as string | undefined) ?? "dev";
const PRECACHE = `webmail-shell-v2-${BUILD_ID}`;
const SHELL_URLS = ["/", "/inbox", "/compose", "/offline.html"];

sw.addEventListener("install", (event: ExtendableEvent) => {
  event.waitUntil(
    caches
      .open(PRECACHE)
      .then((cache) => cache.addAll(SHELL_URLS))
      .catch((err) => {
        // A missing shell entry must not break installation outright; we
        // still want the worker to activate so runtime caching can fill in
        // the gaps. Log so failures are visible in DevTools.
        console.warn("sw: precache failed", err);
      }),
  );
});

sw.addEventListener("activate", (event: ExtendableEvent) => {
  event.waitUntil(
    (async () => {
      const keys = await caches.keys();
      await Promise.all(
        keys.filter((k) => k !== PRECACHE).map((k) => caches.delete(k)),
      );
      await sw.clients.claim();
    })(),
  );
});

sw.addEventListener("fetch", (event: FetchEvent) => {
  const req = event.request;
  if (req.method !== "GET") return;

  const url = new URL(req.url);

  // Mailbox URLs can carry private paths and search terms. For deep
  // links use the cached shell offline without storing the requested URL.
  if (url.origin !== self.location.origin) return;
  const publicAsset = url.pathname.startsWith("/assets/") || SHELL_URLS.includes(url.pathname);
  if (!publicAsset || url.search) {
    if (req.mode === "navigate" && /^\/(inbox|compose|calendar|contacts|search|settings)(\/|$)/.test(url.pathname)) {
      event.respondWith(fetch(req).catch(async () =>
        (await caches.match("/")) ?? (await caches.match("/offline.html")) ?? Response.error(),
      ));
    }
    return;
  }

  event.respondWith(handle(req));
});

async function handle(req: Request): Promise<Response> {
  try {
    const network = await fetch(req);
    if (network.ok && !network.redirected) {
      // Clone before the response body is consumed by the caller; put()
      // runs asynchronously and we deliberately do not await it so the
      // user sees the network response immediately.
      const copy = network.clone();
      caches
        .open(PRECACHE)
        .then((c) => c.put(req, copy))
        .catch(() => {
          /* cache write failures are non-fatal */
        });
    }
    return network;
  } catch {
    const cached = await caches.match(req);
    if (cached) return cached;
    if (req.mode === "navigate") {
      const offline = await caches.match("/offline.html");
      if (offline) return offline;
    }
    return new Response("offline", {
      status: 503,
      statusText: "Service Unavailable",
      headers: { "Content-Type": "text/plain" },
    });
  }
}

sw.addEventListener("push", (event: PushEvent) => {
  const payload = readWebmailPushPayload(() => event.data?.json());
  const mailboxID = mailboxIDFromPushPayload(payload);
  const title = "New mail";
  // Coalesce repeated notifications for the same mailbox into one
  // banner via the `tag` field so the user does not get spammed when
  // multiple messages arrive in a short window.
  // `renotify` is a chromium-specific NotificationOptions field that
  // the lib.dom typings do not surface; cast keeps it off the public
  // shape while staying valid at runtime.
  const opts = {
    body: notificationBodyForMailbox(mailboxID),
    tag: notificationTagForMailbox(mailboxID),
    renotify: false,
    data: {
      mailbox_id: mailboxID,
      email_account_id: payload.email_account_id,
      type: payload.type ?? "mailbox_changed",
    },
  } as NotificationOptions;
  event.waitUntil(sw.registration.showNotification(title, opts));
});

sw.addEventListener("notificationclick", (event: NotificationEvent) => {
  event.notification.close();
  const data = webmailPushPayloadFrom(event.notification.data ?? {});
  const target = mailboxLandingURL(data.mailbox_id);
  event.waitUntil(focusOrOpen(target));
});

function mailboxLandingURL(mailboxID: string | undefined): string {
  return inboxMailboxURL(mailboxID);
}

async function focusOrOpen(target: string): Promise<void> {
  const clientsList = await sw.clients.matchAll({
    type: "window",
    includeUncontrolled: true,
  });
  const origin = self.location.origin;
  for (const client of clientsList) {
    if (new URL(client.url).origin !== origin) continue;
    if ("focus" in client && typeof client.focus === "function") {
      await client.focus();
      if ("navigate" in client && typeof client.navigate === "function") {
        try {
          await client.navigate(target);
        } catch {
          /* navigation fails on cross-origin frames; ignore */
        }
      }
      return;
    }
  }
  if ("openWindow" in sw.clients) {
    await sw.clients.openWindow(target);
  }
}

sw.addEventListener("message", (event: ExtendableMessageEvent) => {
  if (
    event.data &&
    typeof event.data === "object" &&
    (event.data as { type?: string }).type === "SKIP_WAITING"
  ) {
    sw.skipWaiting();
  }
});

export {};
