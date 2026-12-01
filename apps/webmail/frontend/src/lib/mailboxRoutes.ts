const ROUTE_PARAM_PREFIX = "m~";

export function inboxMailboxURL(mailboxID: string | undefined): string {
  if (!mailboxID || mailboxID === "INBOX") {
    return "/inbox";
  }
  return `/inbox/${mailboxRouteParam(mailboxID)}`;
}

export function inboxThreadURL(mailboxID: string, threadID: string): string {
  return `/inbox/${mailboxRouteParam(mailboxID)}/${threadRouteParam(threadID)}`;
}

export function mailboxRouteParam(mailboxID: string): string {
  return encodeRouteParam(mailboxID);
}

export function threadRouteParam(threadID: string): string {
  return encodeRouteParam(threadID);
}

export function mailboxIDFromRouteParam(param: string | undefined): string | undefined {
  return decodeRouteParam(param);
}

export function threadIDFromRouteParam(param: string | undefined): string | undefined {
  return decodeRouteParam(param);
}

function encodeRouteParam(value: string): string {
  const bytes = new TextEncoder().encode(value);
  let raw = "";
  for (const byte of bytes) {
    raw += String.fromCharCode(byte);
  }
  return `${ROUTE_PARAM_PREFIX}${btoa(raw)
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/g, "")}`;
}

function decodeRouteParam(param: string | undefined): string | undefined {
  if (!param) {
    return undefined;
  }
  if (!param.startsWith(ROUTE_PARAM_PREFIX)) {
    return param;
  }
  const encoded = param.slice(ROUTE_PARAM_PREFIX.length);
  if (!/^[A-Za-z0-9_-]+$/.test(encoded)) {
    return param;
  }
  try {
    const padded = encoded + "=".repeat((4 - (encoded.length % 4)) % 4);
    const raw = atob(padded.replace(/-/g, "+").replace(/_/g, "/"));
    const bytes = new Uint8Array(raw.length);
    for (let i = 0; i < raw.length; i++) {
      bytes[i] = raw.charCodeAt(i);
    }
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  } catch {
    return param;
  }
}
