import { useEffect, useState } from "react";
import { useTheme } from "@phpanel/ui/theme";
import i18n from "./i18n";
import { isDesktop } from "./lib/runtime";
import { apiPath } from "./lib/api-path";
import { initWebSession } from "./lib/client";
import { createSingleFlight } from "./lib/single-flight";
import { setWebSessionInfo, redirectToPanel } from "./lib/web-session";
import { setSessionAccount } from "./lib/csrf";
import { useConnectionStore } from "./stores/connection.store";
import { useDNSStore } from "./stores/dns.store";
import { AppShell } from "./components/layout/AppShell";

const bootstrapWebOnce = createSingleFlight();

export default function App() {
  const [ready, setReady] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const setConnected = useConnectionStore((s) => s.setConnected);
  const fetchZones = useDNSStore((s) => s.fetchZones);
  const { setMode } = useTheme();

  useEffect(() => {
    if (isDesktop) {
      setReady(true);
      return;
    }
    bootstrapWebOnce(bootstrapWeb)
      .then(() => setReady(true))
      .catch((err) => setError(err.message));
  }, [setMode]);

  async function bootstrapWeb() {
    // Form-POST launch (the path the panel uses for non-webmail apps)
    // sets an httpOnly session cookie and 303-redirects here with no
    // token in the URL. The cookie is unreadable from JS, so we
    // validate it via /api/session/me; a 200 means the cookie is live
    // and the server has restored the readable CSRF cookie. There is
    // no other way in — the pre-cookie URL-token bootstrap is gone.
    const meResp = await fetch(apiPath("/api/session/me"), { credentials: "include" });
    if (!meResp.ok) {
      redirectToPanel();
      throw new Error("No session found");
    }
    const data = await meResp.json() as {
      expires_at?: string;
      panel_url?: string;
      account_id?: string;
      preferences?: Record<string, unknown>;
    };
    setSessionAccount(data.account_id);
    setWebSessionInfo({
      sessionId: "",
      panelUrl: data.panel_url || "",
      expiresAt: data.expires_at || "",
    });
    applyCorePanelPreferences(data.preferences, setMode);
    initWebSession();

    setConnected(
      {
        id: "web-session",
        name: "Web Session",
        provider: "cloudflare",
        api_key: "",
        api_token: "",
        email: "",
        api_endpoint: "",
        access_key_id: "",
        secret_access_key: "",
        region: "",
        panel_url: "",
        last_used: "",
      },
      "web",
    );

    await fetchZones();
  }

  if (error) {
    return (
      <div className="min-h-screen bg-background text-foreground flex items-center justify-center">
        <div className="text-center">
          <p className="text-sm text-destructive mb-2">{error}</p>
        </div>
      </div>
    );
  }

  if (!ready) {
    return (
      <div className="min-h-screen bg-background text-foreground flex items-center justify-center">
        <p className="text-sm text-muted-foreground">Loading...</p>
      </div>
    );
  }

  return <AppShell />;
}

function applyCorePanelPreferences(
  preferences: Record<string, unknown> | undefined,
  setMode: (mode: "light" | "dark" | "system") => void,
) {
  const theme = readStringPreference(preferences?.theme);
  if (theme === "light" || theme === "dark" || theme === "system") {
    setMode(theme);
  }

  const language = readStringPreference(preferences?.language);
  if ((language === "en" || language === "ro") && i18n.language !== language) {
    void i18n.changeLanguage(language);
  }
}

function readStringPreference(value: unknown): string {
  if (typeof value !== "string") return "";
  try {
    const decoded = JSON.parse(value) as unknown;
    return typeof decoded === "string" ? decoded : "";
  } catch {
    return value;
  }
}
