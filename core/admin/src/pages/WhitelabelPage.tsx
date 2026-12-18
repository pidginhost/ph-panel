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

export function WhitelabelPage() {
  const { t } = useTranslation();
  const fetchEffective = useWhitelabelStore((s) => s.fetchEffective);
  const [form, setForm] = useState<Partial<WhitelabelSettings>>({});
  const [savedLogo, setSavedLogo] = useState("");
  const [loading, setLoading] = useState(true);
  // Saving sends the whole form, so a failed load must not leave an empty
  // form that would overwrite the stored branding.
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [saving, setSaving] = useState(false);
  const [colorInvalid, setColorInvalid] = useState(false);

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

  function update(field: keyof WhitelabelSettings, value: string) {
    setForm((prev) => ({ ...prev, [field]: value }));
    if (field === "primary_color") setColorInvalid(false);
  }

  // The colour swatch only accepts a full hex code; anything else falls back.
  const colorOk = !form.primary_color || /^#[0-9a-fA-F]{6}$/.test(form.primary_color);
  const swatchColor = form.primary_color && colorOk ? form.primary_color : "#4F46E5";

  async function handleSave(e: React.FormEvent) {
    e.preventDefault();
    if (!colorOk) {
      setColorInvalid(true);
      return;
    }
    setSaving(true);
    try {
      const saved = await whitelabel.update(form);
      setForm(saved);
      setSavedLogo(saved.logo_url);
      await fetchEffective();
      toast.success(t("whitelabel.saved"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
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

  return (
    <form onSubmit={handleSave}>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("whitelabel.title")}</h2>
        <Button type="submit" disabled={saving} className="gap-1">
          {saving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
          {t("common.save")}
        </Button>
      </div>

      <div className="max-w-2xl space-y-6">
        {/* Branding */}
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("whitelabel.branding")}</CardTitle>
            <CardDescription>{t("whitelabel.brandingDescription")}</CardDescription>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="grid gap-1.5">
              <Label htmlFor="wl-brand-name">{t("whitelabel.brandName")}</Label>
              <Input
                id="wl-brand-name"
                value={form.brand_name || ""}
                onChange={(e) => update("brand_name", e.target.value)}
                placeholder="My Hosting"
              />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="wl-logo-url">{t("whitelabel.logoUrl")}</Label>
              <Input
                id="wl-logo-url"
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
              <Label htmlFor="wl-primary-color">{t("whitelabel.primaryColor")}</Label>
              <div className="flex items-center gap-2">
                <input
                  type="color"
                  aria-label={t("whitelabel.primaryColor")}
                  value={swatchColor}
                  onChange={(e) => update("primary_color", e.target.value)}
                  className="h-9 w-12 rounded border cursor-pointer"
                />
                <Input
                  id="wl-primary-color"
                  value={form.primary_color || ""}
                  onChange={(e) => update("primary_color", e.target.value)}
                  placeholder="#4F46E5"
                  className="w-32"
                  aria-invalid={colorInvalid}
                  aria-describedby={colorInvalid ? "wl-primary-color-error" : undefined}
                />
                <div
                  className="h-9 px-4 rounded flex items-center text-white text-xs font-medium"
                  style={{ backgroundColor: swatchColor }}
                >
                  {t("whitelabel.colorPreview")}
                </div>
              </div>
              {colorInvalid && (
                <p id="wl-primary-color-error" role="alert" className="text-xs text-destructive">
                  {t("whitelabel.primaryColorInvalid")}
                </p>
              )}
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
              <Label htmlFor="wl-contact-email">{t("whitelabel.contactEmail")}</Label>
              <Input
                id="wl-contact-email"
                type="email"
                value={form.contact_email || ""}
                onChange={(e) => update("contact_email", e.target.value)}
                placeholder="support@example.com"
              />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="wl-contact-phone">{t("whitelabel.contactPhone")}</Label>
              <Input
                id="wl-contact-phone"
                value={form.contact_phone || ""}
                onChange={(e) => update("contact_phone", e.target.value)}
                placeholder="+1 (555) 123-4567"
              />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="wl-contact-url">{t("whitelabel.contactUrl")}</Label>
              <Input
                id="wl-contact-url"
                value={form.contact_url || ""}
                onChange={(e) => update("contact_url", e.target.value)}
                placeholder="https://example.com"
              />
            </div>
          </CardContent>
        </Card>
      </div>
    </form>
  );
}
