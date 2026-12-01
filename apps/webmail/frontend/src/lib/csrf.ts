// CSRF helper for the webmail RPC client.
//
// The server sets a non-HttpOnly cookie `phpanel_webmail_csrf` on login.
// Every mutating request (POST /api/rpc, file uploads, etc.) must echo
// the cookie value in the `X-CSRF-Token` header for the double-submit
// check on the server side. We read the cookie on demand so a fresh
// login after logout picks up the new token without a reload.

const CSRF_COOKIE = "phpanel_webmail_csrf";

export function readCsrfToken(): string {
  if (typeof document === "undefined" || !document.cookie) return "";
  const parts = document.cookie.split(";");
  for (const part of parts) {
    const trimmed = part.trim();
    if (!trimmed.startsWith(`${CSRF_COOKIE}=`)) continue;
    const raw = trimmed.slice(CSRF_COOKIE.length + 1);
    try {
      return decodeURIComponent(raw);
    } catch {
      return raw;
    }
  }
  return "";
}
