import i18n from "i18next";
import { initReactI18next } from "react-i18next";
import LanguageDetector from "i18next-browser-languagedetector";
import en from "./en.json";
import ro from "./ro.json";

i18n
  .use(LanguageDetector)
  .use(initReactI18next)
  .init({
    resources: { en: { translation: en }, ro: { translation: ro } },
    fallbackLng: "en",
    supportedLngs: ["en", "ro"],
    interpolation: { escapeValue: false },
    // No detector cache: it is never read back, the preferences store remembers the language.
    detection: { order: ["navigator"], caches: [] },
  });

export default i18n;
