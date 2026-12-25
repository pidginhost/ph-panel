// Login screen for the webmail SPA.
//
// Calls `Session/login` over the JMAP-shape RPC dispatcher. On success the
// server sets the session and CSRF cookies on the response; the browser
// applies them before we navigate, so the very next request to /inbox
// already carries auth. On failure we surface the server's error detail
// (an RpcError thrown by lib/rpc) in an aria-live region so screen readers
// announce it.
//
// React Router ships its hooks from the `react-router` package; there is
// no longer a separate `react-router-dom` import for `useNavigate`.

import { useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "react-router";
import { call, RpcError } from "@/lib/rpc";
import type { SessionLoginOut } from "@/lib/types";
import { invalidateDisplayDensityQuery } from "@/app/displayDensity";
import { invalidateThemeQueries } from "@/app/theme";
import { invalidateCollapsedFoldersQuery } from "@/features/inbox/collapsedFolders";
import { useAuth } from "./authStore";
import { clearAccountState } from "./clearAccountState";

export default function Login() {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [remember, setRemember] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const nav = useNavigate();
  const queryClient = useQueryClient();
  const setOwnerEmail = useAuth((s) => s.setOwnerEmail);
  const { t } = useTranslation();

  async function onSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const body = await call<SessionLoginOut>("Session/login", {
        email,
        password,
        remember,
      });
      // The previous session may have expired without a sign-out.
      clearAccountState(queryClient);
      setOwnerEmail(body.email);
      invalidateCollapsedFoldersQuery(queryClient);
      invalidateThemeQueries(queryClient);
      invalidateDisplayDensityQuery(queryClient);
      nav("/inbox");
    } catch (err: unknown) {
      if (err instanceof RpcError) {
        setError(err.detail);
      } else if (err instanceof Error) {
        setError(err.message);
      } else {
        setError(t("auth.failed"));
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="relative flex min-h-screen items-center justify-center overflow-hidden bg-background p-6 text-foreground">
      {/* Ambient indigo glow so the auth screen is not a flat slab. */}
      <div
        aria-hidden="true"
        className="pointer-events-none absolute -top-40 left-1/2 size-[36rem] -translate-x-1/2 rounded-full bg-primary/15 blur-3xl"
      />
      <form
        onSubmit={onSubmit}
        className="relative w-full max-w-sm space-y-5 rounded-2xl border border-border bg-card p-8 text-card-foreground shadow-xl"
        aria-label={t("auth.formLabel")}
        noValidate
      >
        <div className="space-y-1">
          <div className="flex size-11 items-center justify-center rounded-xl bg-primary text-lg text-primary-foreground shadow-sm">
            <span aria-hidden="true">✉</span>
          </div>
          <h1 className="pt-3 text-2xl font-semibold tracking-tight">
            PH Panel Webmail
          </h1>
          <p className="text-sm text-muted-foreground">{t("auth.subtitle")}</p>
        </div>
        <label className="block">
          <span className="text-sm font-medium">{t("auth.email")}</span>
          <input
            type="email"
            required
            autoComplete="username"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            className="mt-1.5 w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/40"
          />
        </label>
        <label className="block">
          <span className="text-sm font-medium">{t("auth.password")}</span>
          <input
            type="password"
            required
            autoComplete="current-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            className="mt-1.5 w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/40"
          />
        </label>
        <label className="flex items-center gap-2 text-sm text-muted-foreground">
          <input
            type="checkbox"
            checked={remember}
            onChange={(e) => setRemember(e.target.checked)}
            className="size-4 rounded border-input accent-[hsl(var(--primary))]"
          />
          {t("auth.remember")}
        </label>
        {error !== null && (
          <p
            role="alert"
            className="rounded-lg bg-destructive/10 px-3 py-2 text-sm text-destructive"
          >
            {error}
          </p>
        )}
        <button
          type="submit"
          disabled={busy}
          className="w-full rounded-lg bg-primary px-3 py-2.5 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 hover:shadow disabled:opacity-60"
        >
          {busy ? t("auth.signingIn") : t("auth.signIn")}
        </button>
      </form>
    </main>
  );
}
