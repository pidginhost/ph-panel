import { apiPost } from "./client";
import type { User } from "../types";

interface LoginResponse {
  access_token: string;
  refresh_token: string;
  user: User;
}

interface TwoFactorChallengeResponse {
  requires_2fa: true;
  challenge_token: string;
}

export type LoginResult = LoginResponse | TwoFactorChallengeResponse;

function isTwoFactorChallenge(
  data: LoginResult,
): data is TwoFactorChallengeResponse {
  return "requires_2fa" in data && data.requires_2fa === true;
}

export { isTwoFactorChallenge };

export function login(username: string, password: string) {
  return apiPost<LoginResult>("/api/auth/login", { username, password });
}

export function refresh(refreshToken: string) {
  return apiPost<LoginResponse>("/api/auth/refresh", {
    refresh_token: refreshToken,
  });
}

export function logout(refreshToken: string) {
  return apiPost<void>("/api/auth/logout", { refresh_token: refreshToken });
}

export interface ImpersonationHandoffResponse {
  access_token: string;
  refresh_token: string;
  user: User;
  // Origin to return the operator to when they stop impersonating
  // (their own management UI), chosen server-side by the actor's role.
  return_url: string;
}

// startImpersonation redirects the operator's browser to the account
// SPA to assume a tenant, carrying the one-time handoff code in the
// query string. A full-document navigation (not router navigation) is
// required because the account SPA is a different origin. The code is
// single-use and short-lived, so its presence in the URL is acceptable.
export function startImpersonation(accountURL: string, handoffCode: string) {
  const base = accountURL.replace(/\/+$/, "");
  window.location.href = `${base}/impersonate?code=${encodeURIComponent(handoffCode)}`;
}

// impersonationHandoff exchanges a one-time code (minted by the
// owner/reseller impersonate endpoints and passed via the redirect URL)
// for an impersonated tenant session. Unauthenticated: the single-use
// code is the capability. See core/internal/impersonation.
export function impersonationHandoff(code: string) {
  return apiPost<ImpersonationHandoffResponse>(
    "/api/auth/impersonation-handoff",
    { code },
  );
}
