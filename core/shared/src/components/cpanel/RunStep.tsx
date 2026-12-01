import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Progress } from "@phpanel/ui/components/progress";
import type { CpanelMigration } from "../../lib/api/cpanel-migrations";
import { cpanelPhaseLabel, cpanelProgress, isTerminal } from "./phases";
import { StatusBadge } from "./status";

/** Matches the runner's own tick. Polling faster would not learn anything
 *  sooner, because a phase is only ever advanced once per tick. */
const DEFAULT_POLL_MS = 5000;

export interface RunStepProps {
  api: { get(id: string): Promise<CpanelMigration> };
  job: CpanelMigration;
  onTerminal?: (job: CpanelMigration) => void;
  onReview?: (job: CpanelMigration) => void;
  onProgress?: (job: CpanelMigration) => void;
  onCancel?: () => void;
  pollMs?: number;
}

/**
 * RunStep watches one job.
 *
 * It stops polling on a terminal status and while the job waits for a review:
 * awaiting_review is left by the operator confirming, not by a tick, so asking
 * the panel about it repeatedly only answers a question the operator holds.
 */
export function RunStep({ api, job, onTerminal, onReview, onProgress, onCancel, pollMs }: RunStepProps) {
  const { t } = useTranslation();
  const [current, setCurrent] = useState(job);
  const [pollError, setPollError] = useState("");
  // Refs, not deps: the callbacks are re-created by the parent on every render
  // and putting them in the effect's dependency list restarts the interval on
  // each one, which turns a 5s poll into a request per render.
  const onTerminalRef = useRef(onTerminal);
  const onReviewRef = useRef(onReview);
  const onProgressRef = useRef(onProgress);
  onTerminalRef.current = onTerminal;
  onReviewRef.current = onReview;
  onProgressRef.current = onProgress;

  const settled = isTerminal(current.status);
  const awaitingReview = !settled && current.phase === "awaiting_review";

  useEffect(() => {
    if (settled || awaitingReview) return;
    let cancelled = false;

    async function poll() {
      try {
        const next = await api.get(job.id);
        if (cancelled) return;
        setPollError("");
        setCurrent(next);
        if (isTerminal(next.status)) onTerminalRef.current?.(next);
        else if (next.phase === "awaiting_review") onReviewRef.current?.(next);
        else onProgressRef.current?.(next);
      } catch (err) {
        // A blip must not end the watch: the job behind it is still running,
        // and an error screen over a healthy migration is the worse lie.
        if (!cancelled) setPollError(err instanceof Error ? err.message : String(err));
      }
    }

    void poll();
    const timer = setInterval(poll, pollMs ?? DEFAULT_POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [api, job.id, settled, awaitingReview, pollMs]);

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          {t("cpanelMigrations.progressLabel")}
          <StatusBadge status={current.status} />
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <Progress value={cpanelProgress(current)} aria-label={t("cpanelMigrations.progressLabel")} />
        <p role="status" className="text-sm">
          {cpanelPhaseLabel(current, t)}
        </p>

        {current.error ? (
          <p role="alert" className="text-sm text-destructive">
            {current.error}
          </p>
        ) : null}

        {pollError ? (
          <p className="text-xs text-muted-foreground">
            {t("cpanelMigrations.pollError", { error: pollError })}
          </p>
        ) : null}

        {awaitingReview && onReview ? (
          <Button onClick={() => onReview(current)}>{t("cpanelMigrations.reviewPlan")}</Button>
        ) : null}

        {!settled && onCancel ? (
          <Button variant="outline" onClick={onCancel}>
            {t("cpanelMigrations.cancel")}
          </Button>
        ) : null}
      </CardContent>
    </Card>
  );
}
