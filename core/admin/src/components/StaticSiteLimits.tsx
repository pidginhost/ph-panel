import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { apiGet, apiPut } from "@phpanel/core-shared/lib/api/client";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";

const fields = [
  ["static_sites.max_archive_bytes", "static.archiveLimit", 1100 * 2 ** 20, 512 * 2 ** 20],
  ["static_sites.max_extracted_bytes", "static.expandedLimit", 2 ** 31],
  ["static_sites.max_entries", "static.entriesLimit", 50000],
] as const;

export function StaticSiteLimits() {
  const { t } = useTranslation();
  const [values, setValues] = useState<Record<string, string>>();
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let closed = false;
    apiGet<Record<string, string>>("/api/admin/settings?prefix=static_sites.")
      .then(({ data }) => {
        if (!closed) setValues(Object.fromEntries(fields.map(([key, , max, initial]) => [key, data?.[key] ?? String(initial ?? max)])));
      })
      .catch((err) => {
        if (!closed) setError(err.message || t("errors.settings_load_failed"));
      });
    return () => {
      closed = true;
    };
  }, [attempt, t]);

  async function save(event: React.FormEvent) {
    event.preventDefault();
    if (!values || saving) return;
    setSaving(true);
    setError("");
    try {
      await apiPut("/api/admin/settings", values);
      toast.success(t("static.saved"));
    } catch (e) {
      setError(e instanceof Error ? e.message : t("errors.settings_save_failed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("static.limits")}</CardTitle>
      </CardHeader>
      <CardContent>
        {error && (
          <p role="status" className="text-sm text-destructive">
            {error}
          </p>
        )}
        {!values && error && (
          <Button
            variant="outline"
            onClick={() => {
              setError("");
              setAttempt((n) => n + 1);
            }}
          >
            {t("static.reload")}
          </Button>
        )}
        {values && (
          <form onSubmit={save} className="space-y-4">
            <div className="grid gap-3 md:grid-cols-3">
              {fields.map(([key, label, max]) => (
                <div key={key} className="space-y-1">
                  <Label htmlFor={key}>{t(label)}</Label>
                  <Input
                    required
                    type="number"
                    min={1}
                    max={max}
                    id={key}
                    value={values[key]}
                    disabled={saving}
                    onChange={(event) => setValues({ ...values, [key]: event.target.value })}
                  />
                </div>
              ))}
            </div>
            <Button type="submit" disabled={saving}>
              {t("static.save")}
            </Button>
          </form>
        )}
      </CardContent>
    </Card>
  );
}
