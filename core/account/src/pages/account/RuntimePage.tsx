import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Label } from "@phpanel/ui/components/label";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@phpanel/ui/components/card";
import { Input } from "@phpanel/ui/components/input";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { apiErrorCode } from "@phpanel/core-shared/lib/api/client";
import {
  runtime,
  phpIni,
  type RuntimeSettings,
  type PHPIniOverridesPayload,
  type PHPIniSetting,
} from "../../lib/api/account";

// RuntimePage lets the tenant pick which language stack the agent
// runs for their domains (PHP version is the headline use case).
// Choices are server-driven — the panel returns the allowlist so the
// page picks up new agent runtimes without a frontend deploy.
export function RuntimePage() {
  const { t, i18n } = useTranslation();
  const [settings, setSettings] = useState<RuntimeSettings | null>(null);
  const [name, setName] = useState("");
  const [version, setVersion] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [loadError, setLoadError] = useState("");

  // php.ini override editor (GL #40). The keyset comes from the
  // server (`allowed`) so the SPA never has to ship its own copy of
  // the whitelist — adding a new directive panel-side appears here
  // automatically.
  const [iniData, setIniData] = useState<PHPIniOverridesPayload | null>(null);
  const [iniDraft, setIniDraft] = useState<Record<string, string>>({});
  const [iniSubmitting, setIniSubmitting] = useState(false);
  const [iniLoadError, setIniLoadError] = useState("");

  function loadIni() {
    setIniLoadError("");
    phpIni.get().then((r) => {
      if (!r.data) return;
      setIniData(r.data);
      setIniDraft({ ...r.data.overrides });
    }).catch((e: unknown) => setIniLoadError(e instanceof Error && e.message ? e.message : t("runtime.iniLoadFailed")));
  }

  async function handleSaveIni(e: React.FormEvent) {
    e.preventDefault();
    setIniSubmitting(true);
    try {
      // Strip empties before sending — backend treats absent and
      // empty as the same "clear this directive" intent, but the
      // narrower payload is easier to read in audit logs.
      const cleaned: Record<string, string> = {};
      for (const [k, v] of Object.entries(iniDraft)) {
        if (v.trim() !== "") cleaned[k] = v.trim();
      }
      const r = await phpIni.update(cleaned);
      if (r.data) {
        setIniData(r.data);
        setIniDraft({ ...r.data.overrides });
      }
      toast.success(t("runtime.iniSaved"));
    } catch (err) {
      toast.error(iniErrorMessage(err));
    } finally {
      setIniSubmitting(false);
    }
  }

  // The API refuses a value as "<reason>:<setting>"; say it in words.
  function iniErrorMessage(err: unknown): string {
    const [reason, key] = (apiErrorCode(err) ?? "").split(":");
    if (key) {
      const specific = `runtime.iniError.${reason}`;
      return t(i18n.exists(specific) ? specific : "runtime.iniError.invalid", { key });
    }
    return err instanceof Error && err.message ? err.message : t("runtime.iniSaveFailed");
  }

  function placeholderForKind(s: PHPIniSetting): string {
    switch (s.kind) {
      case "size": return s.max ? t("runtime.iniHint.sizeMax", { max: s.max }) : t("runtime.iniHint.size");
      case "duration_seconds": return s.max ? t("runtime.iniHint.secondsMax", { max: s.max }) : t("runtime.iniHint.seconds");
      case "int": return s.max ? t("runtime.iniHint.intMax", { max: s.max }) : t("runtime.iniHint.int");
      case "bool": return "";
      case "timezone": return t("runtime.iniHint.timezone");
    }
  }

  // PHP reads on/off settings in several spellings; the select shows one.
  function boolChoice(value: string): string {
    const v = value.trim().toLowerCase();
    if (v === "on" || v === "true" || v === "1") return "On";
    if (v === "off" || v === "false" || v === "0") return "Off";
    return "";
  }

  function stackLabel(stack: string): string {
    return i18n.exists(`runtime.stack.${stack}`) ? t(`runtime.stack.${stack}`) : stack;
  }

  function load() {
    setLoadError("");
    runtime
      .get()
      .then((r) => {
        if (!r.data) {
          setLoadError(t("runtime.loadFailed"));
          return;
        }
        setSettings(r.data);
        setName(r.data.name);
        setVersion(r.data.version);
      })
      .catch((e: unknown) => setLoadError(e instanceof Error && e.message ? e.message : t("runtime.loadFailed")));
  }

  useEffect(load, []);
  useEffect(loadIni, []);

  async function handleSave(e: React.FormEvent) {
    e.preventDefault();
    setSubmitting(true);
    setError("");
    try {
      const r = await runtime.update({ name, version });
      if (r.data) setSettings(r.data);
      toast.success(t("runtime.updated"));
    } catch (e) {
      setError(e instanceof Error && e.message ? e.message : t("errors.runtime_update_failed"));
    } finally {
      setSubmitting(false);
    }
  }

  if (!settings) {
    return (
      <div>
        <h2 className="text-2xl font-bold mb-4">{t("runtime.title")}</h2>
        {loadError ? <ErrorBanner message={loadError} onRetry={load} /> : <PageLoader />}
      </div>
    );
  }

  const versionsForSelectedName = settings.choices[name] ?? [];

  return (
    <div>
      <h2 className="text-2xl font-bold mb-4">{t("runtime.title")}</h2>
      <Card className="max-w-2xl">
        <CardHeader>
          <CardTitle>{t("runtime.stackTitle")}</CardTitle>
          <CardDescription>{t("runtime.description")}</CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSave} className="space-y-4">
            {error && <ErrorBanner message={error} />}
            <div className="space-y-1.5">
              <Label htmlFor="runtime-name">
                {t("runtime.name")}
              </Label>
              <select
                id="runtime-name"
                className="border rounded-md px-2 py-1 w-full bg-background"
                value={name}
                onChange={(e) => {
                  const next = e.target.value;
                  setName(next);
                  // Reset version to the first available for the new
                  // stack so the form never carries a (php, 3.12)
                  // mismatch through to submit.
                  const v = settings.choices[next]?.[0] ?? "";
                  setVersion(v);
                }}
              >
                {!settings.choices[name] && (
                  <option value={name} disabled>
                    {t("runtime.optionUnavailable", { value: stackLabel(name) })}
                  </option>
                )}
                {Object.keys(settings.choices).map((k) => (
                  <option key={k} value={k}>
                    {stackLabel(k)}
                  </option>
                ))}
              </select>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="runtime-version">
                {t("runtime.version")}
              </Label>
              <select
                id="runtime-version"
                className="border rounded-md px-2 py-1 w-full bg-background"
                value={version}
                onChange={(e) => setVersion(e.target.value)}
              >
                {!versionsForSelectedName.includes(version) && (
                  <option value={version} disabled>
                    {t("runtime.optionUnavailable", { value: version })}
                  </option>
                )}
                {versionsForSelectedName.map((v) => (
                  <option key={v} value={v}>
                    {v}
                  </option>
                ))}
              </select>
            </div>
            <Button
              type="submit"
              disabled={
                submitting ||
                !versionsForSelectedName.includes(version) ||
                (name === settings.name && version === settings.version)
              }
            >
              {submitting
                ? t("common.saving")
                : t("runtime.save")}
            </Button>
          </form>
        </CardContent>
      </Card>

      {iniLoadError && name === "php" && (
        <div className="max-w-2xl mt-6">
          <ErrorBanner message={iniLoadError} onRetry={loadIni} />
        </div>
      )}

      {iniData && name === "php" && (
        <Card className="max-w-2xl mt-6">
          <CardHeader>
            <CardTitle>{t("runtime.iniTitle")}</CardTitle>
            <CardDescription>{t("runtime.iniDescription")}</CardDescription>
          </CardHeader>
          <CardContent>
            <form onSubmit={handleSaveIni} className="space-y-3">
              {Object.entries(iniData.allowed).sort(([a], [b]) => a.localeCompare(b)).map(([key, setting]) => (
                <div key={key} className="grid grid-cols-3 gap-3 items-center">
                  <Label htmlFor={`ini-${key}`} className="font-mono text-xs">{key}</Label>
                  {setting.kind === "bool" ? (
                    <select
                      id={`ini-${key}`}
                      className="col-span-2 border rounded-md px-2 py-1 w-full bg-background"
                      value={boolChoice(iniDraft[key] ?? "")}
                      onChange={(e) => setIniDraft((d) => ({ ...d, [key]: e.target.value }))}
                    >
                      <option value="">{t("runtime.iniServerDefault")}</option>
                      <option value="On">{t("runtime.iniOn")}</option>
                      <option value="Off">{t("runtime.iniOff")}</option>
                    </select>
                  ) : (
                    <Input
                      id={`ini-${key}`}
                      className="col-span-2"
                      placeholder={placeholderForKind(setting)}
                      value={iniDraft[key] ?? ""}
                      onChange={(e) => setIniDraft((d) => ({ ...d, [key]: e.target.value }))}
                    />
                  )}
                </div>
              ))}
              <Button type="submit" disabled={iniSubmitting}>
                {iniSubmitting ? t("common.saving") : t("runtime.iniSave")}
              </Button>
            </form>
          </CardContent>
        </Card>
      )}
    </div>
  );
}
