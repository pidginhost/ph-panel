import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { apps as appsApi, type AppCatalog } from "../../lib/api/admin";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Label } from "@phpanel/ui/components/label";
import { Textarea } from "@phpanel/ui/components/textarea";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { ArrowLeft } from "lucide-react";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";

export function AppFormPage() {
  const { t } = useTranslation();
  const { id } = useParams();
  const navigate = useNavigate();
  const isEdit = !!id;

  // Empty on create so the example in the placeholder is visible.
  const [manifestText, setManifestText] = useState("");
  const [savedSlug, setSavedSlug] = useState("");
  const [manifestError, setManifestError] = useState("");
  const [enabled, setEnabled] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(isEdit);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [missing, setMissing] = useState(false);

  useEffect(() => {
    if (!id) return;
    setLoading(true);
    setLoadError(null);
    setMissing(false);
    appsApi.list().then((r) => {
      const rows = (r.data as AppCatalog[]) || [];
      const row = rows.find((x) => x.id === id);
      if (!row) {
        setMissing(true);
        setLoading(false);
        return;
      }
      setManifestText(JSON.stringify(row.manifest, null, 2));
      setSavedSlug(row.slug);
      setEnabled(row.enabled);
      setLoading(false);
    }).catch((err: unknown) => {
      setLoadError(err instanceof Error ? err.message : "");
      setLoading(false);
    });
  }, [id, loadAttempt]);

  function handleManifestChange(text: string) {
    setManifestText(text);
    try {
      JSON.parse(text);
      setManifestError("");
    } catch (e) {
      setManifestError(e instanceof Error ? e.message : String(e));
    }
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setError("");

    let manifest: unknown;
    try {
      manifest = JSON.parse(manifestText);
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      toast.error(t("apps.invalidJson", { msg }));
      return;
    }

    // The server keeps the old slug on update, so a changed one would be
    // dropped while the page reports a successful save.
    if (savedSlug && (manifest as { slug?: unknown } | null)?.slug !== savedSlug) {
      setError(t("apps.slugImmutable", { slug: savedSlug }));
      return;
    }

    setSubmitting(true);
    try {
      if (isEdit && id) {
        await appsApi.update(id, { manifest, enabled });
        toast.success(t("apps.updated"));
      } else {
        await appsApi.create({ manifest, enabled });
        toast.success(t("apps.created"));
      }
      navigate("/apps");
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("apps.saveFailed");
      setError(msg);
    } finally {
      setSubmitting(false);
    }
  }

  if (loading) return <PageLoader />;
  if (loadError !== null) {
    return (
      <ErrorBanner
        message={loadError ? `${t("apps.loadFailed")}: ${loadError}` : t("apps.loadFailed")}
        onRetry={() => setLoadAttempt((n) => n + 1)}
      />
    );
  }
  // An empty form here would save against an app that is gone.
  if (missing) {
    return (
      <div>
        <ErrorBanner message={t("apps.notFound")} />
        <Button variant="outline" size="sm" asChild>
          <Link to="/apps">{t("apps.back")}</Link>
        </Button>
      </div>
    );
  }

  return (
    <div>
      <div className="flex items-center gap-2 mb-4">
        <IconButton tooltip={t("apps.back")} size="icon-sm" onClick={() => navigate("/apps")}>
          <ArrowLeft className="h-4 w-4" />
        </IconButton>
        <h2 className="text-2xl font-bold">
          {isEdit ? t("apps.editApp") : t("apps.createApp")}
        </h2>
      </div>

      <Card className="max-w-2xl">
        <CardHeader>
          <CardTitle>{t("apps.manifest")}</CardTitle>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSubmit} className="space-y-4">
            {error && (
              <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{error}</div>
            )}

            <div className="space-y-1.5">
              <Label htmlFor="manifest">{t("apps.manifestLabel")}</Label>
              <p className="text-xs text-muted-foreground">{t("apps.manifestHint")}</p>
              <Textarea
                id="manifest"
                className="font-mono text-xs"
                rows={20}
                required
                value={manifestText}
                onChange={(e) => handleManifestChange(e.target.value)}
                placeholder={'{\n  "slug": "my-app",\n  "name": "My App",\n  "version": "1.0.0",\n  "fetch": {\n    "url": "https://example.com/my-app-1.0.0.tar.gz",\n    "sha256": "abc123..."\n  },\n  "setup": "install.sh"\n}'}
              />
              {manifestError && (
                <p className="text-xs text-destructive">{t("apps.invalidJson", { msg: manifestError })}</p>
              )}
            </div>

            <div className="flex items-center gap-2">
              <Checkbox
                id="enabled"
                checked={enabled}
                onCheckedChange={(checked) => setEnabled(checked === true)}
              />
              <Label htmlFor="enabled">{t("apps.enabled")}</Label>
            </div>

            <div className="flex gap-2 pt-2">
              <Button type="submit" disabled={submitting || !!manifestError}>
                {submitting
                  ? t("common.saving")
                  : isEdit
                    ? t("common.save")
                    : t("common.create")}
              </Button>
              <Button type="button" variant="ghost" onClick={() => navigate("/apps")}>
                {t("common.cancel")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>
    </div>
  );
}
