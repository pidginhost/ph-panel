import { useState, useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { apiErrorCode } from "@phpanel/core-shared/lib/api/client";
import { apps_installer, databases } from "../lib/api/account";
import type { InstallableApp, InstallableAppField, Database, InstallRecord } from "../lib/api/account";

// ---------------------------------------------------------------------------

// normalizeEngine folds the engine spellings used by the panel, agent and app
// manifests onto a canonical form so that a "mysql" DB is accepted for a
// "mariadb" app (and vice-versa), mirroring the backend normalizeDBEngine logic.
function normalizeEngine(e?: string): string {
  switch ((e ?? "").toLowerCase().trim()) {
    case "mysql": case "mariadb": return "mariadb";
    case "postgres": case "postgresql": return "postgresql";
    default: return (e ?? "").toLowerCase().trim();
  }
}

// ---------------------------------------------------------------------------

export interface AppInstallFormProps {
  app: InstallableApp;
  domainId: string;
  onInstalled?: (r: InstallRecord) => void;
  // A failed or unconfirmed install stays in the list of installed apps until it is removed.
  onFailed?: () => void;
}

// ---------------------------------------------------------------------------

function initValues(fields: InstallableAppField[]): Record<string, string> {
  return Object.fromEntries(fields.map((f) => [f.key, f.default ?? ""]));
}

// ---------------------------------------------------------------------------

const POLL_INTERVAL_MS = 3_000;
// Allow polls past the panel's 16-minute InstallStartTimeout. Without a
// job ID, only a poll after that deadline can report an unconfirmed install.
const POLL_TIMEOUT_MS = 17 * 60 * 1_000;

export function AppInstallForm({ app, domainId, onInstalled, onFailed }: AppInstallFormProps) {
  const { t, i18n } = useTranslation();
  const [values, setValues] = useState<Record<string, string>>(() => initValues(app.inputs));
  const [path, setPath] = useState("");
  const [sizingLevel, setSizingLevel] = useState<string | undefined>(app.sizing?.default);
  const [submitting, setSubmitting] = useState(false);
  // installing is set to the install record immediately after a 202 response.
  // While non-null the form is locked and the polling loop is running.
  const [installing, setInstalling] = useState<InstallRecord | null>(null);

  // Database source state — only relevant when app.needs_db && app.db_shareable
  const [dbSource, setDbSource] = useState<"new" | "existing">("new");
  const [dbId, setDbId] = useState("");
  const [dbPassword, setDbPassword] = useState("");
  // null until the first load answers, so "none found" is never shown early.
  const [availableDbs, setAvailableDbs] = useState<Database[] | null>(null);
  const [dbLoadError, setDbLoadError] = useState("");

  const showDbSection = Boolean(app.needs_db && app.db_shareable);

  // Refs used by the polling loop so closures always read the latest values.
  const pollTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const pollStartRef = useRef<number>(0);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (pollTimerRef.current !== null) {
        clearTimeout(pollTimerRef.current);
        pollTimerRef.current = null;
      }
    };
  }, []);

  function loadDbs() {
    if (!showDbSection) return;
    databases.list().then((res) => {
      if (!mountedRef.current) return;
      const all = res.data ?? [];
      setDbLoadError("");
      setAvailableDbs(all.filter((db) => normalizeEngine(db.engine) === normalizeEngine(app.db_engine)));
    }).catch((err: unknown) => {
      if (!mountedRef.current) return;
      setDbLoadError(err instanceof Error && err.message ? err.message : t("appInstallForm.dbLoadFailed"));
    });
  }

  useEffect(loadDbs, [showDbSection, app.db_engine]);

  // A code with no shared sentence gets the form's own; a bare code is never shown.
  function errorText(err: unknown): string {
    const code = apiErrorCode(err);
    if (code && i18n.exists(`appInstallForm.error.${code}`)) return t(`appInstallForm.error.${code}`);
    return err instanceof Error && err.message && err.message !== code ? err.message : t("appInstallForm.failed");
  }

  const engine = normalizeEngine(app.db_engine);
  const engineName = i18n.exists(`databases.engineName.${engine}`) ? t(`databases.engineName.${engine}`) : engine;

  function setValue(key: string, value: string) {
    setValues((prev) => ({ ...prev, [key]: value }));
  }

  // When "existing" is chosen, both dbId and dbPassword must be filled.
  const existingDbIncomplete = dbSource === "existing" && showDbSection && (!dbId || !dbPassword);

  // scheduleNextPoll sets up the recursive polling loop for a given install id.
  function scheduleNextPoll(installId: string) {
    pollTimerRef.current = setTimeout(async () => {
      if (!mountedRef.current) return;

      // Timeout guard
      if (Date.now() - pollStartRef.current >= POLL_TIMEOUT_MS) {
        setInstalling(null);
        setSubmitting(false);
        toast.error(t("appInstallForm.timeout"));
        return;
      }

      try {
        const res = await apps_installer.installStatus(domainId, installId);
        if (!mountedRef.current) return;
        const record = res.data;
        if (!record) {
          // Unexpected empty response — keep polling
          scheduleNextPoll(installId);
          return;
        }

        if (record.status === "ready") {
          // Timer has already fired — no clearTimeout needed here.
          setInstalling(null);
          setSubmitting(false);
          toast.success(t(record.wrote_nothing ? "appInstallForm.alreadyPresent" : "appInstallForm.installed", { name: app.name }));
          onInstalled?.(record);
        } else if (record.status === "failed") {
          // Timer has already fired — no clearTimeout needed here.
          setInstalling(null);
          setSubmitting(false);
          toast.error(record.wrote_nothing ? t("appInstallForm.filesPresent", { name: app.name }) : record.message || t("appInstallForm.failed"));
          onFailed?.();
        } else if (record.status === "unconfirmed") {
          // The server no longer knows how the install ended: the site may work.
          setInstalling(null);
          setSubmitting(false);
          const text = t("appInstallForm.unconfirmed", { name: app.name });
          toast.warning(record.database_owned && record.database_id ? `${text} ${t("appInstallForm.unconfirmedDatabase")}` : text);
          onFailed?.();
        } else {
          // Still installing — schedule the next tick
          scheduleNextPoll(installId);
        }
      } catch (err) {
        if (!mountedRef.current) return;
        // A 400, 403 or 404 will not change on retry, so stop and say why.
        const status = (err as { status?: unknown } | null)?.status;
        if (status === 400 || status === 403 || status === 404) {
          setInstalling(null);
          setSubmitting(false);
          toast.error(errorText(err));
          return;
        }
        // Network hiccup — keep polling rather than giving up
        scheduleNextPoll(installId);
      }
    }, POLL_INTERVAL_MS);
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();

    // Client-side required-field validation
    for (const field of app.inputs) {
      if (field.required && !values[field.key]?.trim()) {
        toast.error(t("appInstallForm.required", { field: field.label }));
        return;
      }
    }

    let database: { source: "new" | "existing"; database_id?: string; password?: string } | undefined;
    if (showDbSection && dbSource === "existing") {
      database = { source: "existing", database_id: dbId, password: dbPassword };
    }

    setSubmitting(true);
    try {
      const r = await apps_installer.installApp(domainId, app.slug, {
        inputs: values,
        path: path.trim() || undefined,
        sizing_level: sizingLevel,
        database,
      });
      const record = r.data;
      if (!record?.id) {
        // Successful HTTP response but no install id — unexpected; bail out cleanly.
        setInstalling(null);
        setSubmitting(false);
        toast.error(t("appInstallForm.notStarted"));
        return;
      }
      // 202 accepted — enter polling mode; keep submitting=true to lock the form
      setInstalling(record);
      pollStartRef.current = Date.now();
      scheduleNextPoll(record.id);
      // Do NOT setSubmitting(false) here — the lock is released by the poll
    } catch (err) {
      toast.error(errorText(err));
      setSubmitting(false);
    }
  }

  // While polling show a minimal locked view instead of the full form.
  if (installing) {
    return (
      <Card>
        <CardHeader>
          <CardTitle>{t("appInstallForm.title", { name: app.name })}</CardTitle>
        </CardHeader>
        <CardContent>
          <PageLoader label={t("appInstallForm.installing", { name: app.name })} />
        </CardContent>
      </Card>
    );
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("appInstallForm.title", { name: app.name })}</CardTitle>
      </CardHeader>
      <CardContent>
        <form onSubmit={handleSubmit} className="space-y-4">
          {/* Dynamic fields from the app manifest */}
          {app.inputs.map((field) => (
            <FieldControl
              key={field.key}
              field={field}
              value={values[field.key] ?? ""}
              onChange={(v) => setValue(field.key, v)}
            />
          ))}

          {/* Optional install sub-path */}
          <div className="space-y-1.5">
            <Label htmlFor="app-install-path">{t("appInstallForm.path")}</Label>
            <Input
              id="app-install-path"
              placeholder="/blog"
              value={path}
              onChange={(e) => setPath(e.target.value)}
              aria-describedby="app-install-path-hint"
            />
            <p id="app-install-path-hint" className="text-xs text-muted-foreground">
              {t("appInstallForm.pathHint")}
            </p>
          </div>

          {/* Sizing selector — only when the manifest includes sizing */}
          {app.sizing && (
            <div className="space-y-1.5">
              <Label htmlFor="app-sizing">{t("appInstallForm.sizing")}</Label>
              <Select value={sizingLevel} onValueChange={setSizingLevel}>
                <SelectTrigger id="app-sizing">
                  <SelectValue placeholder={t("appInstallForm.sizingPlaceholder")} />
                </SelectTrigger>
                <SelectContent>
                  {app.sizing.presets.map((preset) => (
                    <SelectItem key={preset.level} value={preset.level}>
                      {i18n.exists(`appInstallForm.size.${preset.level}`)
                        ? t(`appInstallForm.size.${preset.level}`)
                        : preset.level}{" "}
                      ({preset.note})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}

          {/* Database source — only for prefix-capable apps */}
          {showDbSection && (
            <div className="space-y-2">
              <Label id="app-db-source">{t("appInstallForm.database")}</Label>
              <div role="radiogroup" aria-labelledby="app-db-source" className="flex flex-col gap-1.5">
                <label className="flex items-center gap-2 cursor-pointer">
                  <input
                    type="radio"
                    name="db-source"
                    value="new"
                    checked={dbSource === "new"}
                    onChange={() => setDbSource("new")}
                  />
                  <span className="text-sm">{t("appInstallForm.dbNew")}</span>
                </label>
                <label className="flex items-center gap-2 cursor-pointer">
                  <input
                    type="radio"
                    name="db-source"
                    value="existing"
                    checked={dbSource === "existing"}
                    onChange={() => setDbSource("existing")}
                  />
                  <span className="text-sm">{t("appInstallForm.dbExisting")}</span>
                </label>
              </div>

              {dbSource === "existing" && (
                <div className="space-y-3 pl-5">
                  <div className="space-y-1.5">
                    <Label htmlFor="db-select">{t("appInstallForm.database")}</Label>
                    {dbLoadError ? (
                      <ErrorBanner message={dbLoadError} onRetry={loadDbs} />
                    ) : availableDbs === null ? (
                      <PageLoader />
                    ) : availableDbs.length === 0 ? (
                      <p className="text-sm text-muted-foreground">
                        {t("appInstallForm.dbNone", { engine: engineName })}
                      </p>
                    ) : (
                      <select
                        id="db-select"
                        className="flex h-9 w-full rounded-md border border-input bg-transparent px-3 py-1 text-sm shadow-sm transition-colors focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring"
                        value={dbId}
                        onChange={(e) => setDbId(e.target.value)}
                      >
                        <option value="">{t("appInstallForm.dbSelect")}</option>
                        {availableDbs.map((db) => (
                          <option key={db.id} value={db.id}>
                            {db.name} ({db.username})
                          </option>
                        ))}
                      </select>
                    )}
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="db-password">{t("appInstallForm.dbPassword")}</Label>
                    <Input
                      id="db-password"
                      type="password"
                      value={dbPassword}
                      onChange={(e) => setDbPassword(e.target.value)}
                      autoComplete="off"
                    />
                    <p className="text-xs text-muted-foreground">
                      {t("appInstallForm.dbPasswordHint")}
                    </p>
                  </div>
                </div>
              )}
            </div>
          )}

          <Button type="submit" disabled={submitting || existingDbIncomplete}>
            {submitting ? t("appInstallForm.submitting") : t("appInstallForm.submit")}
          </Button>
        </form>
      </CardContent>
    </Card>
  );
}

// ---------------------------------------------------------------------------
// Individual field renderer
// ---------------------------------------------------------------------------

interface FieldControlProps {
  field: InstallableAppField;
  value: string;
  onChange: (v: string) => void;
}

function FieldControl({ field, value, onChange }: FieldControlProps) {
  const { t } = useTranslation();
  const id = `app-field-${field.key}`;
  const required = field.required || undefined;
  const label = (
    <Label htmlFor={id}>
      {field.label}
      {field.required && <span aria-hidden="true">*</span>}
    </Label>
  );

  if (field.type === "select" || field.type === "radio") {
    // Both select and radio are rendered as a Radix Select — there is no
    // Radix Radio primitive in use elsewhere in the account SPA.
    return (
      <div className="space-y-1.5">
        {label}
        <Select value={value} onValueChange={onChange}>
          <SelectTrigger id={id} aria-label={field.label} aria-required={required}>
            <SelectValue placeholder={t("appInstallForm.selectField", { field: field.label })} />
          </SelectTrigger>
          <SelectContent>
            {(field.options ?? []).map((opt) => (
              <SelectItem key={opt.value} value={opt.value}>
                {opt.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>
    );
  }

  if (field.type === "checkbox") {
    return (
      <div className="flex items-center gap-2">
        <Checkbox
          id={id}
          checked={value === "true"}
          onCheckedChange={(checked) => onChange(checked ? "true" : "false")}
          aria-required={required}
        />
        {label}
      </div>
    );
  }

  // text | email | number | password
  return (
    <div className="space-y-1.5">
      {label}
      <Input
        id={id}
        type={field.type}
        aria-required={required}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        autoComplete={field.type === "password" ? "new-password" : undefined}
      />
    </div>
  );
}
