import { useEffect } from "react";
import { useTheme } from "@phpanel/ui/theme";
import i18n from "./i18n";
import { AppShell } from "./components/layout/AppShell";
import { useConnectionStore } from "./stores/connection.store";
import { useFileStore } from "./stores/file.store";
import { useNavigationStore } from "./stores/navigation.store";
import { useUiStore } from "./stores/ui.store";
import { getFileAPI, initWebSession } from "./lib/client";
import { setWebSessionInfo, redirectToPanel } from "./lib/web-session";
import { setSessionAccount } from "./lib/csrf";
import { isDesktop } from "./lib/runtime";
import { apiPath } from "./lib/api-path";

let _bootstrapping = false;

function App() {
  const { setMode } = useTheme();

  useEffect(() => {
    if (isDesktop || _bootstrapping) return;

    // Form-POST launch sets a session cookie and 303-redirects
    // to the app root, so the SPA's first job is to ask the server
    // whether a cookie-backed session is already live. The
    // cookie is httpOnly so we can't read it from JS — we
    // call /api/session/me instead, which validates it server-side
    // and restores the readable CSRF cookie.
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
  const fileAPI = getFileAPI();

  useConnectionStore.setState({
    connected: true,
    activeConnection: {
      id: "web-session",
      name: "Web Session",
      protocol: "local",
      host: "",
      port: 0,
      username: "",
      password: "",
      root_path: "/",
      use_tls: false,
      last_used: new Date().toISOString(),
    },
    capabilities: { directory_usage: false },
    error: null,
  });

  void fileAPI.getCapabilities().then(
    (capabilities) => {
      if (useConnectionStore.getState().activeConnection?.id === "web-session") {
        useConnectionStore.setState({ capabilities });
      }
    },
    () => {
      // Capability discovery fails closed; directory listing reports its own
      // errors and remains usable when this optional action is unavailable.
      useConnectionStore.setState({ capabilities: { directory_usage: false } });
    },
  );

  // Navigate to root and fetch the initial directory listing
  const showHidden = useUiStore.getState().showHidden;
  useNavigationStore.getState().navigateTo("/");
  useFileStore.getState().fetchDirectory("/", showHidden);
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
