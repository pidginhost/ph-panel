// Free-text search input.
//
// Local state holds the typed string so every keystroke does not push
// a re-render of the rest of the SPA. A 250 ms debounce shifts the
// value into the useSearch store; blur also commits the draft before
// another control snapshots the current search.

import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { useSearch } from "./useSearch";

const DEBOUNCE_MS = 250;

export function SearchBar() {
  const { t } = useTranslation();
  const storeText = useSearch((s) => s.text);
  const setText = useSearch((s) => s.setText);
  const [draft, setDraft] = useState(storeText);

  const commitDraft = () => {
    if (draft !== storeText) setText(draft);
  };

  // Keep the input in sync when the store changes from elsewhere
  // (saved-search hydrate, clear, etc.).
  useEffect(() => {
    setDraft(storeText);
  }, [storeText]);

  useEffect(() => {
    if (draft === storeText) return;
    const t = setTimeout(() => setText(draft), DEBOUNCE_MS);
    return () => clearTimeout(t);
  }, [draft, storeText, setText]);

  return (
    <div className="border-b border-border p-3">
      <input
        id="search-input"
        type="search"
        aria-label={t("search.searchMail")}
        value={draft}
        onChange={(e) => setDraft(e.target.value)}
        onBlur={commitDraft}
        placeholder={t("search.placeholder")}
        className="w-full rounded border border-input bg-background px-3 py-2 text-sm text-foreground focus:border-ring focus:outline-none"
      />
    </div>
  );
}
