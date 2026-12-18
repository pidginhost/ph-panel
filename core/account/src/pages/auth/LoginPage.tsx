import "./login-art.css";
import { useState, useEffect } from "react";
import { Navigate, useLocation } from "react-router";
import { useTranslation } from "react-i18next";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { useWhitelabelStore } from "@phpanel/core-shared/stores/whitelabel.store";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";
import { loginReturnPath, sessionExpired } from "@phpanel/core-shared/guards/login-return";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { OTPInput } from "@phpanel/core-shared/components/OTPInput";
import { Loader2, Server, ShieldCheck, ArrowLeft, Mail, Phone, Globe } from "lucide-react";
import { Toaster } from "sonner";

export function LoginPage() {
  const { t } = useTranslation();
  const location = useLocation();
  const theme = usePreferencesStore((s) => s.theme);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [otpCode, setOtpCode] = useState("");
  const [otpAttempt, setOtpAttempt] = useState(0);
  const [useBackupCode, setUseBackupCode] = useState(false);
  const [backupCode, setBackupCode] = useState("");

  const login = useAuthStore((s) => s.login);
  const verify2FA = useAuthStore((s) => s.verify2FA);
  const cancel2FA = useAuthStore((s) => s.cancel2FA);
  const isLoading = useAuthStore((s) => s.isLoading);
  const error = useAuthStore((s) => s.error);
  const isAuthenticated = useAuthStore((s) => s.isAuthenticated);
  const requires2FA = useAuthStore((s) => s.requires2FA);
  const clearError = useAuthStore((s) => s.clearError);

  const wl = useWhitelabelStore((s) => s.settings);
  const fetchPublic = useWhitelabelStore((s) => s.fetchPublic);

  useEffect(() => {
    fetchPublic();
  }, [fetchPublic]);

  const brandName = wl?.brand_name || "PH Panel";
  const logoUrl = wl?.logo_url;
  const accentColor = wl?.primary_color;
  const contactEmail = wl?.contact_email;
  const contactPhone = wl?.contact_phone;
  const contactUrl = wl?.contact_url;

  if (isAuthenticated) {
    return <Navigate to={loginReturnPath(location)} replace />;
  }

  async function handleLoginSubmit(e: React.FormEvent) {
    e.preventDefault();
    await login(username, password);
  }

  async function handleVerify2FA(code?: string) {
    const codeToVerify = code || (useBackupCode ? backupCode : otpCode);
    if (!codeToVerify) return;
    await verify2FA(codeToVerify);
    // Empty the boxes after a rejected code; the remount focuses the first one.
    if (!useBackupCode && useAuthStore.getState().error) {
      setOtpCode("");
      setOtpAttempt((n) => n + 1);
    }
  }

  function handleCancel2FA() {
    cancel2FA();
    setOtpCode("");
    setBackupCode("");
    setUseBackupCode(false);
  }

  const hasContact = contactEmail || contactPhone || contactUrl;
  let contactHost = contactUrl;
  try { if (contactUrl) contactHost = new URL(contactUrl).hostname; } catch { /* show the value as typed */ }

  return (
    <div className="flex min-h-screen">
      {/* Left panel — whitelabel branding */}
      <div
        className="hidden lg:flex lg:w-[480px] xl:w-[560px] shrink-0 flex-col justify-between p-10"
        style={{ background: accentColor || "hsl(234 40% 14%)" }}
      >
        <div>
          {/* Brand logo + name */}
          <div className="flex items-center gap-2.5 mb-16">
            {logoUrl ? (
              <img
                src={logoUrl}
                alt={brandName}
                className="h-8 w-auto object-contain"
                draggable={false}
              />
            ) : (
              <div className="h-8 w-8 rounded-lg bg-white/10 flex items-center justify-center">
                <Server className="h-4 w-4 text-white/80" />
              </div>
            )}
            <span className="text-lg font-semibold tracking-tight text-white/90">
              {brandName}
            </span>
          </div>

          <h1 className="text-3xl font-semibold tracking-tight text-white leading-tight mb-3">
            {t("auth.welcomeTitle")}
          </h1>
          <p className="text-sm leading-relaxed text-white/50 max-w-sm">
            {t("auth.welcomeDescription")}
          </p>
        </div>

        {!wl?.brand_name && !logoUrl && !accentColor && <div aria-hidden="true" className="panel-art" />}
        <p className="text-xs text-white/30">
          {t("auth.clientCopyright", { year: new Date().getFullYear(), brand: brandName })}
        </p>
      </div>

      {/* Right panel — form */}
      <div className="flex-1 flex items-center justify-center p-6 bg-background">
        <div className="w-full max-w-sm">
          {/* Mobile logo */}
          <div className="flex items-center gap-2 mb-8 lg:hidden">
            {logoUrl ? (
              <img
                src={logoUrl}
                alt={brandName}
                className="h-8 w-auto object-contain"
                draggable={false}
              />
            ) : (
              <div className="h-8 w-8 rounded-lg bg-foreground/5 flex items-center justify-center">
                <Server className="h-4 w-4 text-foreground/60" />
              </div>
            )}
            <span className="text-lg font-semibold tracking-tight">
              {brandName}
            </span>
          </div>

          {requires2FA ? (
            /* 2FA verification step */
            <div className="animate-in fade-in slide-in-from-right-4 duration-200">
              <div className="flex items-center gap-3 mb-6">
                <div
                  className="h-10 w-10 rounded-xl flex items-center justify-center"
                  style={accentColor ? { backgroundColor: accentColor + "18" } : undefined}
                >
                  <ShieldCheck
                    className="h-5 w-5"
                    style={accentColor ? { color: accentColor } : undefined}
                  />
                </div>
                <div>
                  <h2 className="text-xl font-semibold tracking-tight">
                    {t("twoFactor.loginTitle")}
                  </h2>
                  <p className="text-sm text-muted-foreground">
                    {useBackupCode
                      ? t("twoFactor.backupCodeDescription")
                      : t("twoFactor.loginDescription")}
                  </p>
                </div>
              </div>

              {error && (
                <div role="alert" className="text-sm text-destructive bg-destructive/5 border border-destructive/20 rounded-lg px-3 py-2.5 mb-4">
                  {error}
                </div>
              )}

              {useBackupCode ? (
                <form
                  onSubmit={(e) => {
                    e.preventDefault();
                    handleVerify2FA();
                  }}
                  className="space-y-4"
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
                    style={accentColor ? { backgroundColor: accentColor, color: "#fff" } : undefined}
                    disabled={isLoading || !backupCode}
                  >
                    {isLoading && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
                    {isLoading ? t("auth.signingIn") : t("auth.signIn")}
                  </Button>
                </form>
              ) : (
                <div className="space-y-4">
                  <OTPInput
                    key={otpAttempt}
                    value={otpCode}
                    onChange={(val) => {
                      setOtpCode(val);
                      clearError();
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

              <div className="mt-6 flex flex-col items-center gap-2">
                <button
                  type="button"
                  onClick={() => {
                    setUseBackupCode(!useBackupCode);
                    clearError();
                    setOtpCode("");
                    setBackupCode("");
                  }}
                  className="text-sm text-muted-foreground hover:text-foreground transition-colors duration-150"
                >
                  {useBackupCode
                    ? t("twoFactor.useAuthenticator")
                    : t("twoFactor.useBackupCode")}
                </button>
                <button
                  type="button"
                  onClick={handleCancel2FA}
                  className="text-sm text-muted-foreground/60 hover:text-foreground flex items-center gap-1 transition-colors duration-150"
                >
                  <ArrowLeft className="h-3 w-3" />
                  {t("twoFactor.cancel")}
                </button>
              </div>
            </div>
          ) : (
            /* Password login step */
            <div className="animate-in fade-in duration-150">
              <div className="mb-8">
                <h2 className="text-xl font-semibold tracking-tight mb-1">
                  {t("auth.signInTitle")}
                </h2>
                <p className="text-sm text-muted-foreground">
                  {t("auth.signInSubtitle")}
                </p>
              </div>

              <form onSubmit={handleLoginSubmit} className="space-y-4">
                {error ? (
                  <div role="alert" className="text-sm text-destructive bg-destructive/5 border border-destructive/20 rounded-lg px-3 py-2.5">
                    {error}
                  </div>
                ) : sessionExpired(location) && (
                  <div role="status" className="text-sm text-muted-foreground bg-muted/50 border rounded-lg px-3 py-2.5">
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
                  style={accentColor ? { backgroundColor: accentColor, color: "#fff" } : undefined}
                  disabled={isLoading || !username || !password}
                >
                  {isLoading && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
                  {isLoading ? t("auth.signingIn") : t("auth.signIn")}
                </Button>
              </form>
            </div>
          )}

          {/* There is no password reset, so the provider's contact details are the only help. */}
          {hasContact && (
            <div className="mt-8 text-center text-xs text-muted-foreground">
              <p>{t("auth.needHelp")}</p>
              <div className="mt-1.5 flex flex-wrap items-center justify-center gap-x-4 gap-y-1.5">
                {contactEmail && (
                  <a href={`mailto:${contactEmail}`} className="flex items-center gap-1 underline-offset-2 hover:text-foreground hover:underline">
                    <Mail className="h-3 w-3" />
                    {contactEmail}
                  </a>
                )}
                {contactPhone && (
                  <a href={`tel:${contactPhone}`} className="flex items-center gap-1 underline-offset-2 hover:text-foreground hover:underline">
                    <Phone className="h-3 w-3" />
                    {contactPhone}
                  </a>
                )}
                {contactUrl && (
                  <a href={contactUrl} target="_blank" rel="noopener noreferrer" className="flex items-center gap-1 underline-offset-2 hover:text-foreground hover:underline">
                    <Globe className="h-3 w-3" />
                    {contactHost}
                  </a>
                )}
              </div>
            </div>
          )}

          <p className="text-xs text-muted-foreground/60 text-center mt-8 lg:hidden">
            &copy; {new Date().getFullYear()} {brandName}
          </p>
        </div>
      </div>
      {/* The shell and its toaster are gone after sign-out; this one shows what was raised just before. */}
      <Toaster position="bottom-right" richColors theme={theme} />
    </div>
  );
}
