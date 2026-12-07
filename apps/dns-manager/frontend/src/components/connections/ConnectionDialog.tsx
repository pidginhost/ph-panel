import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { getConnectionsAPI } from "../../lib/client";
import type { Connection } from "../../lib/types";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";

interface ConnectionDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  connection: Connection | null;
  onSaved: () => void;
}

const providers = [
  { value: "panel", label: "PH Panel" },
  { value: "cloudflare", label: "Cloudflare" },
  { value: "powerdns", label: "PowerDNS" },
  { value: "route53", label: "AWS Route53" },
  { value: "digitalocean", label: "DigitalOcean" },
  { value: "hetzner", label: "Hetzner DNS" },
  { value: "vultr", label: "Vultr" },
];

export function ConnectionDialog({
  open,
  onOpenChange,
  connection,
  onSaved,
}: ConnectionDialogProps) {
  const { t } = useTranslation();
  const isEdit = !!connection;

  const [name, setName] = useState("");
  const [provider, setProvider] = useState("cloudflare");
  const [apiKey, setApiKey] = useState("");
  const [apiToken, setApiToken] = useState("");
  const [email, setEmail] = useState("");
  const [apiEndpoint, setApiEndpoint] = useState("");
  const [accessKeyId, setAccessKeyId] = useState("");
  const [secretAccessKey, setSecretAccessKey] = useState("");
  const [region, setRegion] = useState("us-east-1");
  const [panelUrl, setPanelUrl] = useState("");
  const [loading, setLoading] = useState(false);
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<string | null>(null);

  useEffect(() => {
    if (connection) {
      setName(connection.name);
      setProvider(connection.provider);
      setApiKey(connection.api_key);
      setApiToken(connection.api_token);
      setEmail(connection.email);
      setApiEndpoint(connection.api_endpoint);
      setAccessKeyId(connection.access_key_id);
      setSecretAccessKey(connection.secret_access_key);
      setRegion(connection.region || "us-east-1");
      setPanelUrl(connection.panel_url || "");
    } else {
      setName("");
      setProvider("panel");
      setApiKey("");
      setApiToken("");
      setEmail("");
      setApiEndpoint("");
      setAccessKeyId("");
      setSecretAccessKey("");
      setRegion("us-east-1");
      setPanelUrl("");
    }
    setTestResult(null);
  }, [connection, open]);

  function buildConnection(): Connection {
    return {
      id: connection?.id || "",
      name,
      provider: provider as Connection["provider"],
      api_key: apiKey,
      api_token: apiToken,
      email,
      api_endpoint: apiEndpoint,
      access_key_id: accessKeyId,
      secret_access_key: secretAccessKey,
      region,
      panel_url: panelUrl,
      last_used: "",
    };
  }

  async function handleSave() {
    setLoading(true);
    try {
      await getConnectionsAPI().saveConnection(buildConnection());
      onSaved();
    } catch (err) {
      setTestResult(
        err instanceof Error ? err.message : "Save failed",
      );
    } finally {
      setLoading(false);
    }
  }

  async function handleTest() {
    setTesting(true);
    setTestResult(null);
    try {
      await getConnectionsAPI().testConnection(buildConnection());
      setTestResult("success");
    } catch (err) {
      setTestResult(
        err instanceof Error ? err.message : "Connection failed",
      );
    } finally {
      setTesting(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {isEdit ? t("editConnection") : t("addConnection")}
          </DialogTitle>
        </DialogHeader>

        <div className="space-y-4">
          <div className="space-y-2">
            <Label>{t("connectionName")}</Label>
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="My DNS Provider"
            />
          </div>

          <div className="space-y-2">
            <Label>{t("provider")}</Label>
            <Select value={provider} onValueChange={setProvider}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {providers.map((p) => (
                  <SelectItem key={p.value} value={p.value}>
                    {p.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          {/* PH Panel fields */}
          {provider === "panel" && (
            <>
              <div className="space-y-2">
                <Label>{t("panelUrl")}</Label>
                <Input
                  value={panelUrl}
                  onChange={(e) => setPanelUrl(e.target.value)}
                  placeholder="https://panel.example.com"
                />
              </div>
              <div className="space-y-2">
                <Label>{t("apiToken")}</Label>
                <Input
                  type="password"
                  value={apiToken}
                  onChange={(e) => setApiToken(e.target.value)}
                  placeholder="phpt_..."
                />
              </div>
            </>
          )}

          {/* Cloudflare fields */}
          {provider === "cloudflare" && (
            <>
              <div className="space-y-2">
                <Label>API Token ({t("preferred")})</Label>
                <Input
                  type="password"
                  value={apiToken}
                  onChange={(e) => setApiToken(e.target.value)}
                  placeholder="Scoped API Token"
                />
              </div>
              <div className="text-xs text-muted-foreground text-center">
                {t("or")}
              </div>
              <div className="grid grid-cols-2 gap-2">
                <div className="space-y-2">
                  <Label>Global API Key</Label>
                  <Input
                    type="password"
                    value={apiKey}
                    onChange={(e) => setApiKey(e.target.value)}
                  />
                </div>
                <div className="space-y-2">
                  <Label>Email</Label>
                  <Input
                    value={email}
                    onChange={(e) => setEmail(e.target.value)}
                  />
                </div>
              </div>
            </>
          )}

          {/* PowerDNS fields */}
          {provider === "powerdns" && (
            <>
              <div className="space-y-2">
                <Label>API Endpoint</Label>
                <Input
                  value={apiEndpoint}
                  onChange={(e) => setApiEndpoint(e.target.value)}
                  placeholder="http://ns1.example.com:8081"
                />
              </div>
              <div className="space-y-2">
                <Label>API Key</Label>
                <Input
                  type="password"
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                />
              </div>
            </>
          )}

          {/* Route53 fields */}
          {provider === "route53" && (
            <>
              <div className="space-y-2">
                <Label>Access Key ID</Label>
                <Input
                  value={accessKeyId}
                  onChange={(e) => setAccessKeyId(e.target.value)}
                />
              </div>
              <div className="space-y-2">
                <Label>Secret Access Key</Label>
                <Input
                  type="password"
                  value={secretAccessKey}
                  onChange={(e) => setSecretAccessKey(e.target.value)}
                />
              </div>
              <div className="space-y-2">
                <Label>Region</Label>
                <Input
                  value={region}
                  onChange={(e) => setRegion(e.target.value)}
                  placeholder="us-east-1"
                />
              </div>
            </>
          )}

          {/* DO / Hetzner fields */}
          {(provider === "digitalocean" || provider === "hetzner") && (
            <div className="space-y-2">
              <Label>API Token</Label>
              <Input
                type="password"
                value={apiToken}
                onChange={(e) => setApiToken(e.target.value)}
              />
            </div>
          )}

          {/* Vultr fields */}
          {provider === "vultr" && (
            <div className="space-y-2">
              <Label>API Key</Label>
              <Input
                type="password"
                value={apiKey}
                onChange={(e) => setApiKey(e.target.value)}
              />
            </div>
          )}

          {testResult && (
            <div
              className={`text-xs p-2 rounded ${
                testResult === "success"
                  ? "bg-green-100 text-green-700 dark:bg-green-900 dark:text-green-300"
                  : "bg-destructive/10 text-destructive"
              }`}
            >
              {testResult === "success"
                ? t("connectionSuccessful")
                : testResult}
            </div>
          )}
        </div>

        <DialogFooter className="gap-2">
          <Button
            type="button"
            variant="outline"
            onClick={handleTest}
            disabled={testing || !name}
          >
            {testing ? t("testing") : t("testConnection")}
          </Button>
          <Button onClick={handleSave} disabled={loading || !name}>
            {loading ? t("saving") : t("save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
