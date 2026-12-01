// Language settings panel. Switches the live i18next language and
// persists the choice (see src/i18n). English and Romanian ship today;
// adding a language is a resource-bundle entry plus a SUPPORTED_LANGUAGES
// addition.

import { useTranslation } from "react-i18next";
import {
  SUPPORTED_LANGUAGES,
  setLanguage,
  type SupportedLanguage,
} from "@/i18n";

export function LanguageSwitcher() {
  const { t, i18n } = useTranslation();
  const labels: Record<SupportedLanguage, string> = {
    en: t("common.languageEnglish"),
    ro: t("common.languageRomanian"),
  };
  const current = (i18n.resolvedLanguage ?? i18n.language ?? "en").slice(0, 2);
  const value = SUPPORTED_LANGUAGES.includes(current as SupportedLanguage)
    ? (current as SupportedLanguage)
    : "en";

  return (
    <section className="max-w-md space-y-3">
      <h2 className="text-lg font-semibold tracking-tight">
        {t("settings.language")}
      </h2>
      <p className="text-sm text-muted-foreground">
        {t("settings.languageHelp")}
      </p>
      <select
        aria-label={t("settings.language")}
        value={value}
        onChange={(e) => setLanguage(e.target.value as SupportedLanguage)}
        className="w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/40"
      >
        {SUPPORTED_LANGUAGES.map((lng) => (
          <option key={lng} value={lng}>
            {labels[lng]}
          </option>
        ))}
      </select>
    </section>
  );
}
