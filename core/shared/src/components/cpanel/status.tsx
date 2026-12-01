import { useTranslation } from "react-i18next";
import type { CpanelMigrationStatus } from "../../lib/api/cpanel-migrations";
import { StatusBadge as SharedStatusBadge } from "../ui/status-badge";

const LABELS: Record<CpanelMigrationStatus, string> = {
  pending: "cpanelMigrations.status.pending",
  running: "cpanelMigrations.status.running",
  success: "cpanelMigrations.status.success",
  failed: "cpanelMigrations.status.failed",
  canceled: "cpanelMigrations.status.canceled",
};

/** StatusBadge names a job's state the same way in the list and in the steps. */
export function StatusBadge({ status }: { status: CpanelMigrationStatus }) {
  const { t } = useTranslation();
  const label = LABELS[status];
  // A status this build does not know yet falls back to the shared wording.
  return <SharedStatusBadge status={status} label={label ? t(label) : undefined} />;
}
