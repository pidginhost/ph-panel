import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Progress } from "@phpanel/ui/components/progress";
import type { CpanelArchiveOffset } from "../../lib/api/cpanel-migrations";
import { formatBytes } from "../../lib/format";

/** One request per megabyte. Small enough that a dropped connection costs
 *  little to redo, large enough that a 20 GB archive is not 20 million
 *  requests. Matches the panel-to-node chunk size. */
const DEFAULT_SLICE_BYTES = 1 << 20;

/** Bound retries across offset reads and slice writes until a slice succeeds. */
const MAX_RETRIES = 5;
/** Ceiling on one wait, so a far-off Retry-After cannot freeze the page. */
const MAX_WAIT_MS = 60_000;

/** Sizes as an operator reads them. Zero stays "0 B": every upload starts there. */
/**
 * refusalWait reports how long to hold off before resending after err, or
 * undefined when err is not a refusal worth waiting out. A rate limit says how
 * long in Retry-After; the job runner holding the upload lock does not, so
 * that backs off from one second, as do a dropped connection, a server error
 * and a range gap, which all pass or are settled by reading the offset again.
 * Read structurally for the reason apiErrorCode gives.
 */
function refusalWait(err: unknown, refusals: number): number | undefined {
  if (!(err instanceof Error)) return undefined;
  const { status, code, retryAfter } = err as { status?: unknown; code?: unknown; retryAfter?: unknown };
  const limited = status === 429;
  const passing =
    // fetch throws a TypeError when the request never got an answer.
    err instanceof TypeError ||
    (typeof status === "number" && status >= 500) ||
    (status === 409 && (code === "archive_upload_busy" || code === "archive_range_gap"));
  if (!limited && !passing) return undefined;
  const ms = limited && typeof retryAfter === "number" ? retryAfter * 1000 : 1000 * 2 ** refusals;
  return Math.min(Math.max(ms, 1000), MAX_WAIT_MS);
}

export interface UploadSourceApi {
  archiveOffset(id: string): Promise<CpanelArchiveOffset>;
  uploadArchiveRange(
    id: string,
    slice: Blob,
    range: { start: number; end: number; total: number },
  ): Promise<CpanelArchiveOffset>;
}

export interface UploadSourceProps {
  jobId: string;
  api: UploadSourceApi;
  onUploaded?: () => void | Promise<void>;
  sliceBytes?: number;
}

/**
 * UploadSource sends an archive the operator already holds to the destination
 * node, one slice at a time.
 *
 * Where to start is always asked of the panel rather than remembered here: the
 * node is what actually holds the bytes, and a counter in the browser that
 * survived a failed request would resume from a position nothing else agrees
 * with. That is how a hole ends up in the middle of a tarball.
 */
export function UploadSource({ jobId, api, onUploaded, sliceBytes }: UploadSourceProps) {
  const { t } = useTranslation();
  const [file, setFile] = useState<File | null>(null);
  const [sent, setSent] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState(false);
  const attempt = useRef(0);
  useEffect(() => () => {
    attempt.current++;
  }, [jobId]);

  // A reload or a closed tab stops the upload, so the browser asks first.
  useEffect(() => {
    if (!busy) return;
    const warn = (event: BeforeUnloadEvent) => event.preventDefault();
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [busy]);

  const slice = sliceBytes && sliceBytes > 0 ? sliceBytes : DEFAULT_SLICE_BYTES;
  const total = file?.size ?? 0;
  const percent = total > 0 ? Math.round((sent / total) * 100) : 0;

  async function send() {
    if (!file || file.size === 0 || busy) return;
    const currentAttempt = ++attempt.current;
    setBusy(true);
    setError("");
    const archive = file;
    let refusals = 0;
    async function waitForRetry(err: unknown) {
      const wait = refusalWait(err, refusals);
      if (wait === undefined || refusals >= MAX_RETRIES) throw err;
      refusals++;
      await new Promise((resolve) => setTimeout(resolve, wait));
    }
    async function resumeOffset() {
      let staged: CpanelArchiveOffset;
      for (;;) {
        if (attempt.current !== currentAttempt) return undefined;
        try {
          staged = await api.archiveOffset(jobId);
          break;
        } catch (err) {
          await waitForRetry(err);
        }
      }
      if (
        !Number.isSafeInteger(staged.offset) || staged.offset < 0 || staged.offset > archive.size ||
        (staged.total !== 0 && staged.total !== archive.size) ||
        (staged.offset > 0 && staged.total === 0)
      ) {
        throw new Error(t("cpanelMigrations.archiveMismatch"));
      }
      // A failed final request can leave every byte on disk without its
      // acceptance reaching the job row. Re-send the last slice to confirm it.
      return staged.offset === archive.size ? Math.max(0, archive.size - slice) : staged.offset;
    }
    try {
      let offset = await resumeOffset();
      if (offset === undefined || attempt.current !== currentAttempt) return;
      setSent(offset);

      while (offset < file.size) {
        const end = Math.min(offset + slice, file.size);
        let progress: CpanelArchiveOffset;
        try {
          progress = await api.uploadArchiveRange(jobId, file.slice(offset, end), {
            start: offset,
            end,
            total: file.size,
          });
        } catch (err) {
          await waitForRetry(err);
          if (attempt.current !== currentAttempt) return;
          offset = await resumeOffset();
          if (offset === undefined || attempt.current !== currentAttempt) return;
          setSent(offset);
          continue;
        }
        if (attempt.current !== currentAttempt) return;
        refusals = 0;
        if (
          !Number.isSafeInteger(progress.offset) || progress.offset <= offset ||
          progress.offset > file.size || progress.total !== file.size
        ) {
          throw new Error(t("cpanelMigrations.uploadNotAcknowledged"));
        }
        offset = progress.offset;
        setSent(offset);
      }
      await onUploaded?.();
      if (attempt.current === currentAttempt) setDone(true);
    } catch (err) {
      if (attempt.current === currentAttempt) {
        setError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (attempt.current === currentAttempt) setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("cpanelMigrations.uploadTitle")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-2">
          <Label htmlFor="cpanel-archive">{t("cpanelMigrations.archive")}</Label>
          <Input
            id="cpanel-archive"
            type="file"
            disabled={busy || done || sent > 0}
            accept=".gz,.tar,.tgz,application/gzip,application/x-tar"
            onChange={(e) => {
              setFile(e.target.files?.[0] ?? null);
              setSent(0);
              setDone(false);
              setError("");
            }}
          />
          <p className="text-xs text-muted-foreground">
            {t("cpanelMigrations.archiveHelp")}
          </p>
        </div>

        {file ? (
          <div className="space-y-1">
            <Progress value={percent} aria-label={t("cpanelMigrations.uploadProgressLabel")} />
            <p className="text-xs text-muted-foreground">
              {t("cpanelMigrations.uploadProgress", {
                sent: formatBytes(sent),
                total: formatBytes(total),
                percent,
              })}
            </p>
          </div>
        ) : null}

        {error ? (
          <p role="alert" className="text-sm text-destructive">
            {error}
          </p>
        ) : null}

        {done ? (
          <p role="status" className="text-sm text-muted-foreground">
            {t("cpanelMigrations.uploadDone")}
          </p>
        ) : (
          <Button onClick={send} disabled={!file || file.size === 0 || busy}>
            {error ? t("cpanelMigrations.resumeUpload") : busy ? t("cpanelMigrations.uploading") : t("cpanelMigrations.upload")}
          </Button>
        )}
      </CardContent>
    </Card>
  );
}
