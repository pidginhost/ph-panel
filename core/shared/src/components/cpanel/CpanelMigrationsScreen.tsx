import { useCallback, useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import { ArrowRightLeft, Plus, RefreshCw } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent } from "@phpanel/ui/components/card";
import { Progress } from "@phpanel/ui/components/progress";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@phpanel/ui/components/table";
import { EmptyState } from "../ui/empty-state";
import { PageLoader } from "../ui/page-loader";
import { ErrorBanner } from "../ui/error-banner";
import type { CpanelMigration, CpanelMigrationsApi } from "../../lib/api/cpanel-migrations";
import {
  CpanelMigrationWizard,
  type CpanelMigrationTargets,
} from "./CpanelMigrationWizard";
import { formatDateTime } from "../../lib/format";
import { cpanelPhaseLabel, cpanelProgress, isTerminal } from "./phases";
import { StatusBadge } from "./status";

/** The runner advances a job once per tick, so a faster poll learns nothing. */
const DEFAULT_POLL_MS = 5000;

/** sourceLabel names a job in the list and for its progress bar. */
function sourceLabel(row: CpanelMigration, t: TFunction): string {
  return row.source_kind === "upload"
    ? t("cpanelMigrations.uploadedArchive")
    : `${row.source_username ?? ""}@${row.source_host ?? ""}`;
}

export interface CpanelMigrationsScreenProps {
  api: CpanelMigrationsApi;
  loadTargets: (signal: AbortSignal) => Promise<CpanelMigrationTargets>;
  pollMs?: number;
}

/**
 * CpanelMigrationsScreen is the whole page: the list of imports and the wizard
 * that runs one. It lives in the shared package because the owner and reseller
 * panels differ only in which API base they hand it and whether they can name
 * an owner, and a second copy would be free to enforce less than the first.
 */
