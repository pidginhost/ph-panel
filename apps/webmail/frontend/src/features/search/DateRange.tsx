// Date range pickers for the search filter.
//
// Native HTML date inputs avoid pulling in a date-picker dependency.
// The store holds YYYY-MM-DD strings; useSearch.setDateRange owns
// the serialization to RFC3339 UTC midnight when the request fires.

import { useTranslation } from "react-i18next";

import { useSearch } from "./useSearch";

export function DateRange() {
  const { t } = useTranslation();
  const after = useSearch((s) => s.after);
  const before = useSearch((s) => s.before);
  const setDateRange = useSearch((s) => s.setDateRange);

  return (
    <div className="flex flex-wrap gap-3 border-b border-border p-3 text-sm">
      <label className="flex items-center gap-2">
        <span className="text-muted-foreground">{t("search.after")}</span>
        <input
          type="date"
          aria-label={t("search.afterDate")}
          value={after}
          onChange={(e) => setDateRange(e.target.value, before)}
          className="rounded border border-input bg-background px-2 py-1 text-foreground"
        />
      </label>
      <label className="flex items-center gap-2">
        <span className="text-muted-foreground">{t("search.before")}</span>
        <input
          type="date"
          aria-label={t("search.beforeDate")}
          value={before}
          onChange={(e) => setDateRange(after, e.target.value)}
          className="rounded border border-input bg-background px-2 py-1 text-foreground"
        />
      </label>
      {(after || before) && (
        <button
          type="button"
          onClick={() => setDateRange("", "")}
          className="text-xs text-muted-foreground underline focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
        >
          {t("search.clearDates")}
        </button>
      )}
    </div>
  );
}
