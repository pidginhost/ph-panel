import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { runtimes as runtimesApi, type Runtime, type RuntimeHealthCheckSpec } from "../../lib/api/admin";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Badge } from "@phpanel/ui/components/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Textarea } from "@phpanel/ui/components/textarea";
import { ArrowLeft, X } from "lucide-react";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { apiErrorCode } from "@phpanel/core-shared/lib/api/client";

const SOCKET_TYPES = ["unix", "tcp", "stdio"];

export function RuntimeFormPage() {
  const { t } = useTranslation();
  const { id } = useParams();
  const navigate = useNavigate();
  const isEdit = !!id;

  const [name, setName] = useState("");
  const [version, setVersion] = useState("");
  const [binary, setBinary] = useState("");
  const [argsText, setArgsText] = useState("");
  const [socketType, setSocketType] = useState("unix");
  const [configTemplate, setConfigTemplate] = useState("");
  const [nsjailProfile, setNsjailProfile] = useState("");
  // Packages: stored with agent platform keys: debian / rhel.
  // Edited in the UI as a textarea per distro for simplicity — one
  // package per line. Keep an explicit set of distro keys so edits
  // don't drop empty distros that the user wants to retain.
  const [pkgUbuntu, setPkgUbuntu] = useState("");
  const [pkgAlma, setPkgAlma] = useState("");
  const [envText, setEnvText] = useState("");
  const [hcType, setHcType] = useState("");
  const [hcTimeout, setHcTimeout] = useState("");
  const [hcPath, setHcPath] = useState("");
  const [scope, setScope] = useState<string[]>([]);
  const [scopeInput, setScopeInput] = useState("");
  const [knownLabels, setKnownLabels] = useState<string[]>([]);

  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(isEdit);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [missing, setMissing] = useState(false);

  useEffect(() => {
    // Labels are only suggestions; the form works without them.
    runtimesApi.listLabels().then((r) => setKnownLabels((r.data as string[]) || [])).catch(() => undefined);
  }, []);

  useEffect(() => {
    if (!id) return;
    setLoading(true);
    setLoadError(null);
    setMissing(false);
    runtimesApi.list().then((r) => {
      const rows = (r.data as Runtime[]) || [];
      const rt = rows.find((x) => x.id === id);
      if (!rt) {
        setMissing(true);
        setLoading(false);
        return;
      }
      setName(rt.name);
      setVersion(rt.version);
      setBinary(rt.binary || "");
      setArgsText((rt.args || []).join("\n"));
      setSocketType(rt.socket_type || "unix");
      setConfigTemplate(rt.config_template || "");
      setNsjailProfile(rt.nsjail_profile || "");
      setPkgUbuntu((rt.packages?.debian || rt.packages?.ubuntu || []).join("\n"));
      setPkgAlma((rt.packages?.rhel || rt.packages?.alma || []).join("\n"));
      setEnvText(
        Object.entries(rt.env || {})
          .map(([k, v]) => `${k}=${v}`)
          .join("\n"),
      );
      setHcType(rt.health_check?.type || "");
      setHcTimeout(rt.health_check?.timeout || "");
      setHcPath(rt.health_check?.path || "");
      setScope(rt.scope || []);
      setLoading(false);
    }).catch((err: unknown) => {
      setLoadError(err instanceof Error ? err.message : "");
      setLoading(false);
    });
  }, [id, loadAttempt]);

  const labelSuggestions = useMemo(
    () => knownLabels.filter((l) => !scope.includes(l)),
    [knownLabels, scope],
  );

  function addLabel(raw: string) {
    const v = raw.trim().toLowerCase();
    if (!v) return;
    if (scope.includes(v)) return;
    setScope([...scope, v]);
    setScopeInput("");
  }

  function removeLabel(l: string) {
    setScope(scope.filter((x) => x !== l));
  }

  function parseLines(s: string): string[] {
    return s
      .split("\n")
      .map((l) => l.trim())
      .filter((l) => l.length > 0);
  }

  // Returns the first line that is not KEY=VALUE, so it is never dropped silently.
  function parseEnv(s: string): Record<string, string> | string {
    const out: Record<string, string> = {};
    for (const line of s.split("\n")) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      const eq = trimmed.indexOf("=");
      if (eq < 1) return trimmed;
      out[trimmed.slice(0, eq).trim()] = trimmed.slice(eq + 1).trim();
    }
    return out;
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    const env = parseEnv(envText);
    if (typeof env === "string") {
      setError(t("runtimes.envInvalidLine", { line: env }));
      return;
    }
    setSubmitting(true);
    const packages: Record<string, string[]> = {};
    const ubuntu = parseLines(pkgUbuntu);
    const alma = parseLines(pkgAlma);
    if (ubuntu.length > 0) packages.debian = ubuntu;
    if (alma.length > 0) packages.rhel = alma;

    const healthCheck: RuntimeHealthCheckSpec = {
      type: hcType.trim(),
      timeout: hcTimeout.trim(),
      path: hcPath.trim(),
    };

    const data: Partial<Runtime> = {
      name: name.trim(),
      version: version.trim(),
      binary: binary.trim(),
      args: parseLines(argsText),
      socket_type: socketType,
      config_template: configTemplate.trim(),
      nsjail_profile: nsjailProfile.trim(),
      packages,
      env,
      health_check: healthCheck,
      scope,
    };

    try {
      if (isEdit && id) {
        await runtimesApi.update(id, data);
        toast.success(t("runtimes.updated"));
      } else {
        await runtimesApi.create(data);
        toast.success(t("runtimes.created"));
      }
      navigate("/runtimes");
    } catch (err) {
      if (apiErrorCode(err) === "runtime_already_exists") {
        setError(t("runtimes.duplicate"));
      } else {
        setError(err instanceof Error ? err.message : t("runtimes.saveFailed"));
      }
    } finally {
      setSubmitting(false);
    }
  }

  if (loading) return <PageLoader />;
  if (loadError !== null) {
    return (
      <ErrorBanner
        message={loadError ? `${t("runtimes.loadFailed")}: ${loadError}` : t("runtimes.loadFailed")}
        onRetry={() => setLoadAttempt((n) => n + 1)}
      />
    );
  }
  // An empty form here would save against a runtime that is gone.
  if (missing) {
    return (
      <div>
        <ErrorBanner message={t("runtimes.notFound")} />
        <Button variant="outline" size="sm" asChild>
          <Link to="/runtimes">{t("runtimes.back")}</Link>
        </Button>
      </div>
    );
  }

  return (
    <div>
      <div className="flex items-center gap-2 mb-4">
        <IconButton tooltip={t("runtimes.back")} size="icon-sm" onClick={() => navigate("/runtimes")}>
          <ArrowLeft className="h-4 w-4" />
        </IconButton>
        <h2 className="text-2xl font-bold">
          {isEdit
            ? t("runtimes.editRuntime")
            : t("runtimes.createRuntime")}
        </h2>
      </div>

      <Card className="max-w-2xl">
        <CardHeader>
          <CardTitle>{t("runtimes.details")}</CardTitle>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSubmit} className="space-y-4">
            {error && (
              <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{error}</div>
            )}

            <div className="grid grid-cols-2 gap-4">
              <div className="space-y-1.5">
                <Label htmlFor="name">{t("common.name")}</Label>
                <Input
                  id="name"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder="php"
                  required
                  disabled={isEdit}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="version">{t("runtimes.version")}</Label>
                <Input
                  id="version"
                  value={version}
                  onChange={(e) => setVersion(e.target.value)}
                  placeholder="8.4"
                  required
                  disabled={isEdit}
                />
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="binary">{t("runtimes.binary")}</Label>
              <Input
                id="binary"
                value={binary}
                onChange={(e) => setBinary(e.target.value)}
                placeholder="/usr/sbin/php-fpm8.4"
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="args">{t("runtimes.args")}</Label>
              <Textarea
                id="args"
                value={argsText}
                onChange={(e) => setArgsText(e.target.value)}
                rows={3}
                placeholder={"--nodaemonize\n--fpm-config\n{config}"}
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="socket-type">{t("runtimes.socketType")}</Label>
              <Select value={socketType} onValueChange={setSocketType}>
                <SelectTrigger id="socket-type">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {SOCKET_TYPES.map((s) => (
                    <SelectItem key={s} value={s}>
                      {s}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-xs text-muted-foreground">
                {t("runtimes.socketPlacementHint")}
              </p>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="config-template">
                {t("runtimes.configTemplate")}
              </Label>
              <Input
                id="config-template"
                value={configTemplate}
                onChange={(e) => setConfigTemplate(e.target.value)}
                placeholder="/etc/phpanel/templates/php-fpm.conf.tmpl"
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="nsjail-profile">{t("runtimes.nsjailProfile")}</Label>
              <Input
                id="nsjail-profile"
                value={nsjailProfile}
                onChange={(e) => setNsjailProfile(e.target.value)}
                placeholder="php-fpm"
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="pkg-ubuntu">
                {t("runtimes.packagesUbuntu")}
              </Label>
              <Textarea
                id="pkg-ubuntu"
                value={pkgUbuntu}
                onChange={(e) => setPkgUbuntu(e.target.value)}
                rows={3}
                placeholder={"php8.4-fpm\nphp8.4-cli"}
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="pkg-alma">
                {t("runtimes.packagesAlma")}
              </Label>
              <Textarea
                id="pkg-alma"
                value={pkgAlma}
                onChange={(e) => setPkgAlma(e.target.value)}
                rows={3}
                placeholder={"php-fpm\nphp-cli"}
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="env">
                {t("runtimes.env")}
              </Label>
              <Textarea
                id="env"
                value={envText}
                onChange={(e) => setEnvText(e.target.value)}
                rows={3}
                placeholder={"PATH=/usr/local/bin:/usr/bin\nLANG=C.UTF-8"}
              />
            </div>

            <Card className="bg-muted/30">
              <CardHeader className="pb-2">
                <CardTitle className="text-sm">
                  {t("runtimes.healthCheck")}
                </CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <div className="grid grid-cols-3 gap-3">
                  <div className="space-y-1.5">
                    <Label htmlFor="hc-type">{t("common.type")}</Label>
                    <Input
                      id="hc-type"
                      value={hcType}
                      onChange={(e) => setHcType(e.target.value)}
                      placeholder="fcgi-status"
                    />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="hc-timeout">{t("runtimes.hcTimeout")}</Label>
                    <Input
                      id="hc-timeout"
                      value={hcTimeout}
                      onChange={(e) => setHcTimeout(e.target.value)}
                      placeholder="2s"
                    />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="hc-path">{t("runtimes.hcPath")}</Label>
                    <Input
                      id="hc-path"
                      value={hcPath}
                      onChange={(e) => setHcPath(e.target.value)}
                      placeholder="/status"
                    />
                  </div>
                </div>
              </CardContent>
            </Card>

            <div className="space-y-1.5">
              <Label htmlFor="scope-input">{t("runtimes.scopeLabel")}</Label>
              <p className="text-xs text-muted-foreground">
                {t("runtimes.scopeHint")}
              </p>
              {scope.length > 0 && (
                <div className="flex flex-wrap gap-1">
                  {scope.map((l) => (
                    <Badge key={l} variant="secondary" className="text-xs gap-1">
                      {l}
                      <button
                        type="button"
                        className="ml-0.5 hover:text-destructive"
                        onClick={() => removeLabel(l)}
                        aria-label={t("runtimes.removeLabel", { label: l })}
                      >
                        <X className="h-3 w-3" />
                      </button>
                    </Badge>
                  ))}
                </div>
              )}
              <div className="flex gap-2">
                <Input
                  id="scope-input"
                  value={scopeInput}
                  onChange={(e) => setScopeInput(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.preventDefault();
                      addLabel(scopeInput);
                    }
                  }}
                  placeholder={t("runtimes.scopePlaceholder")}
                />
                <Button type="button" variant="outline" onClick={() => addLabel(scopeInput)}>
                  {t("common.add")}
                </Button>
              </div>
              {labelSuggestions.length > 0 && (
                <div className="flex flex-wrap gap-1 pt-1">
                  <span className="text-xs text-muted-foreground self-center">
                    {t("runtimes.knownLabels")}
                  </span>
                  {labelSuggestions.map((l) => (
                    <button
                      key={l}
                      type="button"
                      onClick={() => addLabel(l)}
                      className="text-xs px-1.5 py-0.5 rounded border border-border hover:bg-accent"
                    >
                      + {l}
                    </button>
                  ))}
                </div>
              )}
            </div>

            <div className="flex gap-2 pt-2">
              <Button type="submit" disabled={submitting}>
                {submitting
                  ? t("common.saving")
                  : isEdit
                    ? t("common.save")
                    : t("common.create")}
              </Button>
              <Button type="button" variant="ghost" onClick={() => navigate("/runtimes")}>
                {t("common.cancel")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>
    </div>
  );
}
