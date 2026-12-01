import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import type {
  CpanelProbeRequest,
  CpanelProbeResult,
} from "../../lib/api/cpanel-migrations";

/** The default cPanel UAPI port. FTP, which the destination node uses to pull
 *  the archive, is a separate port the operator never supplies. */
const DEFAULT_UAPI_PORT = 2083;
/** The only ports the panel accepts for a source: cPanel, WHM and HTTPS. */
const SOURCE_PORTS = [DEFAULT_UAPI_PORT, 2087, 443];

export interface SourceStepProps {
  api: { probe(body: CpanelProbeRequest): Promise<CpanelProbeResult> };
  onProbed: (probe: CpanelProbeResult, source: CpanelProbeRequest) => void;
  /** onBack returns to the choice between connecting and uploading. */
  onBack?: () => void;
}

/**
 * SourceStep collects the source account and proves it can be migrated before
 * the operator invests anything in the rest of the wizard.
 *
 * Readiness is the server's verdict, not a rule reimplemented here. The panel
 * already decides whether a probed source can produce a backup, and a second
 * copy of that rule in the browser would be free to disagree with the phase
 * that actually runs.
 */
export function SourceStep({ api, onProbed, onBack }: SourceStepProps) {
  const { t } = useTranslation();
  const [host, setHost] = useState("");
  const [port, setPort] = useState(String(DEFAULT_UAPI_PORT));
  const [username, setUsername] = useState("");
  const [token, setToken] = useState("");
  const [skipTLS, setSkipTLS] = useState(false);
  const [probing, setProbing] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<CpanelProbeResult | null>(null);
  const probedSource = useRef<CpanelProbeRequest | null>(null);

  const complete = host.trim() !== "" && username.trim() !== "" && token !== "";

  function source(): CpanelProbeRequest {
    return {
      source_host: host.trim(),
      source_username: username.trim(),
      source_token: token,
      source_port: Number(port),
      insecure_skip_tls: skipTLS,
    };
  }

  async function testConnection() {
    setProbing(true);
    setError("");
    setResult(null);
    const request = source();
    setToken("");
    probedSource.current = null;
    try {
      const report = await api.probe(request);
      probedSource.current = request;
      setResult(report);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setProbing(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("cpanelMigrations.sourceTitle")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        {result ? (
          <ProbeSummary result={result} host={host} username={username} t={t} />
        ) : (
          <div className="space-y-4">
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="space-y-2">
                <Label htmlFor="cpanel-host">{t("cpanelMigrations.hostname")}</Label>
                <Input
                  id="cpanel-host"
                  value={host}
                  placeholder="cpanel.example.com"
                  onChange={(e) => setHost(e.target.value)}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor="cpanel-port">{t("cpanelMigrations.port")}</Label>
                <Select value={port} onValueChange={setPort}>
                  <SelectTrigger id="cpanel-port" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {SOURCE_PORTS.map((p) => (
                      <SelectItem key={p} value={String(p)}>
                        {p}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-2">
                <Label htmlFor="cpanel-username">{t("cpanelMigrations.username")}</Label>
                <Input
                  id="cpanel-username"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor="cpanel-token">{t("cpanelMigrations.apiToken")}</Label>
                <Input
                  id="cpanel-token"
                  type="password"
                  autoComplete="off"
                  value={token}
                  onChange={(e) => setToken(e.target.value)}
                />
                <p className="text-xs text-muted-foreground">
                  {t("cpanelMigrations.apiTokenHelp")}
                </p>
              </div>
            </div>

            <div className="flex items-start gap-2">
              <Checkbox
                id="cpanel-skip-tls"
                checked={skipTLS}
                onCheckedChange={(v) => setSkipTLS(v === true)}
              />
              <div className="space-y-1">
                <Label htmlFor="cpanel-skip-tls">{t("cpanelMigrations.skipTLS")}</Label>
                <p className="text-xs text-muted-foreground">
                  {t("cpanelMigrations.skipTLSHelp")}
                </p>
              </div>
            </div>

            <Button onClick={testConnection} disabled={!complete || probing}>
              {probing ? t("cpanelMigrations.testingConnection") : t("cpanelMigrations.testConnection")}
            </Button>
          </div>
        )}

        {error ? (
          <p role="alert" className="text-sm text-destructive">
            {error}
          </p>
        ) : null}
        {error && token === "" ? (
          <p className="text-xs text-muted-foreground">{t("cpanelMigrations.tokenCleared")}</p>
        ) : null}

        {result && !result.ready ? (
          <p role="alert" className="text-sm text-destructive">
            {notReadyText(result, t)}
          </p>
        ) : null}

        <div className="flex gap-2">
          {onBack ? (
            <Button variant="outline" onClick={onBack}>
              {t("cpanelMigrations.back")}
            </Button>
          ) : null}
          {result ? (
            <Button
              variant="outline"
              onClick={() => {
                probedSource.current = null;
                setToken("");
                setResult(null);
              }}
            >
              {t("cpanelMigrations.changeSource")}
            </Button>
          ) : null}
          <Button
            disabled={!result?.ready}
            onClick={() => {
              if (result && probedSource.current) onProbed(result, probedSource.current);
            }}
          >
            {t("cpanelMigrations.continue")}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

/** ProbeSummary replaces the form once the source answers. The token is not
 *  among the fields it shows: it has been used, the wizard still holds it in
 *  memory for the create call, and leaving it in the DOM would put the source
 *  account's password in every screenshot of this page. */
function ProbeSummary({
  result,
  host,
  username,
  t,
}: {
  result: CpanelProbeResult;
  host: string;
  username: string;
  t: TFunction;
}) {
  return (
    <dl className="grid gap-2 text-sm sm:grid-cols-2">
      <Field label={t("cpanelMigrations.host")} value={host} />
      <Field label={t("cpanelMigrations.username")} value={username} />
      <Field label={t("cpanelMigrations.mainDomain")} value={result.main_domain} />
      <Field label={t("cpanelMigrations.backupFeature")} value={backupFeatureLabel(result.backup_feature, t)} />
      <Field label={t("cpanelMigrations.diskUsage")} value={quotaLabel(result, t)} />
    </dl>
  );
}

function Field({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <dt className="text-muted-foreground">{label}</dt>
      <dd>{value}</dd>
    </div>
  );
}

/** notReadyText words the reason code a source that answered cannot be
 *  migrated for. A code this build has no sentence for is never shown. */
function notReadyText(result: CpanelProbeResult, t: TFunction): string {
  if (result.backup_feature === "off" || result.reason === "backup_feature_off") {
    return t("cpanelMigrations.backupFeatureOff");
  }
  if (result.reason === "source_quota_too_small") {
    return t("errors.source_quota_too_small", {
      free: Math.round(result.quota_free_mb ?? 0),
      needed: Math.round(result.backup_needed_mb ?? 0),
    });
  }
  return t("cpanelMigrations.sourceNotReady");
}

function backupFeatureLabel(state: CpanelProbeResult["backup_feature"], t: TFunction): string {
  if (state === "on") return t("common.enabled");
  if (state === "off") return t("common.disabled");
  // A cPanel too old to answer Features::has_feature is not a refusal.
  return t("cpanelMigrations.featureUnknown");
}

function quotaLabel(result: CpanelProbeResult, t: TFunction): string {
  const used = Math.round(result.quota_mb_used);
  if (result.quota_unlimited || result.quota_mb_limit === 0) {
    return t("cpanelMigrations.quotaUnlimited", { used });
  }
  return t("cpanelMigrations.quotaUsed", { used, limit: Math.round(result.quota_mb_limit) });
}
