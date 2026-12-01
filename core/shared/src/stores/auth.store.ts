import { create } from "zustand";
import { persist } from "zustand/middleware";
import type { User } from "../lib/types";
import * as authApi from "../lib/api/auth";
import { isTwoFactorChallenge } from "../lib/api/auth";
import * as twoFactorApi from "../lib/api/two-factor";
import { apiErrorCode, setTokenGetter, setOnUnauthorized, setOnRefresh, type RefreshResult } from "../lib/api/client";
import { usePreferencesStore } from "./preferences.store";
import i18n from "../i18n";

interface AuthState {
  user: User | null;
  accessToken: string | null;
  refreshToken: string | null;
  isAuthenticated: boolean;
  isLoading: boolean;
  error: string | null;

  // Two-factor authentication
  requires2FA: boolean;
  challengeToken: string | null;

  // Impersonation. Owners hand off from the admin SPA to the account
  // SPA; resellers may start on the same account origin. The operator
  // is redirected to the account SPA, which exchanges a one-time code
  // and calls acceptImpersonation here. impersonationReturnUrl is the
  // management origin where stopImpersonating sends them back.
  isImpersonating: boolean;
  impersonationReturnUrl: string | null;

  login: (username: string, password: string) => Promise<void>;
  verify2FA: (code: string) => Promise<void>;
  cancel2FA: () => void;
  logout: () => Promise<void>;
  refresh: () => Promise<void>;
  clearError: () => void;
  acceptImpersonation: (
    user: User,
    accessToken: string,
    refreshToken: string,
    returnUrl: string,
  ) => void;
  prepareImpersonationHandoff: (accountURL: string) => void;
  stopImpersonating: () => Promise<void>;
}

const originSessionKey = "phpanel-impersonation-origin-session";
const authStorageKey = "phpanel-auth";

interface OriginSession {
  user: User;
  accessToken: string;
  refreshToken: string;
}

function sameOrigin(url: string): boolean {
  if (typeof window === "undefined" || !url) return false;
  try {
    return new URL(url, window.location.href).origin === window.location.origin;
  } catch {
    return false;
  }
}

function saveOriginSession(accountURL: string, session: OriginSession | null) {
  if (typeof window === "undefined") return;
  try {
    if (!session || !sameOrigin(accountURL)) {
      clearOriginSession();
      return;
    }
    window.sessionStorage.setItem(originSessionKey, JSON.stringify(session));
  } catch {
    // If tab storage is unavailable, fall back to the cross-origin flow:
    // stopImpersonating will clear the tenant session and redirect.
  }
}

function clearOriginSession() {
  if (typeof window === "undefined") return;
  try {
    window.sessionStorage.removeItem(originSessionKey);
  } catch {
    // Storage can be disabled by policy; missing cleanup only affects
    // same-tab restoration, never the server-side handoff.
  }
}

function takeOriginSession(): OriginSession | null {
  if (typeof window === "undefined") return null;
  try {
    const raw = window.sessionStorage.getItem(originSessionKey);
    window.sessionStorage.removeItem(originSessionKey);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<OriginSession>;
    if (!parsed.user || !parsed.accessToken || !parsed.refreshToken) return null;
    return {
      user: parsed.user,
      accessToken: parsed.accessToken,
      refreshToken: parsed.refreshToken,
    };
  } catch {
    return null;
  }
}

