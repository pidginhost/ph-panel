import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent } from "@phpanel/ui/components/card";
import { ErrorBanner } from "../ui/error-banner";
import type {
  CpanelMigration,
  CpanelMigrationPlan,
  CpanelMigrationsApi,
  CpanelProbeRequest,
} from "../../lib/api/cpanel-migrations";
import { SourceStep } from "./SourceStep";
import { TargetStep, type CpanelTarget, type TargetOption } from "./TargetStep";
import { ReviewStep } from "./ReviewStep";
import { RunStep } from "./RunStep";
import { ResultStep } from "./ResultStep";
import { UploadSource } from "./UploadSource";
import { isTerminal } from "./phases";

export interface CpanelMigrationTargets {
  nodes: TargetOption[];
  plans: TargetOption[];
  /** owners is supplied by the owner panel only; see TargetStep. */
  owners?: TargetOption[];
  /** planRequired is set by the reseller panel only; see TargetStep. */
  planRequired?: boolean;
}

export interface CpanelMigrationWizardProps {
  api: CpanelMigrationsApi;
  targets: CpanelMigrationTargets;
  /** job resumes an import already under way. Absent starts a new one. */
  job?: CpanelMigration;
  onJobChanged?: (job: CpanelMigration) => void;
  onClose?: () => void;
  pollMs?: number;
}

/**
 * CpanelMigrationWizard drives one import from source to result.
 *
 * Which step it shows is derived from the job row rather than kept in local
 * state, so a reload in the middle of an hours-long migration lands the
 * operator where the job actually is instead of at the beginning.
 */
