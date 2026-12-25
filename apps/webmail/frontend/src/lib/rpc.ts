// JMAP-shape RPC client for the webmail backend.
//
// Wire format mirrors the JMAP `MethodCall`/`MethodResponse` triples:
//   request  body: { using: string[], method_calls: [name, args, id][] }
//   response body: { method_responses: [name, body, id][], ... }
//
// The dispatcher on the server resolves back-references (values like
// `#0/ids`) so we don't have to.
//
// Auth: the session cookie travels automatically with `credentials: same-origin`.
// CSRF: we echo the `phpanel_webmail_csrf` cookie value in `X-CSRF-Token`
// for every POST.
//
// On HTTP 401 we throw a typed `RpcError('auth', 'unauthorized')` and send the
// browser to /login.

import { readCsrfToken } from "./csrf";

export type MethodCall = [name: string, args: Record<string, unknown>, id: string];
export type MethodResponse = [name: string, body: unknown, id: string];

export class RpcError extends Error {
  public readonly method: string;
  public readonly detail: string;
  public readonly status?: number;
  public readonly problemType?: string;
  constructor(
    method: string,
    detail: string,
    opts: { status?: number; problemType?: string } = {},
  ) {
    super(`${method}: ${detail}`);
    this.name = "RpcError";
    this.method = method;
    this.detail = detail;
    this.status = opts.status;
    this.problemType = opts.problemType;
  }
}

const USING = ["urn:phpanel:webmail:core"];

// redirectingToLogin latches so a burst of parallel in-flight calls that
// all 401 triggers exactly one navigation.
let redirectingToLogin = false;

// redirectToLogin bounces to the login screen on an unauthenticated
// response. The server session is commonly gone after a backend restart
// (a deploy) or idle expiry; without this the authenticated view stays
// mounted while every call fails, so the user has to sign out and back in
// by hand. A full navigation also re-fetches index.html, clearing any
// stale bundle. Guarded against looping on the login route itself.
function redirectToLogin(): void {
  if (typeof window === "undefined") return;
  if (window.location.pathname === "/login") {
    redirectingToLogin = false;
    return;
  }
  if (redirectingToLogin) return;
  redirectingToLogin = true;
  window.location.assign("/login");
}

// tabCsrfToken identifies the session this tab was loaded for. The cookies
// are shared by all tabs, so a login in another tab replaces them here too.
let tabCsrfToken = "";

export async function rpc(calls: MethodCall[]): Promise<MethodResponse[]> {
  const csrfToken = readCsrfToken();
  const isLogin = calls.some(([name]) => name === "Session/login");
  if (!isLogin) {
    if (tabCsrfToken && csrfToken && tabCsrfToken !== csrfToken) {
      // Do not mix the data of two mailboxes: load the new one.
      window.location.assign("/inbox");
      throw new RpcError("auth", "the session was replaced in another tab");
    }
    tabCsrfToken = csrfToken;
  }
  const res = await fetch("/api/rpc", {
    method: "POST",
    credentials: "same-origin",
    headers: {
      "Content-Type": "application/json",
      "X-CSRF-Token": csrfToken,
    },
    body: JSON.stringify({ using: USING, method_calls: calls }),
  });
  if (isLogin) tabCsrfToken = readCsrfToken();
  if (res.status === 401) {
    redirectToLogin();
    throw new RpcError("auth", "unauthorized", { status: 401 });
  }
  if (!res.ok) {
    let text = "";
    try {
      text = await res.text();
    } catch {
      // ignore
    }
    throw new RpcError("http", `${res.status}: ${text}`);
  }
  let parsed: unknown;
  try {
    parsed = await res.json();
  } catch {
    throw new RpcError("http", "invalid json response");
  }
  if (!parsed || typeof parsed !== "object") {
    throw new RpcError("http", "invalid response body");
  }
  const responses = (parsed as { method_responses?: MethodResponse[] }).method_responses;
  if (!Array.isArray(responses)) {
    throw new RpcError("http", "missing method_responses");
  }
  throwOnMethodProblem(responses);
  return responses;
}

// throwOnMethodProblem rejects the whole batch when any call in it came
// back as an RFC 7807 problem.
//
// The dispatcher answers HTTP 200 even when every method failed --
// per-method errors live in the args slot, not the status line. Callers
// read their payload out of that slot with a tolerant fallback
// (`body?.list ?? []`), so a problem body used to be indistinguishable
// from an empty result: the sidebar rendered no folders, the message
// list rendered "No messages", TanStack cached both as successes, and
// nothing retried. Failing loudly here is what lets a query retry and
// what lets the UI show its error state.
//
// The whole batch fails on one bad call by design: the calls in a batch
// are chained through back-references, so a failure in the first one
// leaves every later one reading a value that was never produced.
function throwOnMethodProblem(responses: MethodResponse[]): void {
  for (const [name, body] of responses) {
    if (body === null || typeof body !== "object") continue;
    const problem = rpcProblem(body as Record<string, unknown>);
    if (problem !== null) {
      throw new RpcError(name, problem.detail, {
        status: problem.status,
        problemType: problem.type,
      });
    }
  }
}

export async function call<T = unknown>(
  name: string,
  args: Record<string, unknown> = {},
  id: string = "0",
): Promise<T> {
  const responses = await rpc([[name, args, id]]);
  const matched = responses.find((r) => r[2] === id);
  if (!matched) {
    throw new RpcError(name, "no response");
  }
  // No problem check here: rpc() already rejected the batch if this
  // response carried one.
  return matched[1] as T;
}

function rpcProblem(body: Record<string, unknown>):
  | {
      type?: string;
      status?: number;
      detail: string;
    }
  | null {
  const type = typeof body.type === "string" ? body.type : undefined;
  const title = typeof body.title === "string" ? body.title : undefined;
  const detail = typeof body.detail === "string" ? body.detail : undefined;
  const status = typeof body.status === "number" ? body.status : undefined;

  if (type === "error") {
    return { type, status, detail: detail ?? title ?? "error" };
  }
  if (type !== undefined && title !== undefined) {
    return { type, status, detail: detail ?? title };
  }
  return null;
}

// ref builds a JMAP-style back-reference token. The dispatcher dereferences
// `#callId/path/...` to a value produced by an earlier call in the same batch.
export function ref(callId: string, ...path: string[]): string {
  return `#${callId}` + (path.length ? "/" + path.join("/") : "");
}
