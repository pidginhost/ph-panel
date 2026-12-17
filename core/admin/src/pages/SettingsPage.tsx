import { StaticSiteLimits } from "../components/StaticSiteLimits";
import { useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { useTranslation } from "react-i18next";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";
import { TwoFactorSettings } from "@phpanel/core-shared/components/TwoFactorSettings";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { apiGet, apiPut } from "@phpanel/core-shared/lib/api/client";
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
import { Monitor, Moon, Sun, User, Palette, Shield, Server } from "lucide-react";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { FleetNameserversCard } from "../components/FleetNameserversCard";
import { CAAIssuersCard } from "../components/CAAIssuersCard";

const TABS = ["profile", "appearance", "security", "fleet"];

export function SettingsPage() {
  const { t } = useTranslation();
  // The tab lives in the URL so other pages can link straight to one.
  const [params, setParams] = useSearchParams();
  const requestedTab = params.get("tab") ?? "";
  const tab = TABS.includes(requestedTab) ? requestedTab : "profile";
  const theme = usePreferencesStore((s) => s.theme);
  const language = usePreferencesStore((s) => s.language);
  const setTheme = usePreferencesStore((s) => s.setTheme);
  const setLanguage = usePreferencesStore((s) => s.setLanguage);
  const logout = useAuthStore((s) => s.logout);
  // The nameserver endpoints are owner-only; resellers also reach this page.
  const isOwner = useAuthStore((s) => s.user?.role === "owner");

  // Fleet ACME state — admin owns this; saving pushes to every active agent
  // via panel.SetFleetConfig. The 5-minute reconciliation tick catches up
  // any agent that bounced during the save.
  const [acmeEmail, setAcmeEmail] = useState("");
  // Saving sends the field as it is, and empty is a valid value, so the
  // form stays locked until the stored address has loaded.
  const [acmeLoaded, setAcmeLoaded] = useState(false);
  const [acmeLoadError, setAcmeLoadError] = useState<string | null>(null);
  const [acmeSubmitting, setAcmeSubmitting] = useState(false);
  const [acmeError, setAcmeError] = useState("");

  function fetchAcmeEmail() {
    setAcmeLoadError(null);
    apiGet<Record<string, string>>("/api/admin/settings?prefix=ssl.acme.").then((r) => {
      const d = (r.data || {}) as Record<string, string>;
      setAcmeEmail(d["ssl.acme.email"] || "");
      setAcmeLoaded(true);
    }).catch((err: unknown) => {
      setAcmeLoadError(err instanceof Error ? err.message : "");
    });
  }

  useEffect(fetchAcmeEmail, []);

  async function handleAcmeSave(e: React.FormEvent) {
    e.preventDefault();
    setAcmeError("");
    setAcmeSubmitting(true);
    try {
      await apiPut("/api/admin/settings", { "ssl.acme.email": acmeEmail.trim() });
      toast.success(t("settings.acmeSaved"));
    } catch (err) {
      setAcmeError(err instanceof Error ? err.message : t("settings.acmeSaveFailed"));
    } finally {
      setAcmeSubmitting(false);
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
  // The form sends the name and email as shown, so it must not be usable
  // with the empty fields a failed load leaves behind.
  const [profileLoadError, setProfileLoadError] = useState<string | null>(null);

  function fetchProfile() {
    setProfileLoadError(null);
    apiGet<Record<string, unknown>>("/api/auth/me").then((r) => {
      const d = r.data as Record<string, unknown>;
      setProfileData(d);
      setDisplayName((d?.display_name as string) || "");
      setEmail((d?.email as string) || "");
    }).catch((err: unknown) => {
      setProfileLoadError(err instanceof Error ? err.message : "");
    });
  }

  useEffect(fetchProfile, []);

  async function handleProfileUpdate(e: React.FormEvent) {
    e.preventDefault();
    setProfileError("");
    // Both fields are optional — leave blank to keep the existing
    // password. When set, both must match. Mismatch is the cheap
    // mistake we want to catch before flushing the server: a typo
    // in a password change locks the operator out.
    if (password !== passwordConfirm) {
      setProfileError(t("profile.passwordMismatch"));
      return;
    }
    setProfileSubmitting(true);
    try {
      const update: Record<string, string> = { display_name: displayName, email };
      if (password) update.password = password;
      if (currentPassword) update.current_password = currentPassword;
      await apiPut("/api/auth/me", update);
      setPassword("");
      setPasswordConfirm("");
      setCurrentPassword("");
      if (update.password) {
        // The panel ends every session on a password change, this one
        // included, so send the operator back to sign in with the new one.
        toast.success(t("profile.passwordChangedSignIn"));
        await logout();
        return;
      }
      toast.success(t("profile.profileUpdated"));
      fetchProfile();
    } catch (err) {
      setProfileError(err instanceof Error ? err.message : t("profile.updateFailed"));
    } finally {
      setProfileSubmitting(false);
    }
  }

  return (
    <div>
      <h2 className="text-2xl font-bold mb-6">{t("settings.title")}</h2>

      <Tabs value={tab} onValueChange={(next) => setParams({ tab: next }, { replace: true })} className="max-w-2xl">
        <TabsList>
          <TabsTrigger value="profile">
            <User className="h-4 w-4 mr-1.5" />
            {t("settings.tabProfile")}
          </TabsTrigger>
          <TabsTrigger value="appearance">
            <Palette className="h-4 w-4 mr-1.5" />
            {t("settings.tabAppearance")}
          </TabsTrigger>
          <TabsTrigger value="security">
            <Shield className="h-4 w-4 mr-1.5" />
            {t("settings.tabSecurity")}
          </TabsTrigger>
          <TabsTrigger value="fleet">
            <Server className="h-4 w-4 mr-1.5" />
            {t("settings.tabFleet")}
          </TabsTrigger>
        </TabsList>

        {/* ── Profile Tab ── */}
        <TabsContent value="profile" className="space-y-6 mt-6">
          {profileLoadError !== null ? (
            <ErrorBanner
              message={profileLoadError ? `${t("profile.loadFailed")}: ${profileLoadError}` : t("profile.loadFailed")}
              onRetry={fetchProfile}
            />
          ) : (
            <>
              <Card>
                <CardHeader>
                  <CardTitle className="text-base">{t("profile.accountDetails")}</CardTitle>
                </CardHeader>
                <CardContent className="space-y-2 text-sm">
                  {profileData && (
                    <>
                      <div><span className="text-muted-foreground w-28 inline-block">{t("profile.username")}</span> {profileData.username as string}</div>
                      <div><span className="text-muted-foreground w-28 inline-block">{t("profile.email")}</span> {profileData.email as string}</div>
                      <div><span className="text-muted-foreground w-28 inline-block">{t("profile.displayName")}</span> {profileData.display_name as string}</div>
                      <div><span className="text-muted-foreground w-28 inline-block">{t("profile.role")}</span> {profileData.role ? t(`topbar.role.${profileData.role as string}`) : ""}</div>
                    </>
                  )}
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
                      <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{profileError}</div>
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
                      <Input id="passwordConfirm" type="password" autoComplete="new-password" value={passwordConfirm} onChange={(e) => setPasswordConfirm(e.target.value)} placeholder={t("profile.passwordPlaceholder")} />
                    </div>
                    <div className="space-y-1.5">
                      <Label htmlFor="currentPassword">{t("profile.currentPassword")}</Label>
                      <Input id="currentPassword" type="password" autoComplete="current-password" value={currentPassword} onChange={(e) => setCurrentPassword(e.target.value)} />
                      <p className="text-xs text-muted-foreground">{t("profile.currentPasswordHint")}</p>
                    </div>
                    <Button type="submit" disabled={profileSubmitting || !profileData} size="sm">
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
                    type="button"
                    aria-pressed={theme === value}
                    onClick={() => setTheme(value)}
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

        {/* ── Security Tab ── */}
        <TabsContent value="security" className="space-y-6 mt-6">
          <TwoFactorSettings />
        </TabsContent>

        {/* ── Fleet Tab ── */}
        <TabsContent value="fleet" className="space-y-6 mt-6">
          <Card>
            <CardHeader>
              <CardTitle className="text-base">{t("settings.acmeTitle")}</CardTitle>
              <CardDescription>{t("settings.acmeDescription")}</CardDescription>
            </CardHeader>
            <CardContent>
              {acmeLoadError !== null ? (
                <ErrorBanner
                  message={acmeLoadError ? `${t("settings.acmeLoadFailed")}: ${acmeLoadError}` : t("settings.acmeLoadFailed")}
                  onRetry={fetchAcmeEmail}
                />
              ) : (
                <form onSubmit={handleAcmeSave} className="space-y-4">
                  <div className="space-y-1.5">
                    <Label htmlFor="acmeEmail">{t("settings.acmeEmailLabel")}</Label>
                    <Input
                      id="acmeEmail"
                      type="email"
                      value={acmeEmail}
                      onChange={(e) => setAcmeEmail(e.target.value)}
                      placeholder="ops@example.com"
                      disabled={!acmeLoaded}
                    />
                    <p className="text-xs text-muted-foreground">{t("settings.acmeEmailHelp")}</p>
                  </div>
                  {acmeError && (
                    <div role="alert" className="text-sm rounded-md p-2 text-destructive bg-destructive/10">
                      {acmeError}
                    </div>
                  )}
                  <Button type="submit" disabled={acmeSubmitting || !acmeLoaded} size="sm">
                    {acmeSubmitting ? t("common.saving") : t("common.save")}
                  </Button>
                </form>
              )}
            </CardContent>
          </Card>

          {isOwner && <FleetNameserversCard />}
          {isOwner && <StaticSiteLimits />}
          {isOwner && <CAAIssuersCard />}
        </TabsContent>
      </Tabs>
    </div>
  );
}
