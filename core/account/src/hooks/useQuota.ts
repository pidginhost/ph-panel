import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { usage as usageApi } from "../lib/api/account";
import type { QuotaSummary } from "../lib/api/account";

export type QuotaResourceKey = keyof QuotaSummary;

export interface UseQuotaResult {
  /** Full quota_summary from /api/account/usage, or null before the first load / on error. */
  quotaSummary: QuotaSummary | null;
  loading: boolean;
  /** Text to show beside the limit hint when the limits could not be read; null otherwise. */
  error: string | null;
  /** True once used >= limit for a non-unlimited resource. */
  atLimit: (resource: QuotaResourceKey) => boolean;
  /** "N of M used" (or "" while the quota hasn't loaded yet / is unlimited). */
  remainingLabel: (resource: QuotaResourceKey) => string;
  /** Re-fetch the quota summary — call after a create/delete that changes usage. */
  refresh: () => void;
}

// useQuota centralizes the create-time quota checks shared by the
// domains, subdomains, email and databases pages: it fetches
// /api/account/usage once, then exposes atLimit()/remainingLabel() so
// each page can disable its "create" button and show a "N of M used"
// note without re-implementing the fetch + limit math. This is a UX
// affordance only — the server remains the source of truth and still
// rejects over-limit creates with a 403, which pages continue to
// handle via their existing catch blocks.
export function useQuota(): UseQuotaResult {
  const { t } = useTranslation();
  const [quotaSummary, setQuotaSummary] = useState<QuotaSummary | null>(null);
  const [loading, setLoading] = useState(true);
  const [failed, setFailed] = useState(false);

  const refresh = useCallback(() => {
    setLoading(true);
    usageApi
      .get()
      .then((r) => {
        setQuotaSummary(r.data?.quota_summary || null);
        setFailed(false);
      })
      .catch(() => {
        setQuotaSummary(null);
        setFailed(true);
      })
      .finally(() => setLoading(false));
  }, []);

  useEffect(() => {
    refresh();
  }, [refresh]);

  const atLimit = useCallback(
    (resource: QuotaResourceKey) => {
      const q = quotaSummary?.[resource];
      if (!q || q.unlimited) return false;
      return q.used >= q.limit;
    },
    [quotaSummary],
  );

  const remainingLabel = useCallback(
    (resource: QuotaResourceKey) => {
      const q = quotaSummary?.[resource];
      if (!q) return "";
      return t("quota.limitReached", { used: q.used, limit: q.limit });
    },
    [quotaSummary, t],
  );

  return { quotaSummary, loading, error: failed ? t("quota.loadFailed") : null, atLimit, remainingLabel, refresh };
}
