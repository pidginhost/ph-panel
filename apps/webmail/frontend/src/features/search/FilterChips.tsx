// Filter chip controls.
//
// Each chip is a small text input bound to one slot in the useSearch
// store. has_attachment is rendered as a three-state toggle: off /
// "with attachment" / "without". Empty string clears the chip.

import { useTranslation } from "react-i18next";

import { useSearch } from "./useSearch";

// Placeholders are illustrative addresses, not translatable copy; the
// label for each chip is the i18n key `search.<key>`.
const TEXT_CHIPS: Array<{
  key: "from" | "to" | "cc" | "bcc";
  placeholder: string;
}> = [
  { key: "from", placeholder: "alice@example.com" },
  { key: "to", placeholder: "ops@example.com" },
  { key: "cc", placeholder: "audit@example.com" },
  { key: "bcc", placeholder: "archive@example.com" },
];

export function FilterChips() {
  const { t } = useTranslation();
  const from = useSearch((s) => s.from);
  const to = useSearch((s) => s.to);
  const cc = useSearch((s) => s.cc);
  const bcc = useSearch((s) => s.bcc);
  const hasAttachment = useSearch((s) => s.hasAttachment);
  const setChip = useSearch((s) => s.setChip);
  const setHasAttachment = useSearch((s) => s.setHasAttachment);

  const values: Record<"from" | "to" | "cc" | "bcc", string> = {
    from,
    to,
    cc,
    bcc,
  };

  return (
    <div className="flex flex-wrap gap-3 border-b border-border p-3">
      {TEXT_CHIPS.map(({ key, placeholder }) => (
        <label key={key} className="flex items-center gap-2 text-sm">
          <span className="text-muted-foreground">{t(`search.${key}`)}</span>
          <input
            type="text"
            aria-label={t(`search.${key}`)}
            value={values[key]}
            placeholder={placeholder}
            onChange={(e) => setChip(key, e.target.value)}
            className="w-44 rounded border border-input bg-background px-2 py-1 text-foreground focus:border-ring focus:outline-none"
          />
        </label>
      ))}
      <label className="flex items-center gap-2 text-sm">
        <span className="text-muted-foreground">{t("search.attachment")}</span>
        <select
          aria-label={t("search.attachment")}
          value={
            hasAttachment === undefined
              ? "any"
              : hasAttachment
              ? "yes"
              : "no"
          }
          onChange={(e) => {
            const v = e.target.value;
            if (v === "yes") setHasAttachment(true);
            else if (v === "no") setHasAttachment(false);
            else setHasAttachment(undefined);
          }}
          className="rounded border border-input bg-background px-2 py-1 text-foreground"
        >
          <option value="any">{t("search.attachmentAny")}</option>
          <option value="yes">{t("search.attachmentWith")}</option>
          <option value="no">{t("search.attachmentWithout")}</option>
        </select>
      </label>
    </div>
  );
}
