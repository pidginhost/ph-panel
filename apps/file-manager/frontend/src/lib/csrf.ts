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

export function sessionRequest(method: string, init: RequestInit = {}): RequestInit {
  const headers = new Headers(init.headers);
  if (!["GET", "HEAD", "OPTIONS"].includes(method.toUpperCase())) {
    headers.set("X-CSRF-Token", readCSRFToken());
  }
  return { ...init, method, credentials: "include", headers };
}
