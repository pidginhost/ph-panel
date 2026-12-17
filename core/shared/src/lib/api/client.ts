import i18n from "../../i18n";
import type { ApiResponse } from "../types";

/**
 * ApiError carries the panel's error code alongside the translated message.
 *
 * The message is what a user reads; the code is what a caller branches on. A
 * caller that has to tell "these credentials were already revealed" from
 * "they are not ready yet" cannot do it on prose that changes with the
 * locale, and matching on translated text is how a Romanian operator gets the
 * English path.
 */
export class ApiError extends Error {
  readonly code: string;
  readonly status: number;
  /** Seconds the server asked the caller to wait, from Retry-After. */
  readonly retryAfter?: number;

  readonly data?: unknown;

  constructor(message: string, code: string, status: number, retryAfter?: number, data?: unknown) {
    super(message);
    this.name = "ApiError";
    this.code = code;
    this.status = status;
    this.retryAfter = retryAfter;
    this.data = data;
  }
}

/** retryAfterSeconds reads Retry-After in either form RFC 9110 allows. */
export function retryAfterSeconds(header: string | null): number | undefined {
  if (header === null) return undefined;
  if (/^\d+$/.test(header.trim())) return Number(header.trim());
  const at = Date.parse(header);
  return Number.isNaN(at) ? undefined : Math.max(0, (at - Date.now()) / 1000);
}

/**
 * apiErrorCode reads the panel's error code off a thrown error.
 *
 * Structural rather than `instanceof ApiError`: the shared package is imported
 * both by its package name and by relative path, and those resolve to separate
 * module instances with separate class identities. An `instanceof` check
 * silently returns false across that boundary, which turns "these credentials
 * were already revealed" into an unrecognised error.
 */
export function apiErrorCode(err: unknown): string | undefined {
  if (err instanceof Error && "code" in err) {
    const code = (err as { code?: unknown }).code;
    if (typeof code === "string" && code !== "") return code;
  }
  return undefined;
}

// Codes can carry a detail after a colon ("invalid_ip: 300.1.1.1"), which
// i18next would otherwise read as a namespace and cut off.
const literalKey = { nsSeparator: false, keySeparator: false } as const;

export function translateError(code: string): string {
  const key = `errors.${code}`;
  const translated = i18n.t(key, literalKey);
  if (translated !== key) return translated;
  const colon = code.indexOf(":");
  if (colon > 0) {
    const baseKey = `errors.${code.slice(0, colon)}`;
    const base = i18n.t(baseKey, literalKey);
    if (base !== baseKey) return `${base}: ${code.slice(colon + 1).trim()}`;
  }
  return code;
}

/**
 * RefreshResult is false only when the server rejected the refresh token.
 * "unavailable" means the refresh could not be reached, so the session stays.
 */
export type RefreshResult = boolean | "unavailable";

let getToken: () => string | null = () => null;
let getUserID: () => string | null = () => null;
let onUnauthorized: (() => void) | null = null;
let onRefresh: (() => Promise<RefreshResult>) | null = null;
let isRefreshing = false;
let isRedirecting = false;
let refreshQueue: Array<{ resolve: (ok: RefreshResult) => void }> = [];

export function setTokenGetter(fn: () => string | null, userID: () => string | null = () => null) {
  getToken = fn;
  getUserID = userID;
}

export function setOnUnauthorized(fn: () => void) {
  onUnauthorized = fn;
}

export function setOnRefresh(fn: () => Promise<RefreshResult>) {
  onRefresh = fn;
}

// Auth endpoints that should never trigger refresh/redirect loops
const AUTH_PATHS = [
  "/api/auth/login",
  "/api/auth/refresh",
  "/api/auth/logout",
  "/api/auth/verify-2fa",
  "/api/auth/impersonation-handoff",
];

function isAuthEndpoint(url: string): boolean {
  return AUTH_PATHS.some((p) => url.endsWith(p));
}

function redirectToLogin() {
  if (isRedirecting) return;
  isRedirecting = true;
  // Read the page first: clearing the session lets AuthGuard move to /login.
  const { pathname, search, hash } = window.location;
  onUnauthorized?.();
  if (pathname !== "/login") {
    // The login page says why the user is there and returns them to this page.
    window.location.href = `/login?reason=expired&next=${encodeURIComponent(pathname + search + hash)}`;
  }
}

