// i18next bootstrap for the webmail SPA. Resources are bundled inline
// (no async backend), so init() is synchronous and useTranslation works
// the moment this module is imported. main.tsx and the test setup both
// import it so every render tree, including isolated component tests,
// has the instance.

import i18n from "i18next";
import { initReactI18next } from "react-i18next";
import { resources } from "./resources";

export const SUPPORTED_LANGUAGES = ["en", "ro"] as const;
export type SupportedLanguage = (typeof SUPPORTED_LANGUAGES)[number];

const STORAGE_KEY = "wm.lang";

function isSupported(value: string | null): value is SupportedLanguage {
  return value === "en" || value === "ro";
}

function browserLocalStorage(): Storage | null {
  if (typeof window === "undefined") return null;
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

function initialLanguage(): SupportedLanguage {
  try {
    const stored = browserLocalStorage()?.getItem(STORAGE_KEY) ?? null;
    if (isSupported(stored)) return stored;
  } catch {
    // localStorage can throw in private-mode or sandboxed contexts.
  }
  const nav =
    typeof navigator !== "undefined" && navigator.language
      ? navigator.language
      : "en";
  return nav.toLowerCase().startsWith("ro") ? "ro" : "en";
}

if (!i18n.isInitialized) {
  void i18n.use(initReactI18next).init({
    resources,
    lng: initialLanguage(),
    fallbackLng: "en",
    supportedLngs: SUPPORTED_LANGUAGES,
    interpolation: { escapeValue: false },
  });
}

// setLanguage persists the choice and switches the live instance.
export function setLanguage(lang: SupportedLanguage): void {
  try {
    browserLocalStorage()?.setItem(STORAGE_KEY, lang);
  } catch {
    // Persistence is best-effort; the switch still applies for the session.
  }
  void i18n.changeLanguage(lang);
}

export { STORAGE_KEY };
export default i18n;
