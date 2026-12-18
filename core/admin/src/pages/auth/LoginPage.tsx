import "./login-art.css";
import { useState } from "react";
import { Navigate, useLocation } from "react-router";
import { useTranslation } from "react-i18next";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { loginReturnPath, sessionExpired } from "@phpanel/core-shared/guards/login-return";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { OTPInput } from "@phpanel/core-shared/components/OTPInput";
import { Loader2, Shield, ArrowLeft, Lock } from "lucide-react";
import { Toaster } from "sonner";

export function LoginPage() {
  const { t } = useTranslation();
  const location = useLocation();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [otpCode, setOtpCode] = useState("");
  const [otpAttempt, setOtpAttempt] = useState(0);
  const [useBackupCode, setUseBackupCode] = useState(false);
  const [backupCode, setBackupCode] = useState("");

  const login = useAuthStore((s) => s.login);
  const verify2FA = useAuthStore((s) => s.verify2FA);
  const cancel2FA = useAuthStore((s) => s.cancel2FA);
  const logout = useAuthStore((s) => s.logout);
  const user = useAuthStore((s) => s.user);
  const isLoading = useAuthStore((s) => s.isLoading);
  const error = useAuthStore((s) => s.error);
  const isAuthenticated = useAuthStore((s) => s.isAuthenticated);
  const requires2FA = useAuthStore((s) => s.requires2FA);
  const clearError = useAuthStore((s) => s.clearError);
  const [adminError, setAdminError] = useState("");

  if (isAuthenticated && user?.role === "owner") {
    return <Navigate to={loginReturnPath(location)} replace />;
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setAdminError("");
    await login(username, password);

    const state = useAuthStore.getState();
    if (state.isAuthenticated && state.user && state.user.role !== "owner") {
      await logout();
      setAdminError(t("auth.adminOnly"));
    }
  }

  async function handleVerify2FA(code?: string) {
    const codeToVerify = code || (useBackupCode ? backupCode : otpCode);
    if (!codeToVerify) return;
    setAdminError("");
    await verify2FA(codeToVerify);

    const state = useAuthStore.getState();
    if (state.error) {
      // A full code left in the boxes is sent again on the next keystroke.
      setOtpCode("");
      setOtpAttempt((n) => n + 1);
    }
    if (state.isAuthenticated && state.user && state.user.role !== "owner") {
      await logout();
      setAdminError(t("auth.adminOnly"));
    }
  }

  function handleCancel2FA() {
    cancel2FA();
    setOtpCode("");
    setBackupCode("");
    setUseBackupCode(false);
  }

  const displayError = adminError || error;

  return (
    <div className="flex min-h-screen">
      {/* Left panel — admin branding: darker with amber accent stripe */}
      <div
        className="hidden lg:flex lg:w-[480px] xl:w-[560px] shrink-0 flex-col justify-between relative overflow-hidden"
        style={{ background: "hsl(230 25% 9%)" }}
      >
        {/* Amber top stripe — admin indicator */}
        <div className="h-1 w-full bg-amber-500/80" />

        <div className="p-10 flex-1 flex flex-col justify-between">
          <div>
            <div className="flex items-center gap-2.5 mb-4">
              <div className="h-8 w-8 rounded-md bg-white/8 flex items-center justify-center">
                <Shield className="h-4 w-4 text-amber-400/90" />
              </div>
              <span className="text-lg font-semibold tracking-tight text-white/90">
                PH Panel
              </span>
            </div>
            <div className="inline-flex items-center gap-1.5 px-2 py-0.5 rounded bg-amber-500/10 border border-amber-500/20 mb-14">
              <Lock className="h-3 w-3 text-amber-400/70" />
              <span className="text-[11px] font-medium tracking-wide text-amber-300/80">
                {t("auth.adminArea")}
              </span>
            </div>

            <h1 className="text-3xl font-semibold tracking-tight text-white leading-tight mb-3">
              {t("auth.adminWelcomeTitle")}
            </h1>
            <p className="text-sm leading-relaxed text-white/40 max-w-sm">
              {t("auth.adminWelcomeDescription")}
            </p>
          </div>
          <div aria-hidden="true" className="panel-art" />
          <p className="text-xs text-white/20">
            {t("auth.copyright")}
          </p>
        </div>
      </div>

      {/* Right panel — form */}
      <div className="flex-1 flex items-center justify-center p-6 bg-background">
        <div className="w-full max-w-sm">
          {/* Mobile header */}
          <div className="flex items-center gap-2 mb-8 lg:hidden">
            <div className="h-8 w-8 rounded-md bg-foreground/5 flex items-center justify-center">
              <Shield className="h-4 w-4 text-foreground/60" />
            </div>
            <div>
              <span className="text-lg font-semibold tracking-tight block leading-tight">
                PH Panel
              </span>
              <span className="text-[10px] font-medium text-amber-600 dark:text-amber-400 tracking-wide">
                {t("auth.adminArea")}
              </span>
            </div>
          </div>

          {requires2FA ? (
            /* 2FA verification — admin style */
            <div className="animate-in fade-in slide-in-from-right-4 duration-200">
              <div className="flex items-center gap-3 mb-6">
                <div className="h-9 w-9 rounded-md bg-amber-500/10 border border-amber-500/15 flex items-center justify-center">
                  <Shield className="h-4 w-4 text-amber-600 dark:text-amber-400" />
                </div>
                <div>
                  <h2 className="text-lg font-semibold tracking-tight">
                    {t("twoFactor.loginTitle")}
                  </h2>
                  <p className="text-xs text-muted-foreground">
                    {useBackupCode
                      ? t("twoFactor.backupCodeDescription")
                      : t("twoFactor.loginDescription")}
                  </p>
                </div>
              </div>

              {displayError && (
                <div role="alert" className="text-sm text-destructive bg-destructive/5 border border-destructive/20 rounded-md px-3 py-2.5 mb-4">
                  {displayError}
                </div>
              )}

              {useBackupCode ? (
                <form
                  onSubmit={(e) => {
                    e.preventDefault();
                    handleVerify2FA();
                  }}
                  className="space-y-3"
                >
                  <Input
                    value={backupCode}
                    onChange={(e) => {
                      setBackupCode(e.target.value);
                      clearError();
                    }}
                    placeholder={t("twoFactor.backupCodePlaceholder")}
                    aria-label={t("twoFactor.backupCodePlaceholder")}
                    autoFocus
                    autoComplete="off"
                    className="h-10 text-center font-mono tracking-widest"
                  />
                  <Button
                    type="submit"
                    className="w-full h-10"
                    disabled={isLoading || !backupCode}
                  >
                    {isLoading && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
                    {isLoading ? t("auth.signingIn") : t("auth.signIn")}
                  </Button>
                </form>
              ) : (
                <div className="space-y-3">
                  <OTPInput
                    // A new key remounts the boxes, which puts focus back on the first one.
                    key={otpAttempt}
                    value={otpCode}
                    onChange={(val) => {
                      setOtpCode(val);
                      clearError();
                      setAdminError("");
                    }}
                    onComplete={(code) => handleVerify2FA(code)}
                    disabled={isLoading}
                  />
                  {isLoading && (
                    <div className="flex justify-center">
                      <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" />
                    </div>
                  )}
                </div>
              )}

              <div className="mt-5 flex flex-col items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => {
                    setUseBackupCode(!useBackupCode);
                    clearError();
                    setOtpCode("");
                    setBackupCode("");
                  }}
                  className="text-xs text-muted-foreground hover:text-foreground transition-colors duration-150"
                >
                  {useBackupCode
                    ? t("twoFactor.useAuthenticator")
                    : t("twoFactor.useBackupCode")}
                </button>
                <button
                  type="button"
                  onClick={handleCancel2FA}
                  className="text-xs text-muted-foreground/60 hover:text-foreground flex items-center gap-1 transition-colors duration-150"
                >
                  <ArrowLeft className="h-3 w-3" />
                  {t("twoFactor.cancel")}
                </button>
              </div>
            </div>
          ) : (
            /* Password login */
            <div className="animate-in fade-in duration-150">
              <div className="mb-8">
                <h2 className="text-xl font-semibold tracking-tight mb-1">
                  {t("auth.signInTitle")}
                </h2>
                <p className="text-sm text-muted-foreground">
                  {t("auth.adminSignInSubtitle")}
                </p>
              </div>

              <form onSubmit={handleSubmit} className="space-y-4">
                {displayError ? (
                  <div role="alert" className="text-sm text-destructive bg-destructive/5 border border-destructive/20 rounded-md px-3 py-2.5">
                    {displayError}
                  </div>
                ) : sessionExpired(location) && (
                  <div role="status" className="text-sm text-muted-foreground bg-muted border rounded-md px-3 py-2.5">
                    {t("errors.session_ended")}
                  </div>
                )}

                <div className="space-y-1.5">
                  <Label htmlFor="username" className="text-xs font-medium text-muted-foreground">
                    {t("auth.username")}
                  </Label>
                  <Input
                    id="username"
                    value={username}
                    onChange={(e) => setUsername(e.target.value)}
                    placeholder={t("auth.usernamePlaceholder")}
                    autoFocus
                    autoComplete="username"
                    className="h-10"
                  />
                </div>

                <div className="space-y-1.5">
                  <Label htmlFor="password" className="text-xs font-medium text-muted-foreground">
                    {t("auth.password")}
                  </Label>
                  <Input
                    id="password"
                    type="password"
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    autoComplete="current-password"
                    className="h-10"
                  />
                </div>

                <Button
                  type="submit"
                  className="w-full h-10 mt-2"
                  disabled={isLoading || !username || !password}
                >
                  {isLoading && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
                  {isLoading ? t("auth.signingIn") : t("auth.signIn")}
                </Button>
              </form>
            </div>
          )}

          <p className="text-xs text-muted-foreground/60 text-center mt-8 lg:hidden">
            {t("auth.copyright")}
          </p>
        </div>
      </div>
      {/* AppShell's toaster unmounts on sign-out; this one replays a toast
          raised just before it, such as "password changed, sign in again". */}
      <Toaster position="bottom-right" richColors containerAriaLabel={t("auth.adminNotifications")} />
    </div>
  );
}
