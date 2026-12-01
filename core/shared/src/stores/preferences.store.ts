import { create } from "zustand";
import { toast } from "sonner";
import { getStoredThemeMode, setThemeMode, type ThemeMode } from "@phpanel/ui/theme";
import { preferences as prefsApi } from "../lib/api/preferences";
import { useAuthStore } from "./auth.store";
import i18n from "../i18n";

type UiMode = "simple" | "advanced";

// The server keeps each user's preferences. Each choice is also kept in this
// browser, for the login page and for when the server cannot be read.
const languageKey = "phpanel-language";
const languages = ["en", "ro"];
const themes: string[] = ["light", "dark", "system"];

// The interface mode is a per-user choice, so the next user of this browser must not inherit it.
function uiModeKey(): string {
  const userID = useAuthStore.getState().user?.id;
  return userID ? `phpanel-ui-mode:${userID}` : "phpanel-ui-mode";
}

// Storage access throws when the browser blocks site data.
function readLocal(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

function writeLocal(key: string, value: string) {
  try {
    localStorage.setItem(key, value);
  } catch {
    // The choice still applies, it is only not remembered.
  }
}

// reset() starts a new session. An answer that belongs to an earlier one is dropped.
let session = 0;
let loading: Promise<void> | null = null;

interface PreferencesState {
  uiMode: UiMode;
  theme: ThemeMode;
  language: string;
  loaded: boolean;

  load: () => Promise<void>;
  setUiMode: (mode: UiMode) => void;
  setTheme: (theme: ThemeMode) => void;
  setLanguage: (lang: string) => void;
  reset: () => void;
}

function getDefaultUiMode(): UiMode {
  const user = useAuthStore.getState().user;
  return user?.role === "account" ? "simple" : "advanced";
}

// Screen readers pick their pronunciation from <html lang>.
function syncHtmlLang(lang: string) {
  document.documentElement.lang = lang;
}
i18n.on("languageChanged", (lang) => {
  syncHtmlLang(lang);
  writeLocal(languageKey, lang);
});
const savedLanguage = readLocal(languageKey);
if (savedLanguage && languages.includes(savedLanguage) && savedLanguage !== i18n.language) {
  void i18n.changeLanguage(savedLanguage);
}
if (i18n.language) syncHtmlLang(i18n.language);

function persistToBackend(key: string, value: string) {
  prefsApi.set("phpanel", { [key]: JSON.stringify(value) }).catch(() => {
    toast.error(i18n.t("errors.preferences_save_failed"));
  });
}

export const usePreferencesStore = create<PreferencesState>((set) => ({
  uiMode: "advanced",
  // The theme on screen comes from this browser's memory until preferences load.
  theme: getStoredThemeMode() ?? "system",
  language: "en",
  loaded: false,

  load: () => {
    // Sign-in and the first page both ask: one request answers them all.
    if (loading) return loading;
    const startedIn = session;
    const request = (async () => {
      try {
        const resp = await prefsApi.get("phpanel");
        if (session !== startedIn) return;
        const data = (resp.data || {}) as Record<string, unknown>;

        const uiMode = parseJson(data.ui_mode, getDefaultUiMode()) as UiMode;
        const savedTheme = parseJson(data.theme, "system");
        const theme = (themes.includes(savedTheme) ? savedTheme : "system") as ThemeMode;
        // The Settings picker only offers the languages the panel ships.
        const saved = parseJson(data.language, i18n.language);
        const language = languages.includes(saved) ? saved : "en";

        setThemeMode(theme);
        if (i18n.language !== language) i18n.changeLanguage(language);

        set({ uiMode, theme, language, loaded: true });
      } catch {
        if (session !== startedIn) return;
        // Nothing readable on the server, so use what this browser remembers.
        const savedMode = readLocal(uiModeKey());
        const uiMode = savedMode === "simple" || savedMode === "advanced" ? savedMode : getDefaultUiMode();
        set({ uiMode, theme: getStoredThemeMode() ?? "system", language: i18n.language, loaded: true });
      }
    })().finally(() => {
      if (loading === request) loading = null;
    });
    loading = request;
    return request;
  },

  setUiMode: (mode) => {
    set({ uiMode: mode });
    writeLocal(uiModeKey(), mode);
    persistToBackend("ui_mode", mode);
  },

  // The one way to change the theme: ThemeProvider applies and remembers it.
  setTheme: (theme) => {
    set({ theme });
    setThemeMode(theme);
    persistToBackend("theme", theme);
  },

  setLanguage: (lang) => {
    set({ language: lang });
    i18n.changeLanguage(lang);
    persistToBackend("language", lang);
  },

  // Runs when the signed-in user changes. Theme and language stay: they belong to this browser.
  reset: () => {
    session++;
    loading = null;
    set({ uiMode: "advanced", theme: getStoredThemeMode() ?? "system", loaded: false });
  },
}));

function parseJson(value: unknown, fallback: string): string {
  if (typeof value === "string") {
    try {
      return JSON.parse(value);
    } catch {
      return value;
    }
  }
  return fallback;
}
