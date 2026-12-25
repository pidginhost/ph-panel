import { useEffect } from "react";
import { useTheme } from "@phpanel/ui/theme";
import i18n from "./i18n";
import { AppShell } from "./components/layout/AppShell";
import { useConnectionStore } from "./stores/connection.store";
import { useDatabaseStore } from "./stores/database.store";
import { initWebSession } from "./lib/client";
import { setWebSessionInfo, redirectToPanel } from "./lib/web-session";
import { setSessionAccount } from "./lib/csrf";
import { isDesktop } from "./lib/runtime";
import { apiPath } from "./lib/api-path";

let _bootstrapping = false;

function App() {
  const { setMode } = useTheme();

  useEffect(() => {
    if (isDesktop || _bootstrapping) return;

    // Form-POST launch sets an httpOnly session cookie before
    // redirecting here. The cookie is unreadable from JS, so ask
    // the server whether a session is live via /api/session/me.
    _bootstrapping = true;
    fetch(apiPath("/api/session/me"), { credentials: "include" })
      .then((res) => {
        if (!res.ok) throw new Error("no_session");
        return res.json() as Promise<{
          expires_at: string;
          panel_url: string;
          account_id?: string;
          preferences?: Record<string, unknown>;
        }>;
      })
      .then((data) => {
        _bootstrapping = false;
        setSessionAccount(data.account_id);
        setWebSessionInfo("", data.panel_url || "", data.expires_at || "");
        applyCorePanelPreferences(data.preferences, setMode);
        restoreSession();
      })
      .catch(() => {
        // Already connected (HMR) — do nothing.
        if (useConnectionStore.getState().connected) {
          _bootstrapping = false;
          return;
        }
        // No cookie session — bounce to the panel. The pre-cookie
        // URL-token bootstrap is gone; form-POST launch is the only
        // way in.
        _bootstrapping = false;
        redirectToPanel();
      });
  }, [setMode]);

  return <AppShell />;
}

function restoreSession() {
  initWebSession();

  useConnectionStore.setState({
    connected: true,
    activeConnection: {
      id: "web-session",
      name: "Web Session",
      driver: "mysql",
      host: "",
      port: 0,
      username: "",
      password: "",
      database: "",
      ssl_mode: "",
      file_path: "",
      last_used: new Date().toISOString(),
    },
    error: null,
  });

  useDatabaseStore.getState().fetchDatabases();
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

export default App;