export function CpanelMigrationWizard({
  api,
  targets,
  job: initialJob,
  onJobChanged,
  onClose,
  pollMs,
}: CpanelMigrationWizardProps) {
  const { t } = useTranslation();
  const [job, setJob] = useState<CpanelMigration | null>(initialJob ?? null);
  const [kind, setKind] = useState<"remote" | "upload" | null>(null);
  const [source, setSource] = useState<CpanelProbeRequest | null>(null);
  const [creating, setCreating] = useState(false);
  const [createError, setCreateError] = useState("");
  const [plan, setPlan] = useState<CpanelMigrationPlan | null>(null);
  const [planError, setPlanError] = useState("");
  const [planAttempt, setPlanAttempt] = useState(0);
  const [applying, setApplying] = useState(false);
  // The review and run steps stay on screen after a failed apply or cancel,
  // so the failure is shown next to them.
  const [actionError, setActionError] = useState("");
  const [confirmingCancel, setConfirmingCancel] = useState(false);
  const [canceling, setCanceling] = useState(false);

  const track = useCallback(
    (next: CpanelMigration) => {
      setJob(next);
      onJobChanged?.(next);
    },
    [onJobChanged],
  );

  const awaitingReview = job !== null && !isTerminal(job.status) && job.phase === "awaiting_review";

  // The plan is fetched only once the job is actually waiting on it. Asking
  // earlier answers 404: parsing has not written it yet.
  useEffect(() => {
    if (!awaitingReview || !job || plan) return;
    let cancelled = false;
    api
      .plan(job.id)
      .then((p) => {
        if (!cancelled) setPlan(p);
      })
      .catch((err: unknown) => {
        if (!cancelled) setPlanError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [api, awaitingReview, job, plan, planAttempt]);

  // A refused apply or cancel often means the job moved on in another tab.
  // Nothing polls during a review, so the row is read again to show where it is.
  async function resync(id: string) {
    try {
      track(await api.get(id));
    } catch {
      // The action's own failure is already on screen and says more.
    }
  }

  async function create(target: CpanelTarget) {
    if (creating || (kind === "remote" && !source)) return;
    setCreating(true);
    setCreateError("");
    try {
      track(
        await api.create(
          kind === "upload"
            ? { source_kind: "upload", ...target }
            : { source_kind: "remote", ...(source as CpanelProbeRequest), ...target },
        ),
      );
      setSource(null);
    } catch (err) {
      setCreateError(err instanceof Error ? err.message : String(err));
    } finally {
      setCreating(false);
    }
  }

  async function confirmApply() {
    if (!job) return;
    setApplying(true);
    setActionError("");
    try {
      await api.apply(job.id);
      track(await api.get(job.id));
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err));
      await resync(job.id);
    } finally {
      setApplying(false);
    }
  }

  async function cancel() {
    if (!job || canceling) return;
    setCanceling(true);
    setActionError("");
    try {
      await api.cancel(job.id);
      track(await api.get(job.id));
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err));
      await resync(job.id);
    } finally {
      setCanceling(false);
      setConfirmingCancel(false);
    }
  }

  const actionAlert = actionError ? (
    <p role="alert" className="text-sm text-destructive">
      {actionError}
    </p>
  ) : null;

  // A canceled job is never picked up again, so the click is confirmed first.
  const cancelDialog = job ? (
    <AlertDialog
      open={confirmingCancel}
      onOpenChange={(open) => {
        if (!canceling) setConfirmingCancel(open);
      }}
    >
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{t("cpanelMigrations.cancelTitle")}</AlertDialogTitle>
          <AlertDialogDescription>
            {t("cpanelMigrations.cancelDescription", {
              source:
                job.source_kind === "upload"
                  ? t("cpanelMigrations.cancelSourceUpload")
                  : `${job.source_username ?? ""}@${job.source_host ?? ""}`,
            })}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel disabled={canceling}>{t("cpanelMigrations.cancelKeep")}</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            disabled={canceling}
            onClick={(event) => {
              // The dialog stays open until the panel answers.
              event.preventDefault();
              void cancel();
            }}
          >
            {canceling ? t("cpanelMigrations.canceling") : t("cpanelMigrations.cancelConfirm")}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  ) : null;

  if (!job) {
    return (
      <div className="space-y-4">
        {kind === null ? <SourceKindStep onChoose={setKind} /> : null}
        {kind === "remote" ? (
          // Hidden, not unmounted, behind the destination: Back must return to
          // the tested source, and cPanel shows an API token only once.
          <div hidden={source !== null}>
            <SourceStep
              api={api}
              onProbed={(_probe, probed) => setSource(probed)}
              onBack={() => setKind(null)}
            />
          </div>
        ) : null}
        {kind === "upload" || source ? (
          <TargetStep
            nodes={targets.nodes}
            plans={targets.plans}
            owners={targets.owners}
            planRequired={targets.planRequired}
            busy={creating}
            onSelected={create}
            onBack={() => {
              setCreateError("");
              if (kind === "upload") setKind(null);
              else setSource(null);
            }}
          />
        ) : null}
        {creating ? (
          <p role="status" className="text-sm text-muted-foreground">
            {t("cpanelMigrations.creatingJob")}
          </p>
        ) : null}
        {createError ? (
          <p role="alert" className="text-sm text-destructive">
            {createError}
          </p>
        ) : null}
        {onClose ? (
          <Button variant="ghost" onClick={onClose}>
            {t("cpanelMigrations.backToList")}
          </Button>
        ) : null}
      </div>
    );
  }

  if (isTerminal(job.status)) {
    return <ResultStep job={job} api={api} onClose={onClose} />;
  }

  if (awaitingReview) {
    return (
      <div className="space-y-4">
        {plan ? (
          <ReviewStep
            plan={plan}
            onApply={confirmApply}
            onCancel={() => setConfirmingCancel(true)}
            applying={applying}
          />
        ) : planError ? (
          <ErrorBanner
            message={planError}
            onRetry={() => {
              setPlanError("");
              setPlanAttempt((n) => n + 1);
            }}
          />
        ) : (
          <Card>
            <CardContent className="py-6 text-sm text-muted-foreground">
              {t("cpanelMigrations.loadingPlan")}
            </CardContent>
          </Card>
        )}
        {actionAlert}
        {cancelDialog}
        {onClose ? (
          <Button variant="ghost" onClick={onClose}>
            {t("cpanelMigrations.backToList")}
          </Button>
        ) : null}
      </div>
    );
  }

  // An upload job waits in staging for the operator's archive: it never calls
  // StageArchive, so this form is the only place its slot can come from.
  const needsArchive =
    job.source_kind === "upload" && job.node_id && !isTerminal(job.status) && job.phase === "staging";

  return (
    <div className="space-y-4">
      {needsArchive ? (
        <UploadSource jobId={job.id} api={api} />
      ) : null}
      <RunStep
        api={api}
        job={job}
        pollMs={pollMs}
        onTerminal={track}
        onReview={track}
        onProgress={track}
        onCancel={() => setConfirmingCancel(true)}
      />
      {actionAlert}
      {cancelDialog}
      {onClose ? (
        <Button variant="ghost" onClick={onClose}>
          {t("cpanelMigrations.backToList")}
        </Button>
      ) : null}
    </div>
  );
}

/** SourceKindStep asks where the archive comes from. The two answers lead to
 *  genuinely different flows: a remote source is probed and pulled by the
 *  destination node, while an uploaded one is streamed through the panel. */
function SourceKindStep({ onChoose }: { onChoose: (kind: "remote" | "upload") => void }) {
  const { t } = useTranslation();
  return (
    <Card>
      <CardContent className="space-y-4 py-6">
        <h2 className="text-lg font-medium">{t("cpanelMigrations.whereIsAccount")}</h2>
        <div className="flex flex-col gap-3 sm:flex-row">
          <Button onClick={() => onChoose("remote")}>{t("cpanelMigrations.connectHost")}</Button>
          <Button variant="outline" onClick={() => onChoose("upload")}>
            {t("cpanelMigrations.uploadArchiveChoice")}
          </Button>
        </div>
        <p className="text-sm text-muted-foreground">
          {t("cpanelMigrations.sourceKindHelp")}
        </p>
      </CardContent>
    </Card>
  );
}
