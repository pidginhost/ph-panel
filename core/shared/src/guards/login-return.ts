import type { Location } from "react-router";

/**
 * loginReturnPath is where a login page sends the user after sign-in: the page
 * AuthGuard bounced them from (state.from), or the page a session expiry left
 * (?next=). Anything else goes to the dashboard.
 */
export function loginReturnPath(location: Pick<Location, "state" | "search">): string {
  const from = (location.state as { from?: { pathname?: string; search?: string; hash?: string } } | null)?.from;
  const next = from?.pathname
    ? from.pathname + (from.search ?? "") + (from.hash ?? "")
    : new URLSearchParams(location.search).get("next");
  if (!next?.startsWith("/")) return "/";
  // Only a path on this site. The browser's own parser decides, because it
  // reads "//host", "/\host" and "/<tab>/host" as another site.
  try {
    const url = new URL(next, window.location.origin);
    if (url.origin !== window.location.origin) return "/";
    // "/.//host" is on this site, but the parser leaves "//host", which is not.
    if (url.pathname.startsWith("//")) return "/";
    // Back to the login page would only bounce the user once more.
    if (decodeURIComponent(url.pathname).replace(/\/+$/, "").toLowerCase() === "/login") return "/";
    return url.pathname + url.search + url.hash;
  } catch {
    return "/";
  }
}

/** sessionExpired is true when the visitor reached the login page because the session ended. */
export function sessionExpired(location: Pick<Location, "search">): boolean {
  return new URLSearchParams(location.search).get("reason") === "expired";
}