export function CpanelMigrationsScreen({ api, loadTargets, pollMs }: CpanelMigrationsScreenProps) {
  const { t } = useTranslation();
  const [rows, setRows] = useState<CpanelMigration[]>([]);
  const [targets, setTargets] = useState<CpanelMigrationTargets>({ nodes: [], plans: [] });
  const [targetsLoading, setTargetsLoading] = useState(true);
  const [targetsError, setTargetsError] = useState("");
  const [targetsAttempt, setTargetsAttempt] = useState(0);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState("");
  // The open job is named in the address (?job=<id>), so a reload or a shared
  // link returns to it and the browser's Back button closes it.
  const [searchParams, setSearchParams] = useSearchParams();
  const jobId = searchParams.get("job") || null;
  const [creating, setCreating] = useState(false);
  const [openJob, setOpenJob] = useState<CpanelMigration | null>(null);
  const [openError, setOpenError] = useState("");
  const [openAttempt, setOpenAttempt] = useState(0);
  const listVisible = !creating && jobId === null;
  const jobPending = jobId !== null && openJob?.id !== jobId;

  // Only the newest request may write: a slow poll must not undo a later answer.
  const latestRefresh = useRef(0);
  const refresh = useCallback(
    async (showSpinner = false) => {
      const request = ++latestRefresh.current;
      if (showSpinner) setRefreshing(true);
      try {
        const list = await api.list();
        if (request !== latestRefresh.current) return;
        setRows(list);
        setError("");
      } catch (err) {
        if (request === latestRefresh.current) setError(err instanceof Error ? err.message : String(err));
      } finally {
        if (request === latestRefresh.current) {
          setRefreshing(false);
          setLoading(false);
        }
      }
    },
    [api],
  );

  // Also runs on the way back from a job, whichever way the operator left it.
  useEffect(() => {
    if (listVisible) void refresh();
  }, [listVisible, refresh]);

  // The address changes a moment after the state that asked for it, so what
  // depends on it is settled here: an opened job ends the new-migration flow
  // without remounting the wizard, and a closed one is read again next time.
  useEffect(() => {
    if (jobId) setCreating(false);
    else setOpenJob(null);
  }, [jobId]);

  useEffect(() => {
    if (!jobId || !jobPending) return;
    let cancelled = false;
    setOpenError("");
    api
      .get(jobId)
      .then((job) => {
        if (!cancelled) setOpenJob(job);
      })
      .catch((err: unknown) => {
        if (!cancelled) setOpenError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [api, jobId, jobPending, openAttempt]);

  function showJob(job: CpanelMigration) {
    // The wizard reports every poll. Only a job not yet shown is a new entry
    // in the history, or Back would step through one entry per poll. A job
    // just created is held here a moment before the address names it.
    const shown = job.id === jobId || (creating && job.id === openJob?.id);
    setOpenJob(job);
    if (shown) return;
    setSearchParams((current) => {
      const next = new URLSearchParams(current);
      next.set("job", job.id);
      return next;
    });
  }

  function closeJob() {
    setCreating(false);
    if (jobId === null) return;
    setSearchParams((current) => {
      const next = new URLSearchParams(current);
      next.delete("job");
      return next;
    });
  }

  // The table shows status, phase and progress, so it is kept current while
  // any listed job can still move. Finished jobs never change again.
  const watching = listVisible && rows.some((row) => !isTerminal(row.status));
  useEffect(() => {
    if (!watching) return;
    const timer = window.setInterval(() => void refresh(), pollMs ?? DEFAULT_POLL_MS);
    return () => window.clearInterval(timer);
  }, [watching, refresh, pollMs]);

  useEffect(() => {
    const controller = new AbortController();
    setTargetsLoading(true);
    setTargetsError("");
    loadTargets(controller.signal)
      .then((loaded) => {
        if (!controller.signal.aborted) setTargets(loaded);
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) setTargetsError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (!controller.signal.aborted) setTargetsLoading(false);
      });
    return () => {
      controller.abort();
    };
  }, [loadTargets, targetsAttempt]);

  if (!listVisible) {
    return (
      <div className="space-y-4">
        <h1 className="text-2xl font-semibold">{t("cpanelMigrations.titleOne")}</h1>
        {!jobPending ? (
          <CpanelMigrationWizard
            api={api}
            targets={targets}
            job={openJob ?? undefined}
            pollMs={pollMs}
            onJobChanged={showJob}
            onClose={closeJob}
          />
        ) : openError ? (
          <>
            <ErrorBanner message={openError} onRetry={() => setOpenAttempt((n) => n + 1)} />
            <Button variant="ghost" onClick={closeJob}>
              {t("cpanelMigrations.backToList")}
            </Button>
          </>
        ) : (
          <PageLoader />
        )}
      </div>
    );
  }

  if (loading) return <PageLoader />;

  const newMigration = (
    <Button
      onClick={() => {
        // A late answer for a job closed a moment ago must not open in the new wizard.
        setOpenJob(null);
        setCreating(true);
      }}
      disabled={targetsLoading || !!targetsError}
    >
      <Plus className="mr-2 h-4 w-4" />
      {t("cpanelMigrations.new")}
    </Button>
  );
  // The empty state carries the button itself, so the header does not repeat it.
  const empty = rows.length === 0 && !error;

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold">{t("cpanelMigrations.title")}</h1>
        <div className="flex gap-2">
          <Button variant="outline" onClick={() => refresh(true)} disabled={refreshing}>
            <RefreshCw className="mr-2 h-4 w-4" />
            {t("cpanelMigrations.refresh")}
          </Button>
          {empty ? null : newMigration}
        </div>
      </div>

      {targetsError ? (
        <ErrorBanner message={targetsError} onRetry={() => setTargetsAttempt((n) => n + 1)} />
      ) : null}

      {error ? <ErrorBanner message={error} onRetry={() => refresh(true)} /> : null}

      {empty ? (
        <EmptyState
          icon={ArrowRightLeft}
          title={t("cpanelMigrations.emptyTitle")}
          description={t("cpanelMigrations.emptyDescription")}
          action={newMigration}
        />
      ) : rows.length === 0 ? null : (
        <Card>
          <CardContent className="p-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("cpanelMigrations.colSource")}</TableHead>
                  <TableHead>{t("common.status")}</TableHead>
                  <TableHead>{t("cpanelMigrations.colPhase")}</TableHead>
                  <TableHead>{t("cpanelMigrations.colStarted")}</TableHead>
                  <TableHead />
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell>{sourceLabel(row, t)}</TableCell>
                    <TableCell>
                      <StatusBadge status={row.status} />
                    </TableCell>
                    <TableCell className="w-64">
                      <div className="space-y-1">
                        <Progress
                          value={cpanelProgress(row)}
                          aria-label={t("cpanelMigrations.progressOf", { source: sourceLabel(row, t) })}
                        />
                        <span className="text-xs text-muted-foreground">
                          {cpanelPhaseLabel(row, t)}
                        </span>
                      </div>
                    </TableCell>
                    <TableCell>
                      {row.started_at ? formatDateTime(row.started_at) : t("cpanelMigrations.notStarted")}
                    </TableCell>
                    <TableCell>
                      <Button variant="ghost" onClick={() => showJob(row)}>
                        {isTerminal(row.status) ? t("cpanelMigrations.viewResult") : t("cpanelMigrations.open")}
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      )}
    </div>
  );
}
