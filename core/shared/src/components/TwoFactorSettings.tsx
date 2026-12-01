import { useState, useCallback, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { useAuthStore } from "../stores/auth.store";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { OTPInput } from "./OTPInput";
import { ErrorBanner } from "./ui/error-banner";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import {
  ShieldCheck,
  ShieldOff,
  Copy,
  CheckCircle2,
  Loader2,
  KeyRound,
} from "lucide-react";
import * as twoFactorApi from "../lib/api/two-factor";

type SetupStep = "idle" | "qr" | "verify" | "backup-codes";

export function TwoFactorSettings() {
  const { t } = useTranslation();
  const user = useAuthStore((s) => s.user);

  const [status, setStatus] = useState<{ enabled: boolean; backup_codes_left: number } | null>(null);
  const [isLoadingStatus, setIsLoadingStatus] = useState(true);
  const [statusError, setStatusError] = useState<string | null>(null);
  const [setupStep, setSetupStep] = useState<SetupStep>("idle");
  const [setupData, setSetupData] = useState<{ secret: string; qr_code: string } | null>(null);
  const [backupCodes, setBackupCodes] = useState<string[]>([]);
  const [verifyCode, setVerifyCode] = useState("");
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [showDisableDialog, setShowDisableDialog] = useState(false);
  const [disableCode, setDisableCode] = useState("");
  const [disableWithBackupCode, setDisableWithBackupCode] = useState(false);
  const [showRegenDialog, setShowRegenDialog] = useState(false);
  const [regenCode, setRegenCode] = useState("");
  const [copied, setCopied] = useState(false);

  const loadStatus = useCallback(async () => {
    setIsLoadingStatus(true);
    setStatusError(null);
    try {
      const resp = await twoFactorApi.getStatus();
      if (resp.data) setStatus(resp.data);
    } catch (err) {
      // Empty when the server gave no reason. The fallback is translated at render, so changing language does not reload.
      setStatusError(err instanceof Error ? err.message : "");
    } finally {
      setIsLoadingStatus(false);
    }
  }, []);

  useEffect(() => {
    void loadStatus();
  }, [loadStatus]);

  const isEnabled = status?.enabled ?? user?.totp_enabled ?? false;

  async function handleStartSetup() {
    setError(null);
    setIsSubmitting(true);
    try {
      const resp = await twoFactorApi.setup();
      if (resp.data) {
        setSetupData(resp.data);
        setSetupStep("qr");
      }
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("twoFactor.setupFailed"));
    } finally {
      setIsSubmitting(false);
    }
  }

  async function handleVerifyAndEnable(code?: string) {
    const codeToUse = code || verifyCode;
    if (!codeToUse) return;
    setError(null);
    setIsSubmitting(true);
    try {
      const resp = await twoFactorApi.enable(codeToUse);
      if (resp.data) {
        setBackupCodes(resp.data.backup_codes);
        setSetupStep("backup-codes");
        setStatus({ enabled: true, backup_codes_left: resp.data.backup_codes.length });
        toast.success(t("twoFactor.enableSuccess"));
      }
    } catch (err) {
      setVerifyCode("");
      setError(err instanceof Error && err.message ? err.message : t("twoFactor.verifyFailed"));
    } finally {
      setIsSubmitting(false);
    }
  }

  function closeDisableDialog() {
    setShowDisableDialog(false);
    setDisableCode("");
    setDisableWithBackupCode(false);
    setError(null);
  }

  async function handleDisable(code?: string) {
    const codeToUse = (code || disableCode).trim();
    if (!codeToUse) return;
    setError(null);
    setIsSubmitting(true);
    try {
      await twoFactorApi.disable(codeToUse);
      setStatus({ enabled: false, backup_codes_left: 0 });
      closeDisableDialog();
      toast.success(t("twoFactor.disableSuccess"));
    } catch (err) {
      setDisableCode("");
      setError(err instanceof Error && err.message ? err.message : t("twoFactor.disableFailed"));
    } finally {
      setIsSubmitting(false);
    }
  }

  async function handleRegenerateBackupCodes(code?: string) {
    const codeToUse = code || regenCode;
    if (!codeToUse) return;
    setError(null);
    setIsSubmitting(true);
    try {
      const resp = await twoFactorApi.regenerateBackupCodes(codeToUse);
      if (resp.data) {
        setBackupCodes(resp.data.backup_codes);
        setShowRegenDialog(false);
        setRegenCode("");
        setSetupStep("backup-codes");
        setStatus((prev) =>
          prev ? { ...prev, backup_codes_left: resp.data!.backup_codes.length } : prev,
        );
      }
    } catch (err) {
      setRegenCode("");
      setError(err instanceof Error && err.message ? err.message : t("twoFactor.regenerateFailed"));
    } finally {
      setIsSubmitting(false);
    }
  }

  async function copyToClipboard(text: string) {
    try {
      await navigator.clipboard.writeText(text);
      toast.success(t("twoFactor.copied"));
      return true;
    } catch {
      toast.error(t("common.copyFailed"));
      return false;
    }
  }

  async function handleCopyBackupCodes() {
    if (!(await copyToClipboard(backupCodes.join("\n")))) return;
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  }

  function handleDone() {
    setSetupStep("idle");
    setSetupData(null);
    setBackupCodes([]);
    setVerifyCode("");
    setError(null);
  }

  if (isLoadingStatus) {
    return (
      <div className="rounded-xl border bg-card p-6">
        <div className="flex items-center justify-center py-6">
          <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" />
        </div>
      </div>
    );
  }

  if (statusError !== null) {
    return (
      <div className="rounded-xl border bg-card p-6">
        <h3 className="font-semibold tracking-tight mb-3">{t("twoFactor.title")}</h3>
        <ErrorBanner message={statusError || t("twoFactor.statusLoadFailed")} onRetry={() => void loadStatus()} />
      </div>
    );
  }

  return (
    <>
      <div className="rounded-xl border bg-card p-6">
        <div className="flex items-start justify-between gap-4">
          <div className="flex items-start gap-3">
            <div
              className={`h-10 w-10 rounded-xl flex items-center justify-center shrink-0 ${
                isEnabled
                  ? "bg-emerald-500/10 text-emerald-600 dark:text-emerald-400"
                  : "bg-muted text-muted-foreground"
              }`}
            >
              {isEnabled ? (
                <ShieldCheck className="h-5 w-5" />
              ) : (
                <ShieldOff className="h-5 w-5" />
              )}
            </div>
            <div>
              <h3 className="font-semibold tracking-tight">{t("twoFactor.title")}</h3>
              <p className="text-sm text-muted-foreground mt-0.5 max-w-md">
                {t("twoFactor.description")}
              </p>
            </div>
          </div>

          <span
            className={`inline-flex items-center text-xs font-medium px-2.5 py-1 rounded-md shrink-0 ${
              isEnabled
                ? "bg-emerald-500/10 text-emerald-600 dark:text-emerald-400"
                : "bg-muted text-muted-foreground"
            }`}
          >
            {isEnabled ? t("twoFactor.enabled") : t("twoFactor.disabled")}
          </span>
        </div>

        {/* Setup: QR code */}
        {setupStep === "qr" && setupData && (
          <div className="mt-6 pt-6 border-t animate-in fade-in slide-in-from-bottom-2 duration-200">
            <h4 className="font-medium mb-1">{t("twoFactor.setupTitle")}</h4>
            <p className="text-sm text-muted-foreground mb-4">
              {t("twoFactor.setupStep1")}
            </p>

            <div className="flex flex-col items-center gap-4 mb-4">
              <div className="rounded-xl border bg-white p-3">
                <img
                  src={setupData.qr_code}
                  alt={t("twoFactor.qrAlt")}
                  width={200}
                  height={200}
                  className="block"
                  draggable={false}
                />
              </div>

              <div className="w-full">
                <p className="text-xs text-muted-foreground mb-1.5">
                  {t("twoFactor.setupStep2")}
                </p>
                <div className="flex items-center gap-2">
                  <code className="flex-1 px-3 py-2 bg-muted rounded-lg text-sm font-mono tracking-wider select-all break-all">
                    {setupData.secret}
                  </code>
                  <Button
                    variant="ghost"
                    size="icon"
                    className="shrink-0 h-9 w-9"
                    aria-label={t("common.copy")}
                    onClick={() => void copyToClipboard(setupData.secret)}
                  >
                    <Copy className="h-4 w-4" />
                  </Button>
                </div>
              </div>
            </div>

            <Button onClick={() => setSetupStep("verify")} className="w-full">
              {t("twoFactor.next")}
            </Button>
          </div>
        )}

        {/* Setup: verify code */}
        {setupStep === "verify" && (
          <div className="mt-6 pt-6 border-t animate-in fade-in slide-in-from-bottom-2 duration-200">
            <h4 className="font-medium mb-1">{t("twoFactor.verifyTitle")}</h4>
            <p className="text-sm text-muted-foreground mb-4">
              {t("twoFactor.verifyDescription")}
            </p>

            {error && (
              <div className="text-sm text-destructive bg-destructive/5 border border-destructive/20 rounded-lg px-3 py-2.5 mb-4">
                {error}
              </div>
            )}

            <div className="mb-4">
              <OTPInput
                value={verifyCode}
                onChange={(val) => {
                  setVerifyCode(val);
                  setError(null);
                }}
                onComplete={(code) => handleVerifyAndEnable(code)}
                disabled={isSubmitting}
              />
            </div>

            <div className="flex gap-2">
              <Button
                variant="outline"
                onClick={() => {
                  setSetupStep("qr");
                  setVerifyCode("");
                  setError(null);
                }}
                className="flex-1"
              >
                {t("twoFactor.back")}
              </Button>
              <Button
                onClick={() => handleVerifyAndEnable()}
                disabled={isSubmitting || verifyCode.length < 6}
                className="flex-1"
              >
                {isSubmitting && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
                {isSubmitting ? t("twoFactor.verifying") : t("twoFactor.verify")}
              </Button>
            </div>
          </div>
        )}

        {/* Backup codes */}
        {setupStep === "backup-codes" && backupCodes.length > 0 && (
          <div className="mt-6 pt-6 border-t animate-in fade-in slide-in-from-bottom-2 duration-200">
            <div className="flex items-center gap-2 mb-1">
              <KeyRound className="h-4 w-4 text-amber-500" />
              <h4 className="font-medium">{t("twoFactor.backupCodesTitle")}</h4>
            </div>
            <p className="text-sm text-muted-foreground mb-4">
              {t("twoFactor.backupCodesDescription")}
            </p>

            <div className="grid grid-cols-2 gap-2 mb-4">
              {backupCodes.map((code) => (
                <div
                  key={code}
                  className="px-3 py-2 bg-muted rounded-lg text-center font-mono text-sm tracking-wider tabular-nums"
                >
                  {code}
                </div>
              ))}
            </div>

            <div className="flex gap-2">
              <Button variant="outline" onClick={() => void handleCopyBackupCodes()} className="flex-1">
                {copied ? (
                  <CheckCircle2 className="h-4 w-4 mr-2 text-emerald-500" />
                ) : (
                  <Copy className="h-4 w-4 mr-2" />
                )}
                {t("twoFactor.copyAll")}
              </Button>
              <Button onClick={handleDone} className="flex-1">
                {t("twoFactor.done")}
              </Button>
            </div>
          </div>
        )}

        {/* Actions */}
        {setupStep === "idle" && (
          <div className="mt-6 pt-6 border-t flex flex-wrap items-center gap-3">
            {isEnabled ? (
              <>
                <span className="text-sm text-muted-foreground">
                  {t("twoFactor.backupCodesLeft", { count: status?.backup_codes_left ?? 0 })}
                </span>
                <div className="ml-auto flex gap-2">
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => {
                      setShowRegenDialog(true);
                      setError(null);
                    }}
                  >
                    {t("twoFactor.regenerateBackupCodes")}
                  </Button>
                  <Button
                    variant="outline"
                    size="sm"
                    className="text-destructive hover:text-destructive"
                    onClick={() => {
                      setShowDisableDialog(true);
                      setError(null);
                    }}
                  >
                    {t("twoFactor.disable")}
                  </Button>
                </div>
              </>
            ) : (
              <Button onClick={handleStartSetup} disabled={isSubmitting}>
                {isSubmitting && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
                {t("twoFactor.enable")}
              </Button>
            )}
          </div>
        )}
      </div>

      {/* Disable dialog */}
      <Dialog open={showDisableDialog} onOpenChange={(open) => !open && closeDisableDialog()}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t("twoFactor.disable")}</DialogTitle>
            <DialogDescription>{t("twoFactor.disableConfirm")}</DialogDescription>
          </DialogHeader>

          {error && (
            <div className="text-sm text-destructive bg-destructive/5 border border-destructive/20 rounded-lg px-3 py-2.5">
              {error}
            </div>
          )}

          <div className="py-2 space-y-3">
            {disableWithBackupCode ? (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void handleDisable();
                }}
              >
                <Label htmlFor="two-factor-disable-backup-code" className="sr-only">
                  {t("twoFactor.backupCode")}
                </Label>
                <Input
                  id="two-factor-disable-backup-code"
                  value={disableCode}
                  onChange={(e) => {
                    setDisableCode(e.target.value);
                    setError(null);
                  }}
                  placeholder={t("twoFactor.backupCodePlaceholder")}
                  autoFocus
                  autoComplete="off"
                  disabled={isSubmitting}
                  className="h-10 text-center font-mono tracking-widest"
                />
              </form>
            ) : (
              <OTPInput
                value={disableCode}
                onChange={(val) => {
                  setDisableCode(val);
                  setError(null);
                }}
                onComplete={(code) => handleDisable(code)}
                disabled={isSubmitting}
              />
            )}
            <div className="flex justify-center">
              <button
                type="button"
                onClick={() => {
                  setDisableWithBackupCode(!disableWithBackupCode);
                  setDisableCode("");
                  setError(null);
                }}
                className="text-sm text-muted-foreground hover:text-foreground transition-colors duration-150"
              >
                {disableWithBackupCode ? t("twoFactor.useAuthenticator") : t("twoFactor.useBackupCode")}
              </button>
            </div>
          </div>

          <DialogFooter>
            <Button variant="outline" onClick={closeDisableDialog}>
              {t("common.cancel")}
            </Button>
            <Button
              variant="destructive"
              onClick={() => void handleDisable()}
              disabled={isSubmitting || (disableWithBackupCode ? !disableCode.trim() : disableCode.length < 6)}
            >
              {isSubmitting && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
              {t("twoFactor.disable")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Regenerate backup codes dialog */}
      <Dialog open={showRegenDialog} onOpenChange={setShowRegenDialog}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t("twoFactor.regenerateBackupCodes")}</DialogTitle>
            <DialogDescription>{t("twoFactor.regenerateConfirm")}</DialogDescription>
          </DialogHeader>

          {error && (
            <div className="text-sm text-destructive bg-destructive/5 border border-destructive/20 rounded-lg px-3 py-2.5">
              {error}
            </div>
          )}

          <div className="py-2">
            <OTPInput
              value={regenCode}
              onChange={(val) => {
                setRegenCode(val);
                setError(null);
              }}
              onComplete={(code) => handleRegenerateBackupCodes(code)}
              disabled={isSubmitting}
            />
          </div>

          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setShowRegenDialog(false);
                setRegenCode("");
                setError(null);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button
              onClick={() => void handleRegenerateBackupCodes()}
              disabled={isSubmitting || regenCode.length < 6}
            >
              {isSubmitting && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
              {t("twoFactor.regenerateBackupCodes")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
