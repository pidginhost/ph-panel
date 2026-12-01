import { apiGet, apiPost } from "./client";

export interface TwoFactorStatus {
  enabled: boolean;
  backup_codes_left: number;
}

export interface TwoFactorSetup {
  secret: string;
  qr_code: string;
  url: string;
}

export interface TwoFactorEnableResponse {
  backup_codes: string[];
}

export interface TwoFactorBackupCodesResponse {
  backup_codes: string[];
}

export interface TwoFactorChallengeResponse {
  requires_2fa: boolean;
  challenge_token: string;
}

export function getStatus() {
  return apiGet<TwoFactorStatus>("/api/auth/2fa/status");
}

export function setup() {
  return apiPost<TwoFactorSetup>("/api/auth/2fa/setup", {});
}

export function enable(code: string) {
  return apiPost<TwoFactorEnableResponse>("/api/auth/2fa/enable", { code });
}

export function disable(code: string) {
  return apiPost<{ status: string }>("/api/auth/2fa/disable", { code });
}

export function regenerateBackupCodes(code: string) {
  return apiPost<TwoFactorBackupCodesResponse>("/api/auth/2fa/backup-codes", {
    code,
  });
}

export function verify2FA(challengeToken: string, code: string) {
  return apiPost<{
    access_token: string;
    refresh_token: string;
    user: import("../types").User;
  }>("/api/auth/verify-2fa", {
    challenge_token: challengeToken,
    code,
  });
}
