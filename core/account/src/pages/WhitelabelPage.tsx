import { BrandLogo } from "@phpanel/core-shared/components/BrandLogo";
import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { whitelabel, type WhitelabelSettings } from "@phpanel/core-shared/lib/api/whitelabel";
import { useWhitelabelStore } from "@phpanel/core-shared/stores/whitelabel.store";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Button } from "@phpanel/ui/components/button";
import { Save, Loader2 } from "lucide-react";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { Alert, AlertDescription } from "@phpanel/ui/components/alert";

// The API returns this id for settings that were never saved.
const UNSAVED_ID = "00000000-0000-0000-0000-000000000000";

type OwnSettings = Partial<WhitelabelSettings>;

export function WhitelabelPage() {
  const { t } = useTranslation();
  const fetchEffective = useWhitelabelStore((s) => s.fetchEffective);
  const effective = useWhitelabelStore((s) => s.settings);
  const [form, setForm] = useState<OwnSettings>({});
  const [savedLogo, setSavedLogo] = useState("");
  const [loading, setLoading] = useState(true);
  // Saving sends the whole form, so a failed load must not leave an empty
  // form that would overwrite the stored branding.
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    let active = true;
    setLoading(true);
    setLoadError(null);
    whitelabel.getOwn().then((s) => {
      if (!active) return;
      setForm(s);
      setSavedLogo(s.logo_url);
      setLoading(false);
    }).catch((err: unknown) => {
      if (!active) return;
      setLoadError(err instanceof Error ? err.message : "");
      setLoading(false);
    });
    return () => { active = false; };
  }, [loadAttempt]);

  function update(field: keyof OwnSettings, value: string) {
    setForm((prev) => ({ ...prev, [field]: value }));
  }

  async function handleSave() {
    setSaving(true);
    try {
      const saved = await whitelabel.update(form);
      setForm(saved);
      setSavedLogo(saved.logo_url);
      await fetchEffective();
      toast.success(t("whitelabel.saved"));
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("whitelabel.saveFailed"));
    } finally {
      setSaving(false);
    }
  }

  if (loading) return <PageLoader />;
  if (loadError !== null) {
    return (
      <div>
        <h2 className="text-2xl font-bold mb-4">{t("whitelabel.title")}</h2>
        <ErrorBanner
          message={loadError ? `${t("whitelabel.loadFailed")}: ${loadError}` : t("whitelabel.loadFailed")}
          onRetry={() => setLoadAttempt((n) => n + 1)}
        />
      </div>
    );
  }

  // Saved settings only apply when the plan includes branding; without it
  // the panel keeps showing someone else's.
  const notApplied = !!form.id && form.id !== UNSAVED_ID && !!effective?.id && effective.id !== form.id;

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("whitelabel.title")}</h2>
        <Button onClick={handleSave} disabled={saving} className="gap-1">
          {saving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
          {t("common.save")}
        </Button>
      </div>

      <div className="max-w-2xl space-y-6">
        {notApplied && (
          <Alert>
            <AlertDescription>{t("whitelabel.notApplied")}</AlertDescription>
          </Alert>
        )}
        {/* Branding */}
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("whitelabel.branding")}</CardTitle>
            <CardDescription>{t("whitelabel.brandingDescription")}</CardDescription>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="grid gap-1.5">
              <Label htmlFor="brandName">{t("whitelabel.brandName")}</Label>
              <Input
                id="brandName"
                value={form.brand_name || ""}
                onChange={(e) => update("brand_name", e.target.value)}
                placeholder={t("whitelabel.brandNamePlaceholder")}
              />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="logoUrl">{t("whitelabel.logoUrl")}</Label>
              <Input
                id="logoUrl"
                value={form.logo_url || ""}
                onChange={(e) => update("logo_url", e.target.value)}
                placeholder="https://example.com/logo.png"
              />
              {form.logo_url && form.logo_url === savedLogo && (
                <div className="mt-2 p-3 bg-muted rounded-lg">
                  <BrandLogo url={form.logo_url} preview={form.logo_preview} label={t("whitelabel.logoPreviewAlt")} className="h-10" />
                </div>
              )}
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="primaryColor">{t("whitelabel.primaryColor")}</Label>
              <div className="flex items-center gap-2">
                <input
                  type="color"
                  aria-label={t("whitelabel.primaryColor")}
                  value={form.primary_color || "#4F46E5"}
                  onChange={(e) => update("primary_color", e.target.value)}
                  className="h-9 w-12 rounded border cursor-pointer"
                />
                <Input
                  id="primaryColor"
                  value={form.primary_color || "#4F46E5"}
                  onChange={(e) => update("primary_color", e.target.value)}
                  placeholder="#4F46E5"
                  className="w-32"
                />
                <div
                  className="h-9 px-4 rounded flex items-center text-white text-xs font-medium"
                  style={{ backgroundColor: form.primary_color || "#4F46E5" }}
                >
                  {t("whitelabel.colorPreview")}
                </div>
              </div>
            </div>
          </CardContent>
        </Card>

        {/* Contact Details */}
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("whitelabel.contactDetails")}</CardTitle>
            <CardDescription>{t("whitelabel.contactDescription")}</CardDescription>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="grid gap-1.5">
              <Label htmlFor="contactEmail">{t("whitelabel.contactEmail")}</Label>
              <Input
                id="contactEmail"
                type="email"
                value={form.contact_email || ""}
                onChange={(e) => update("contact_email", e.target.value)}
                placeholder="support@example.com"
              />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="contactPhone">{t("whitelabel.contactPhone")}</Label>
              <Input
                id="contactPhone"
                value={form.contact_phone || ""}
                onChange={(e) => update("contact_phone", e.target.value)}
                placeholder={t("whitelabel.contactPhonePlaceholder")}
              />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="contactUrl">{t("whitelabel.contactUrl")}</Label>
              <Input
                id="contactUrl"
                value={form.contact_url || ""}
                onChange={(e) => update("contact_url", e.target.value)}
                placeholder="https://example.com"
              />
            </div>
          </CardContent>
        </Card>

        {/* Client Portal */}
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("whitelabel.clientPortal")}</CardTitle>
            <CardDescription>{t("whitelabel.clientHostnameHint")}</CardDescription>
          </CardHeader>
          <CardContent>
            <div className="grid gap-1.5">
              <Label htmlFor="clientHostname">{t("resellerForm.clientHostname")}</Label>
              <Input
                id="clientHostname"
                value={form.client_hostname || ""}
                onChange={(e) => update("client_hostname", e.target.value)}
                placeholder={t("resellerForm.clientHostnamePlaceholder")}
              />
            </div>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