// Decode JWT expiry without a library. Returns seconds until expiry, or -1 if unparseable.
function tokenSecondsLeft(token: string): number {
  try {
    const parts = token.split(".");
    if (parts.length !== 3) return -1;
    const payload = JSON.parse(atob(parts[1].replace(/-/g, "+").replace(/_/g, "/")));
    if (typeof payload.exp !== "number") return -1;
    return payload.exp - Math.floor(Date.now() / 1000);
  } catch {
    return -1;
  }
}

// Refresh margin: if the token expires within this many seconds, refresh proactively.
const REFRESH_MARGIN_SECONDS = 30;

async function ensureFreshToken(userID: string | null): Promise<void> {
  if (isRedirecting) return;

  const token = getToken();
  if (!token) return;

  const secondsLeft = tokenSecondsLeft(token);
  if (secondsLeft < 0) return; // can't parse — let the server decide
  if (secondsLeft > REFRESH_MARGIN_SECONDS) return; // still fresh

  // Token is about to expire, so refresh ahead of the request. When the refresh
  // is unavailable the token may still be valid, so the request goes out.
  const ok = await tryRefresh();
  checkUser(userID);
  if (!ok) {
    redirectToLogin();
    throw new Error(translateError("session_ended"));
  }
}

async function tryRefresh(): Promise<RefreshResult> {
  if (!onRefresh) return false;

  // If already redirecting, don't bother refreshing
  if (isRedirecting) return false;

  // If already refreshing, queue and wait for the result
  if (isRefreshing) {
    return new Promise<RefreshResult>((resolve) => {
      refreshQueue.push({ resolve });
    });
  }

  isRefreshing = true;
  try {
    const ok = await onRefresh();
    refreshQueue.forEach((q) => q.resolve(ok));
    refreshQueue = [];
    return ok;
  } catch {
    refreshQueue.forEach((q) => q.resolve(false));
    refreshQueue = [];
    return false;
  } finally {
    isRefreshing = false;
  }
}

// Refresh and response bodies can wait for another tab to switch accounts.
// Do not send an old account's mutation or return its data to the new one.
function checkUser(userID: string | null) {
  if (getUserID() !== userID) throw new Error(translateError("session_changed"));
}

async function request<T>(
  url: string,
  init?: RequestInit,
  defaultHeaders: Record<string, string> = { "Content-Type": "application/json" },
): Promise<ApiResponse<T>> {
  const userID = getUserID();
  const res = await rawRequest(url, init, defaultHeaders);
  checkUser(userID);
  // 204 No Content (and any empty body) carries no JSON to parse — several
  // DELETE endpoints (e.g. databases) return 204 on success. Calling
  // res.json() on an empty body throws "Unexpected end of JSON input", which
  // surfaced as a spurious failure on a delete that actually succeeded (the
  // retry then hit a *_not_found because the resource was already gone).
  if (res.status === 204) {
    return {} as ApiResponse<T>;
  }
  const text = await res.text();
  checkUser(userID);
  return (text ? JSON.parse(text) : {}) as ApiResponse<T>;
}

async function rawRequest(
  url: string,
  init?: RequestInit,
  defaultHeaders?: Record<string, string>,
): Promise<Response> {
  // If we're already redirecting to login, don't fire more requests
  if (isRedirecting) {
    throw new Error(translateError("session_ended"));
  }

  const userID = getUserID();

  // Proactively refresh if token is about to expire (avoids 401 console noise)
  if (!isAuthEndpoint(url)) {
    await ensureFreshToken(userID);
  }
  checkUser(userID);

  const token = getToken();
  const headers: Record<string, string> = {
    ...(defaultHeaders || {}),
    ...(init?.headers as Record<string, string>),
  };
  if (token) {
    headers["Authorization"] = `Bearer ${token}`;
  }

  let res = await fetch(url, { ...init, headers });
  checkUser(userID);

  // A wrong two-factor code can arrive on the original request or its retry.
  if (!isAuthEndpoint(url)) {
    let retried = false;
    while (res.status === 401) {
      const body = await res.clone().json().catch(() => null);
      checkUser(userID);
      if (body?.error === "invalid_2fa_code") break;
      if (!retried && token && !isRedirecting) {
        const refreshed = await tryRefresh();
        checkUser(userID);
        if (refreshed === "unavailable") {
          throw new ApiError(i18n.t("errors.session_refresh_unavailable"), "", 503);
        }
        const newToken = getToken();
        if (refreshed && newToken) {
          headers["Authorization"] = `Bearer ${newToken}`;
          retried = true;
          res = await fetch(url, { ...init, headers });
          checkUser(userID);
          continue;
        }
      }
      redirectToLogin();
      throw new Error(translateError("session_ended"));
    }
  }

  if (!res.ok) {
    // HTTP/2 carries no reason phrase, so statusText is empty there and a
    // proxy's plain-text 502 or 413 would otherwise surface as a blank error.
    let message = res.statusText || i18n.t("errors.http_status", { status: res.status });
    let code = "";
    let data: unknown;
    try {
      const json = await res.clone().json();
      if (json.error) {
        code = json.error;
        data = json.data;
        message = translateError(json.error);
        // A detail is the server's own reason, such as git's error from the
        // node. The code stays the stable identifier callers match on.
        if (typeof json.detail === "string" && json.detail !== "") {
          message = `${message}: ${json.detail}`;
        }
      }
    } catch {
      // Non-JSON endpoints still surface a useful HTTP status text.
    }
    checkUser(userID);
    throw new ApiError(message, code, res.status, retryAfterSeconds(res.headers.get("Retry-After")), data);
  }
  return res;
}