export const useAuthStore = create<AuthState>()(
  persist(
    (set, get) => {
      // Wire token getter for API client
      setTokenGetter(() => get().accessToken, () => get().user?.id ?? null);

      let pendingRefresh: Promise<RefreshResult> | null = null;
      const refreshSession = (): Promise<RefreshResult> => {
        if (pendingRefresh) return pendingRefresh;
        const attemptedToken = get().refreshToken;
        if (!attemptedToken) return Promise.resolve(false);

        // Storage events arrive after writes. A lock must cover reading the
        // persisted token, rotating it, and publishing its replacement.
        pendingRefresh = (async () => {
          try {
            if (!navigator.locks) return false;
            return await navigator.locks.request(authStorageKey, async () => {
              await syncPersistedSession();
              if (get().refreshToken !== attemptedToken) return !!get().accessToken;
              let data: Awaited<ReturnType<typeof authApi.refresh>>["data"];
              // Only a 401 or 403 says the token is dead. A network error, a
              // proxy 502 or a 429 must not sign the user out.
              let unavailable = true;
              try {
                const res = await fetch("/api/auth/refresh", {
                  method: "POST",
                  headers: { "Content-Type": "application/json" },
                  body: JSON.stringify({ refresh_token: attemptedToken }),
                });
                if (res.ok) data = (await res.json()).data;
                unavailable = !res.ok && res.status !== 401 && res.status !== 403;
              } catch {
                // A failed request still needs the shared-state check below
                // before it can sign out the session that attempted it.
              }
              // A logout or a new login can replace the session while the
              // request is in flight; its response must not restore it.
              await syncPersistedSession();
              if (get().refreshToken !== attemptedToken) return !!get().accessToken;
              if (!data?.access_token || !data?.refresh_token) return unavailable ? "unavailable" : false;
              set({ user: data.user, accessToken: data.access_token, refreshToken: data.refresh_token });
              return true;
            });
          } catch {
            return false;
          }
        })().finally(() => { pendingRefresh = null; });
        return pendingRefresh;
      };
      // Raw fetch in refreshSession avoids the API client's 401 retry loop.
      setOnRefresh(refreshSession);

      // Clear auth state on 401 after refresh fails
      // The redirect to /login is handled by the API client itself
      setOnUnauthorized(() => {
        saveOriginSession("", null);
        set({
          user: null,
          accessToken: null,
          refreshToken: null,
          isAuthenticated: false,
          requires2FA: false,
          challengeToken: null,
          isImpersonating: false,
          impersonationReturnUrl: null,
        });
      });

      return {
        user: null,
        accessToken: null,
        refreshToken: null,
        isAuthenticated: false,
        isLoading: false,
        error: null,
        requires2FA: false,
        challengeToken: null,
        isImpersonating: false,
        impersonationReturnUrl: null,

        login: async (username, password) => {
          set({ isLoading: true, error: null, requires2FA: false, challengeToken: null });
          try {
            const resp = await authApi.login(username, password);
            if (resp.data) {
              if (isTwoFactorChallenge(resp.data)) {
                set({
                  requires2FA: true,
                  challengeToken: resp.data.challenge_token,
                  isLoading: false,
                });
                return;
              }

              set({
                user: resp.data.user,
                accessToken: resp.data.access_token,
                refreshToken: resp.data.refresh_token,
                isAuthenticated: true,
                isLoading: false,
              });
            }
          } catch (err) {
            set({
              error: err instanceof Error && err.message ? err.message : i18n.t("auth.signInFailed"),
              isLoading: false,
            });
          }
        },

        verify2FA: async (code) => {
          const { challengeToken } = get();
          if (!challengeToken) return;

          set({ isLoading: true, error: null });
          try {
            const resp = await twoFactorApi.verify2FA(challengeToken, code);
            if (resp.data) {
              set({
                user: resp.data.user,
                accessToken: resp.data.access_token,
                refreshToken: resp.data.refresh_token,
                isAuthenticated: true,
                isLoading: false,
                requires2FA: false,
                challengeToken: null,
              });
            }
          } catch (err) {
            set({
              error: err instanceof Error && err.message ? err.message : i18n.t("twoFactor.verifyFailed"),
              isLoading: false,
            });
            // No code can pass an expired challenge, so show the password form again.
            if (apiErrorCode(err) === "invalid_challenge_token") {
              set({ requires2FA: false, challengeToken: null });
            }
          }
        },

        cancel2FA: () => {
          set({
            requires2FA: false,
            challengeToken: null,
            error: null,
          });
        },

        logout: async () => {
          const { refreshToken } = get();
          if (refreshToken) {
            try {
              await authApi.logout(refreshToken);
            } catch {
              // Ignore logout errors
            }
          }
          saveOriginSession("", null);
          set({
            user: null,
            accessToken: null,
            refreshToken: null,
            isAuthenticated: false,
            requires2FA: false,
            challengeToken: null,
            isImpersonating: false,
            impersonationReturnUrl: null,
          });
        },

        refresh: async () => {
          if (!await refreshSession()) {
            set(signedOutState);
          }
        },

        acceptImpersonation: (targetUser, targetAccess, targetRefresh, returnUrl) => {
          // Establish the impersonated tenant session in this (account
          // SPA) origin. Same-origin reseller sessions were saved before
          // redirect; owner sessions live on the admin origin and are not
          // visible here.
          if (!sameOrigin(returnUrl)) {
            clearOriginSession();
          }
          set({
            user: targetUser,
            accessToken: targetAccess,
            refreshToken: targetRefresh,
            isAuthenticated: true,
            isImpersonating: true,
            impersonationReturnUrl: returnUrl || null,
            requires2FA: false,
            challengeToken: null,
            error: null,
          });
        },

        prepareImpersonationHandoff: (accountURL) => {
          const { user, accessToken, refreshToken, isAuthenticated } = get();
          if (!isAuthenticated || !user || !accessToken || !refreshToken) {
            saveOriginSession(accountURL, null);
            return;
          }
          saveOriginSession(accountURL, { user, accessToken, refreshToken });
        },

        stopImpersonating: async () => {
          const { impersonationReturnUrl, refreshToken, isImpersonating } = get();
          if (isImpersonating && refreshToken) {
            await authApi.logout(refreshToken).catch(() => {
              // Local exit must not depend on the best-effort server
              // revoke; the refresh token is discarded below either way.
            });
          }
          const originSession = impersonationReturnUrl && sameOrigin(impersonationReturnUrl)
            ? takeOriginSession()
            : null;
          if (!originSession) {
            clearOriginSession();
          }
          if (originSession) {
            set({
              user: originSession.user,
              accessToken: originSession.accessToken,
              refreshToken: originSession.refreshToken,
              isAuthenticated: true,
              isImpersonating: false,
              impersonationReturnUrl: null,
              requires2FA: false,
              challengeToken: null,
            });
            return;
          }
          // Discard the impersonated session. The caller (AppShell)
          // redirects the browser to impersonationReturnUrl; owner
          // sessions are still live on the admin origin.
          set({
            user: null,
            accessToken: null,
            refreshToken: null,
            isAuthenticated: false,
            isImpersonating: false,
            impersonationReturnUrl: null,
            requires2FA: false,
            challengeToken: null,
          });
        },

        clearError: () => set({ error: null }),
      };
    },
    {
      name: authStorageKey,
      partialize: (state) => ({
        user: state.user,
        accessToken: state.accessToken,
        refreshToken: state.refreshToken,
        isAuthenticated: state.isAuthenticated,
        isImpersonating: state.isImpersonating,
        impersonationReturnUrl: state.impersonationReturnUrl,
      }),
    },
  ),
);

const signedOutState = {
  user: null,
  accessToken: null,
  refreshToken: null,
  isAuthenticated: false,
  requires2FA: false,
  challengeToken: null,
  isImpersonating: false,
  impersonationReturnUrl: null,
};

// Preferences belong to one user. Every way the user can change (sign-in,
// sign-out, impersonation, another tab) passes through here.
useAuthStore.subscribe((state, previous) => {
  if (state.user?.id === previous.user?.id) return;
  const preferences = usePreferencesStore.getState();
  preferences.reset();
  if (state.user) void preferences.load();
});

async function syncPersistedSession() {
  if (localStorage.getItem(authStorageKey) === null) {
    clearOriginSession();
    useAuthStore.setState(signedOutState);
  } else {
    await useAuthStore.persist.rehydrate();
  }
}

if (typeof window !== "undefined") {
  window.addEventListener("storage", (event) => {
    if (event.storageArea && event.storageArea !== localStorage) return;
    if (event.key === authStorageKey || event.key === null) void syncPersistedSession();
  });
}
