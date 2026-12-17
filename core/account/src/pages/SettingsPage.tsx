import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";
import { TwoFactorSettings } from "@phpanel/core-shared/components/TwoFactorSettings";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";
import { NO_VALUE, formatDateTime } from "@phpanel/core-shared/lib/format";
import { profile as profileApi, sessions as sessionsApi, type Session } from "../lib/api/account";
import { toast } from "sonner";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@phpanel/ui/components/tabs";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Monitor, Moon, Sun, Zap, Sparkles, User, Palette, Shield, MonitorSmartphone, X } from "lucide-react";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { Badge } from "@phpanel/ui/components/badge";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";

// API token management used to live here as a tab; it's now its own
// page at /api-tokens with rotate + IP allowlist support. The Settings
// page focuses on profile + appearance + security (2FA).

export function SettingsPage() {
  const { t } = useTranslation();

  const kind = useAccountKind();
  const uiMode = usePreferencesStore((s) => s.uiMode);
  const theme = usePreferencesStore((s) => s.theme);
  const language = usePreferencesStore((s) => s.language);
  const setUiMode = usePreferencesStore((s) => s.setUiMode);
  const setTheme = usePreferencesStore((s) => s.setTheme);
  const setLanguage = usePreferencesStore((s) => s.setLanguage);
  const logout = useAuthStore((s) => s.logout);

  // Sessions tab state. Loads on mount + after revoke; render-
  // owns the "current session" highlight via the server-supplied
  // `current` flag so the user can spot which row not to revoke.
  const sessions = useLoadedList<Session>(sessionsApi.list, t("settings.sessionsLoadFailed"));
  const refreshSessions = sessions.reload;
  const [revokeTarget, setRevokeTarget] = useState<Session | null>(null);
  const [revoking, setRevoking] = useState(false);
  async function handleRevokeSession() {
    if (!revokeTarget) return;
    setRevoking(true);
    try {
      await sessionsApi.revoke(revokeTarget.id);
      toast.success(t("settings.sessionsRevoked"));
      if (revokeTarget.current) {
        // This session is gone on the server; clear it here too so the
        // login page does not bounce back to the dashboard.
        await logout();
        return;
      }
      setRevokeTarget(null);
      refreshSessions();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("settings.sessionsRevokeFailed"));
    } finally {
      setRevoking(false);
    }
  }

  // Profile state
  const [profileData, setProfileData] = useState<Record<string, unknown> | null>(null);
  const [displayName, setDisplayName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [passwordConfirm, setPasswordConfirm] = useState("");
  const [currentPassword, setCurrentPassword] = useState("");
  const [profileSubmitting, setProfileSubmitting] = useState(false);
  const [profileError, setProfileError] = useState("");
  const [profileLoadFailed, setProfileLoadFailed] = useState(false);
  function fetchProfile() {
    setProfileLoadFailed(false);
    profileApi.get().then((r) => {
      const d = (r.data ?? {}) as Record<string, unknown>;
      setProfileData(d);
      setDisplayName((d?.display_name as string) || "");
      setEmail((d?.email as string) || "");
    }).catch(() => setProfileLoadFailed(true));
  }

  useEffect(() => {
    fetchProfile();
  }, []);

  async function handleProfileUpdate(e: React.FormEvent) {
    e.preventDefault();
    setProfileError("");
    // A password change signs the user out; a typo here would lock them out.
    if (password !== passwordConfirm) {
      setProfileError(t("profile.passwordMismatch"));
      return;
    }
    setProfileSubmitting(true);
    try {
      const update: Record<string, string> = { display_name: displayName, email };
      if (password) update.password = password;
      if (currentPassword) update.current_password = currentPassword;
      await profileApi.update(update);
      setPassword("");
      setPasswordConfirm("");
      setCurrentPassword("");
      if (update.password) {
        // The panel ends every session on a password change, this one
        // included, so send the user back to sign in with the new one.
        toast.success(t("profile.passwordChangedSignIn"));
        await logout();
        return;
      }
      toast.success(t("profile.profileUpdated"));
      fetchProfile();
      // An email change ends the other sessions.
      refreshSessions();
    } catch (err) {
      setProfileError(err instanceof Error ? err.message : t("profile.updateFailed"));
    } finally {
      setProfileSubmitting(false);
    }
  }

  return (
    <div>
      <h2 className="text-2xl font-bold mb-6">{t("settings.title")}</h2>

      <Tabs defaultValue="profile" className="max-w-2xl">
        <TabsList className="h-auto flex-wrap justify-start">
          <TabsTrigger value="profile">
            <User className="h-4 w-4 mr-1.5" />
            {t("settings.tabProfile")}
          </TabsTrigger>
          <TabsTrigger value="appearance">
            <Palette className="h-4 w-4 mr-1.5" />
            {t("settings.tabAppearance")}
          </TabsTrigger>
          <TabsTrigger value="sessions">
            <MonitorSmartphone className="h-4 w-4 mr-1.5" />
            {t("settings.tabSessions")}
          </TabsTrigger>
          <TabsTrigger value="security">
            <Shield className="h-4 w-4 mr-1.5" />
            {t("settings.tabSecurity")}
          </TabsTrigger>
        </TabsList>

        {/* ── Profile Tab ── */}
        <TabsContent value="profile" className="space-y-6 mt-6">
          {profileLoadFailed && !profileData ? (
            <ErrorBanner message={t("profile.loadFailed")} onRetry={fetchProfile} />
          ) : !profileData ? (
            <PageLoader />
          ) : (
          <>
          <Card>
            <CardHeader>
              <CardTitle className="text-base">{t("profile.accountDetails")}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-2 text-sm">
              <div><span className="text-muted-foreground w-28 inline-block">{t("profile.username")}</span> {profileData.username as string}</div>
              <div><span className="text-muted-foreground w-28 inline-block">{t("profile.email")}</span> {profileData.email as string}</div>
              <div><span className="text-muted-foreground w-28 inline-block">{t("profile.displayName")}</span> {profileData.display_name as string}</div>
              <div><span className="text-muted-foreground w-28 inline-block">{t("profile.role")}</span> {profileData.role ? t(`topbar.role.${profileData.role as string}`) : NO_VALUE}</div>
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className="text-base">{t("profile.updateProfile")}</CardTitle>
              <CardDescription>{t("profile.updateDescription")}</CardDescription>
            </CardHeader>
            <CardContent>
              <form onSubmit={handleProfileUpdate} className="space-y-4">
                {profileError && (
                  <div className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{profileError}</div>
                )}
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                  <div className="space-y-1.5">
                    <Label htmlFor="displayName">{t("profile.displayNameLabel")}</Label>
                    <Input id="displayName" value={displayName} onChange={(e) => setDisplayName(e.target.value)} />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="email">{t("profile.emailLabel")}</Label>
                    <Input id="email" type="email" value={email} onChange={(e) => setEmail(e.target.value)} />
                  </div>
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="password">{t("profile.newPassword")}</Label>
                  <Input id="password" type="password" autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} placeholder={t("profile.passwordPlaceholder")} />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="passwordConfirm">{t("profile.confirmPassword")}</Label>
                  <Input id="passwordConfirm" type="password" autoComplete="new-password" value={passwordConfirm} onChange={(e) => setPasswordConfirm(e.target.value)} />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="currentPassword">{t("profile.currentPassword")}</Label>
                  <Input id="currentPassword" type="password" autoComplete="current-password" value={currentPassword} onChange={(e) => setCurrentPassword(e.target.value)} />
                  <p className="text-xs text-muted-foreground">{t("profile.currentPasswordHint")}</p>
                </div>
                <Button type="submit" disabled={profileSubmitting} size="sm">
                  {profileSubmitting ? t("common.saving") : t("profile.updateProfile")}
                </Button>
              </form>
            </CardContent>
          </Card>
          </>
          )}
        </TabsContent>

        {/* ── Appearance Tab ── */}
        <TabsContent value="appearance" className="space-y-6 mt-6">
          {kind === "hosting" && <Card>
            <CardHeader>
              <CardTitle className="text-base">{t("settings.uiMode")}</CardTitle>
              <CardDescription>{t("settings.uiModeDesc")}</CardDescription>
            </CardHeader>
            <CardContent>
              <div className="grid grid-cols-2 gap-3">
                <button
                  onClick={() => setUiMode("simple")}
                  aria-pressed={uiMode === "simple"}
                  className={`flex flex-col items-center gap-2 p-4 rounded-lg border-2 transition-colors ${
                    uiMode === "simple"
                      ? "border-primary bg-primary/5"
                      : "border-border hover:border-muted-foreground/30"
                  }`}
                >
                  <Sparkles className={`h-6 w-6 ${uiMode === "simple" ? "text-primary" : "text-muted-foreground"}`} />
                  <span className="text-sm font-medium">{t("settings.simple")}</span>
                  <span className="text-xs text-muted-foreground text-center">{t("settings.simpleDesc")}</span>
                </button>
                <button
                  onClick={() => setUiMode("advanced")}
                  aria-pressed={uiMode === "advanced"}
                  className={`flex flex-col items-center gap-2 p-4 rounded-lg border-2 transition-colors ${
                    uiMode === "advanced"
                      ? "border-primary bg-primary/5"
                      : "border-border hover:border-muted-foreground/30"
                  }`}
                >
                  <Zap className={`h-6 w-6 ${uiMode === "advanced" ? "text-primary" : "text-muted-foreground"}`} />
                  <span className="text-sm font-medium">{t("settings.advanced")}</span>
                  <span className="text-xs text-muted-foreground text-center">{t("settings.advancedDesc")}</span>
                </button>
              </div>
            </CardContent>
          </Card>}

          <Card>
            <CardHeader>
              <CardTitle className="text-base">{t("settings.theme")}</CardTitle>
            </CardHeader>
            <CardContent>
              <div className="grid grid-cols-3 gap-3">
                {([
                  { value: "light" as const, icon: Sun, labelKey: "settings.light" },
                  { value: "dark" as const, icon: Moon, labelKey: "settings.dark" },
                  { value: "system" as const, icon: Monitor, labelKey: "settings.system" },
                ]).map(({ value, icon: Icon, labelKey }) => (
                  <button
                    key={value}
                    onClick={() => setTheme(value)}
                    aria-pressed={theme === value}
                    className={`flex flex-col items-center gap-2 p-3 rounded-lg border-2 transition-colors ${
                      theme === value
                        ? "border-primary bg-primary/5"
                        : "border-border hover:border-muted-foreground/30"
                    }`}
                  >
                    <Icon className={`h-5 w-5 ${theme === value ? "text-primary" : "text-muted-foreground"}`} />
                    <span className="text-xs font-medium">{t(labelKey)}</span>
                  </button>
                ))}
              </div>
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className="text-base">{t("settings.language")}</CardTitle>
            </CardHeader>
            <CardContent>
              <Select value={language} onValueChange={setLanguage}>
                <SelectTrigger className="w-48" aria-label={t("settings.language")}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="en">English</SelectItem>
                  <SelectItem value="ro">Română</SelectItem>
                </SelectContent>
              </Select>
            </CardContent>
          </Card>
        </TabsContent>

        {/* ── Sessions Tab ── */}
        <TabsContent value="sessions" className="space-y-6 mt-6">
          <Card>
            <CardHeader>
              <CardTitle className="text-base">{t("settings.sessionsTitle")}</CardTitle>
              <CardDescription>{t("settings.sessionsDescription")}</CardDescription>
            </CardHeader>
            <CardContent>
              {sessions.error && <ErrorBanner message={sessions.error} onRetry={sessions.reload} />}
              {sessions.error && sessions.items.length === 0 ? null : sessions.loading && sessions.items.length === 0 ? (
                <PageLoader label={t("common.loading")} />
              ) : sessions.items.length === 0 ? (
                <div className="text-sm text-muted-foreground">{t("settings.sessionsEmpty")}</div>
              ) : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>{t("settings.sessionsIP")}</TableHead>
                      <TableHead>{t("settings.sessionsBrowser")}</TableHead>
                      <TableHead>{t("settings.sessionsIssuedAt")}</TableHead>
                      <TableHead>{t("settings.sessionsLastSeen")}</TableHead>
                      <TableHead className="text-right">{t("common.actions")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {sessions.items.map((s) => (
                      <TableRow key={s.id}>
                        <TableCell className="font-mono text-xs">{s.ip || NO_VALUE}</TableCell>
                        <TableCell className="text-xs max-w-md truncate" title={s.user_agent}>
                          {s.user_agent || NO_VALUE}
                        </TableCell>
                        <TableCell className="text-muted-foreground text-xs">
                          {formatDateTime(s.issued_at)}
                          {s.current && (
                            <Badge variant="default" className="ml-2 text-xs">{t("settings.sessionsCurrent")}</Badge>
                          )}
                        </TableCell>
                        <TableCell className="text-muted-foreground text-xs">
                          {formatDateTime(s.last_seen_at)}
                        </TableCell>
                        <TableCell className="text-right">
                          <Button
                            variant="ghost"
                            size="sm"
                            onClick={() => setRevokeTarget(s)}
                          >
                            <X className="h-3.5 w-3.5 mr-1" />
                            {t("settings.sessionsRevoke")}
                          </Button>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
            </CardContent>
          </Card>

          <AlertDialog open={!!revokeTarget} onOpenChange={(open) => !open && !revoking && setRevokeTarget(null)}>
            <AlertDialogContent size="sm">
              <AlertDialogHeader>
                <AlertDialogTitle>
                  {revokeTarget?.ip ? t("settings.sessionsRevokeTitle", { ip: revokeTarget.ip }) : t("settings.sessionsRevokeTitleNoIp")}
                </AlertDialogTitle>
                <AlertDialogDescription>
                  {revokeTarget?.current
                    ? t("settings.sessionsRevokeCurrent")
                    : t("settings.sessionsConfirmRevoke", { browser: revokeTarget?.user_agent || NO_VALUE })}
                </AlertDialogDescription>
              </AlertDialogHeader>
              <AlertDialogFooter>
                <AlertDialogCancel disabled={revoking}>{t("common.cancel")}</AlertDialogCancel>
                {/* preventDefault keeps the dialog open until the server answers. */}
                <AlertDialogAction
                  variant="destructive"
                  disabled={revoking}
                  onClick={(e) => {
                    e.preventDefault();
                    void handleRevokeSession();
                  }}
                >
                  {revoking ? t("settings.sessionsRevoking") : t("settings.sessionsRevoke")}
                </AlertDialogAction>
              </AlertDialogFooter>
            </AlertDialogContent>
          </AlertDialog>
        </TabsContent>

        {/* ── Security Tab ── */}
        <TabsContent value="security" className="space-y-6 mt-6">
          <TwoFactorSettings />
        </TabsContent>

      </Tabs>
    </div>
  );
}
