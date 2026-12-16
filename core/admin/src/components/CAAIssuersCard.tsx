import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { ApiError } from "@phpanel/core-shared/lib/api/client";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Label } from "@phpanel/ui/components/label";
import { Textarea } from "@phpanel/ui/components/textarea";
import { dns, type CAAIssuers } from "../lib/api/admin";

const lines = (text: string) => text.split("\n").map((l) => l.trim()).filter(Boolean);

// CAAIssuersCard edits the extra CA domains published as CAA issue records
// on every domain that has CAA records on.
export function CAAIssuersCard() {
  const { t } = useTranslation();
  const [saved, setSaved] = useState<CAAIssuers | null>(null);
  const [text, setText] = useState("");
  const [loadError, setLoadError] = useState("");
  const [fieldError, setFieldError] = useState("");
  const [saving, setSaving] = useState(false);

  const load = useCallback(async () => {
    setLoadError("");
    try {
      const r = await dns.caaIssuers();
      const d = r.data ?? { issuers: [], defaults: [] };
      setSaved(d);
      setText(d.issuers.join("\n"));
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  async function save() {
    setSaving(true);
    setFieldError("");
    try {
      const r = await dns.saveCAAIssuers(lines(text));
      if (r.data) {
        setSaved(r.data);
        setText(r.data.issuers.join("\n"));
      }
      toast.success(t("settings.caaIssuersSaved"));
    } catch (err) {
      if (err instanceof ApiError && err.code === "invalid_caa_issuers") {
        setFieldError(err.message);
      } else {
        toast.error(err instanceof Error && err.message ? err.message : t("errors.caa_issuers_save_failed"));
      }
    } finally {
      setSaving(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">{t("settings.caaIssuersTitle")}</CardTitle>
        <CardDescription>
          {t("settings.caaIssuersDescription", { defaults: (saved?.defaults ?? []).join(", ") })}
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-3">
        {loadError ? (
          <ErrorBanner message={loadError} onRetry={() => void load()} />
        ) : saved === null ? (
          <PageLoader />
        ) : (
          <>
            <div className="space-y-1.5">
              <Label htmlFor="caa-issuers">{t("settings.caaIssuersField")}</Label>
              <Textarea
                id="caa-issuers"
                value={text}
                disabled={saving}
                onChange={(e) => { setText(e.target.value); setFieldError(""); }}
                placeholder="ca.example.net"
                rows={3}
                className="max-w-md font-mono text-sm"
                aria-invalid={fieldError ? true : undefined}
                aria-describedby={fieldError ? "caa-issuers-error" : "caa-issuers-hint"}
              />
              {fieldError
                ? <p id="caa-issuers-error" className="text-xs text-destructive">{fieldError}</p>
                : <p id="caa-issuers-hint" className="text-xs text-muted-foreground">{t("settings.caaIssuersHint")}</p>}
            </div>
            <Button size="sm" onClick={() => void save()} disabled={saving}>
              {saving ? t("common.saving") : t("common.save")}
            </Button>
          </>
        )}
      </CardContent>
    </Card>
  );
}
