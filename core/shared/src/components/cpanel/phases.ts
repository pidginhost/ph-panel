import type { TFunction } from "i18next";
import i18n from "../../i18n";
import type { CpanelMigration, CpanelMigrationPhase } from "../../lib/api/cpanel-migrations";

/** The phase order the panel walks, matching models.CpanelMigrationPhase*. */
export const CPANEL_PHASE_ORDER: CpanelMigrationPhase[] = [
  "validating",
  "preparing_source",
  "staging",
  "parsing",
  "awaiting_review",
  "applying",
  "transferring",
  "completed",
];

export function cpanelPhaseLabel(
  job: Pick<CpanelMigration, "phase" | "source_kind" | "node_id">,
  t: TFunction,
): string {
  // An upload job sits in staging until the operator sends the archive, so
  // nothing is being fetched. The server is picked first, in the same phase.
  if (job.source_kind === "upload" && job.phase === "staging") {
    return t(job.node_id ? "cpanelMigrations.phase.awaitingUpload" : "cpanelMigrations.phase.choosingServer");
  }
  // The labels (cpanelMigrations.phase.*) are written for an operator rather
  // than named after the code: "staging" means nothing to someone watching
  // their site move. A phase this build does not know is shown as sent.
  const key = `cpanelMigrations.phase.${job.phase}`;
  return i18n.exists(key) ? t(key) : job.phase.replace(/_/g, " ");
}

/**
 * cpanelProgress renders a phase as a percentage.
 *
 * A finished job is 100 whatever phase it stopped in, and a failed one keeps
 * the position it reached rather than snapping to either end: an operator
 * reading a failure needs to know how far it got.
 */
export function cpanelProgress(job: Pick<CpanelMigration, "status" | "phase">): number {
  if (job.status === "success") return 100;
  const index = Math.max(0, CPANEL_PHASE_ORDER.indexOf(job.phase));
  const span = Math.max(1, CPANEL_PHASE_ORDER.length - 1);
  if (job.status === "failed" || job.status === "canceled") {
    return Math.max(8, Math.round((index / span) * 100));
  }
  return Math.max(5, Math.round(((index + 0.35) / CPANEL_PHASE_ORDER.length) * 100));
}

export function isTerminal(status: CpanelMigration["status"]): boolean {
  return status === "success" || status === "failed" || status === "canceled";
}