export function apiGet<T>(url: string) {
  return request<T>(url);
}

/**
 * fetchAllPages walks a paginated list endpoint to its last page. Lists
 * return 25 rows a page by default, so reading only the first one silently
 * drops every row after it.
 */
export async function fetchAllPages<T>(
  load: (page: number) => Promise<ApiResponse<T[]>>,
  signal?: AbortSignal,
): Promise<T[]> {
  // Per-request checks cannot detect a session change between pages.
  const userID = getUserID();
  const all: T[] = [];
  for (let page = 1; ; page++) {
    signal?.throwIfAborted();
    checkUser(userID);
    const r = await load(page);
    signal?.throwIfAborted();
    checkUser(userID);
    const rows = r.data ?? [];
    all.push(...rows);
    if (!r.meta || rows.length === 0 || page * r.meta.per_page >= r.meta.total) return all;
  }
}

export function apiPost<T>(url: string, body: unknown) {
  return request<T>(url, {
    method: "POST",
    body: JSON.stringify(body),
  });
}

export async function apiGetBlob(url: string) {
  const userID = getUserID();
  const res = await rawRequest(url);
  const disposition = res.headers.get("Content-Disposition") || "";
  const blob = await res.blob();
  checkUser(userID);
  return {
    blob,
    filename: filenameFromContentDisposition(disposition),
    contentType: res.headers.get("Content-Type") || "",
  };
}

/**
 * apiPostBinary sends a raw body with a Content-Range, for the archive upload.
 *
 * The blob is passed through untouched: the panel forwards the request body
 * straight into the destination node's staging slot, so wrapping it in JSON or
 * a form would put a multi-gigabyte archive back through everyone's memory on
 * the way.
 */
export function apiPostBinary<T>(url: string, body: Blob, contentRange: string) {
  return request<T>(
    url,
    { method: "POST", body },
    { "Content-Type": "application/octet-stream", "Content-Range": contentRange },
  );
}

export function apiPostForm<T>(url: string, body: FormData) {
  return request<T>(url, {
    method: "POST",
    body,
  }, {});
}

export function apiPut<T>(url: string, body: unknown) {
  return request<T>(url, {
    method: "PUT",
    body: JSON.stringify(body),
  });
}

export function apiPatch<T>(url: string, body: unknown) {
  return request<T>(url, {
    method: "PATCH",
    body: JSON.stringify(body),
  });
}

// apiDelete optionally accepts a body so callers can scope a delete
// without inventing a query-string ABI. The HTTP spec does not
// forbid request bodies on DELETE — every modern server (chi
// included) parses one when Content-Length > 0. Callers that don't
// need a body call this with one argument and the request goes out
// without a body / Content-Type.
export function apiDelete<T>(url: string, body?: unknown) {
  if (body === undefined) {
    return request<T>(url, { method: "DELETE" });
  }
  return request<T>(url, {
    method: "DELETE",
    body: JSON.stringify(body),
  });
}

function filenameFromContentDisposition(value: string): string | undefined {
  const utf8Match = value.match(/filename\*=UTF-8''([^;]+)/i);
  if (utf8Match?.[1]) {
    try {
      return decodeURIComponent(utf8Match[1].replace(/^"|"$/g, ""));
    } catch {
      return utf8Match[1].replace(/^"|"$/g, "");
    }
  }
  const match = value.match(/filename="?([^";]+)"?/i);
  return match?.[1];
}
