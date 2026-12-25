const COOKIE_NAME = "phpanel_file-manager_csrf";

export function readCSRFToken(cookieHeader?: string): string {
  const source = cookieHeader ?? (typeof document === "undefined" ? "" : document.cookie);
  for (const part of source.split(";")) {
    const [rawName, ...rawValue] = part.trim().split("=");
    if (rawName === COOKIE_NAME) {
      const value = rawValue.join("=");
      try {
        return decodeURIComponent(value);
      } catch {
        return value;
      }
    }
  }
  return "";
}

let account = "";

// Pins this page to the account it was opened for. The session cookie can move
// to another account when the app is opened again in the same browser.
export function setSessionAccount(id: string | undefined): void {
  account = id ?? "";
}

export function sessionRequest(method: string, init: RequestInit = {}): RequestInit {
  const headers = new Headers(init.headers);
  if (!["GET", "HEAD", "OPTIONS"].includes(method.toUpperCase())) {
    headers.set("X-CSRF-Token", readCSRFToken());
  }
  if (account) headers.set("X-Account-ID", account);
  return { ...init, method, credentials: "include", headers };
}
