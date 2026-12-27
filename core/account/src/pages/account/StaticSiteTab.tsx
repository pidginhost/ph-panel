import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useCallback, useEffect, useRef, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { Upload } from "lucide-react";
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
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { ApiError, apiErrorCode, translateError } from "@phpanel/core-shared/lib/api/client";
import { uploadStaticDeploy, type DeployFailure, type DeployState } from "@phpanel/core-shared/lib/api/static-deploys";
import { formatBytes, formatDateTime } from "@phpanel/core-shared/lib/format";
import { domains } from "../../lib/api/account";
import { staticSites, type Release, type SiteStatus, type SPAMode } from "../../lib/api/static-sites";
import { StaticEarlierVersions } from "./StaticEarlierVersions";
import { StaticIncompleteVersion } from "./StaticIncompleteVersion";

type Confirmation = { action: "activate" | "remove"; version: Release } | { action: "disable" };
type Incomplete = { version: Release; count: number; paths: string[] };
type Props = { id: string; status: SiteStatus; onChange: () => void };

function reason(failure: DeployFailure) {
  const message = failure.message || translateError(failure.code);
  return failure.line ? `pidgin.toml · ${failure.line} — ${message}` : message;
}

function describe(error: unknown) {
  if (error instanceof ApiError && error.data && typeof error.data === "object" && "message" in error.data) {
    return reason({
      code: error.code,
      message: String(error.data.message),
      line: Number("line" in error.data && error.data.line),
    });
  }
  return error instanceof Error ? error.message : translateError("static_site_update_failed");
}

const nameOf = (version: { note: string; created_at: string }) => version.note || formatDateTime(version.created_at);

/** The files a refused version lacks, or nothing for any other error. */
function missingFiles(error: unknown) {
  if (apiErrorCode(error) !== "revision_incomplete") return;
  const { count, paths } = ((error as ApiError).data ?? {}) as { count?: number; paths?: string[] };
  return { count: count ?? 0, paths: paths ?? [] };
}

function ParkedLinks({ names }: { names: string[] }) {
  const { t } = useTranslation();
  const [targets, setTargets] = useState(new Map<string, string>());
  useEffect(() => {
    let closed = false;
    domains
      .list()
      .then(({ data }) => {
        if (!closed) setTargets(new Map((data ?? []).map((d) => [d.name, d.id])));
      })
      .catch(() => {
        /* Keep the names visible without links. */
      });
    return () => {
      closed = true;
    };
  }, []);
  return (
    <div className="text-sm space-y-1">
      <p>{t("static.unlinked")}</p>
      {names.map((name) => (
        <div key={name}>
          {targets.has(name) ? (
            <Link className="underline" to={"/domains/" + targets.get(name)}>
              {name}
            </Link>
          ) : (
            name
          )}
        </div>
      ))}
    </div>
  );
}

export function StaticSiteTab({ id, status, onChange }: Props) {
  const { t } = useTranslation();
  const [versions, setVersions] = useState<Release[]>([]);
  const [refresh, setRefresh] = useState(0);
  const [activated, setActivated] = useState(0);
  const [note, setNote] = useState("");
  const [error, setError] = useState("");
  const [versionsError, setVersionsError] = useState("");
  const [working, setWorking] = useState(false);
  const [percent, setPercent] = useState<number>();
  const [deploy, setDeploy] = useState<DeployState>();
  const [confirmation, setConfirmation] = useState<Confirmation>();
  const [incomplete, setIncomplete] = useState<Incomplete>();
  const [deleteAll, setDeleteAll] = useState(false);
  const active = useRef<AbortController | null>(null);
  const picker = useRef<HTMLInputElement>(null);
  const kind = useAccountKind();
  const { enabled, settings, limits, live } = status;
  const fromFile = settings?.spa.source === "file";
  const applying = deploy?.state === "applying";
  const busy = working || applying || versions.some((v) => v.activation?.state === "running");

  const readVersions = useCallback(() => setRefresh((n) => n + 1), []);

  useEffect(() => () => active.current?.abort(), []);
  useEffect(() => {
    if (!enabled) return;
    let closed = false;
    let timer: ReturnType<typeof setTimeout>;
    async function read(wasRunning = false) {
      try {
        const { data } = await staticSites.releases(id);
        if (closed) return;
        const rows = data ?? [];
        setVersions(rows);
        setVersionsError("");
        if (rows.some((v) => v.activation?.state === "running")) timer = setTimeout(() => read(true), 2000);
        else if (wasRunning) {
          setActivated((n) => n + 1);
          onChange();
        }
      } catch (e) {
        if (!closed) setVersionsError(describe(e));
      }
    }
    void read();
    return () => {
      closed = true;
      clearTimeout(timer);
    };
  }, [enabled, id, refresh, onChange]);

  useEffect(() => {
    if (!applying || !deploy) return;
    let closed = false;
    const timer = setTimeout(async () => {
      try {
        const { data } = await staticSites.state(id, deploy.id);
        if (closed) return;
        if (!data) throw new Error(translateError("static_site_lookup_failed"));
        setDeploy(data);
        if (data.state !== "applying") {
          onChange();
          setRefresh((n) => n + 1);
        }
      } catch (e) {
        if (closed) return;
        setDeploy(undefined);
        setError(describe(e));
      }
    }, 2000);
    return () => {
      closed = true;
      clearTimeout(timer);
    };
  }, [applying, deploy, id, onChange]);

  async function run(work: (signal: AbortSignal) => Promise<void>) {
    if (busy || active.current) return;
    const controller = new AbortController();
    active.current = controller;
    setError("");
    setWorking(true);
    setDeploy(undefined);
    try {
      await work(controller.signal);
      if (!controller.signal.aborted) {
        onChange();
        setRefresh((n) => n + 1);
      }
    } catch (e) {
      if (!controller.signal.aborted) setError(describe(e));
    } finally {
      active.current = null;
      setWorking(false);
      setPercent(undefined);
    }
  }

  function publish(file?: File) {
    if (!file) return;
    void run(async (signal) => {
      if (file.size > limits.archive_bytes) throw new Error(translateError("archive_too_large"));
      if (!file.size) throw new Error(translateError("invalid_content_range"));
      setPercent(0);
      const { data } = await staticSites.open(id, note);
      signal.throwIfAborted();
      if (!data) throw new Error(translateError("static_site_update_failed"));
      const result = await uploadStaticDeploy(data, file, {
        signal,
        onProgress: (bytes) => setPercent(Math.floor((bytes * 100) / file.size)),
      });
      setNote("");
      setDeploy(result);
    });
  }

  function makeLive(version: Release, acceptIncomplete = false) {
    setIncomplete(undefined);
    void run(async () => {
      try {
        if (acceptIncomplete) await staticSites.activateIncomplete(id, version.id);
        else await staticSites.activate(id, version.id);
      } catch (e) {
        const missing = missingFiles(e);
        if (!missing) throw e;
        setIncomplete({ version, ...missing });
      }
    });
  }

  function confirm() {
    if (!confirmation) return;
    setConfirmation(undefined);
    if (confirmation.action === "activate") return makeLive(confirmation.version);
    void run(async () => {
      if (confirmation.action === "disable") {
        const result = await staticSites.disable(id, deleteAll);
        if (deleteAll && !result.data?.releases_deleted) setError(t("static.kept"));
      } else {
        await staticSites.remove(id, confirmation.version.id);
      }
    });
  }

  return (
    <div className="space-y-4 break-words">
      {error && (
        <p role="alert" className="text-sm text-destructive">
          {error}
        </p>
      )}
      {status.warning && <p role="alert">{translateError(status.warning)}</p>}
      <Card>
        <CardHeader>
          <CardTitle>{t("static.title")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4 text-sm">
          {!enabled ? (
            <>
              <p>{t("static.explain")}</p>
              <p className="text-muted-foreground">{t("static.earlierHidden")}</p>
              <Button
                disabled={busy}
                onClick={() =>
                  run(async () => {
                    await staticSites.change(id, "auto");
                  })
                }
              >
                {t("static.enable")}
              </Button>
            </>
          ) : (
            <>
              {live ? (
                <div className="flex flex-wrap gap-2 items-center">
                  <Badge>{t("static.live")}</Badge>
                  <strong>{nameOf(live)}</strong>
                  <span>{formatBytes(live.bytes)}</span>
                </div>
              ) : (
                !status.warning && <p>{t("static.wait")}</p>
              )}
              <div className="flex flex-wrap items-center gap-3">
                <Label htmlFor="spa">{t("static.routing")}</Label>
                <Select
                  value={fromFile ? (settings.spa.value ? "on" : "off") : status.spa_mode}
                  onValueChange={(value) =>
                    run(async () => {
                      await staticSites.change(id, value as SPAMode);
                    })
                  }
                  disabled={busy || fromFile}
                >
                  <SelectTrigger id="spa" className="w-40">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {(["auto", "on", "off"] as const).map((mode) => (
                      <SelectItem key={mode} value={mode}>
                        {t("static." + mode)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                {fromFile && <span>{t("static.file")}</span>}
              </div>
              {settings && (
                <p className="text-muted-foreground">
                  {t("static.rules", { redirects: settings.redirects, headers: settings.header_rules })}
                  {settings.not_found && " · 404 " + settings.not_found}
                </p>
              )}
            </>
          )}
          {kind === "hosting" && !!status.unlinked_parked?.length && <ParkedLinks names={status.unlinked_parked} />}
        </CardContent>
      </Card>
      {enabled && (
        <>
          <Card>
            <CardHeader>
              <CardTitle>{t("static.upload")}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-3 text-sm">
              <Label htmlFor="deploy-note">{t("static.note")}</Label>
              <Input
                maxLength={200}
                id="deploy-note"
                disabled={busy}
                value={note}
                onChange={(e) => setNote(e.target.value)}
              />
              <input
                type="file"
                className="sr-only"
                aria-label={t("static.archive")}
                ref={picker}
                disabled={busy}
                accept=".zip,.tar.gz,.tgz"
                onChange={(e) => {
                  publish(e.target.files?.[0]);
                  e.target.value = "";
                }}
              />
              <button
                type="button"
                className="flex w-full flex-col items-center gap-2 rounded-lg border border-dashed p-6 hover:bg-muted disabled:opacity-60"
                disabled={busy}
                onClick={() => picker.current?.click()}
                onDragOver={(e) => e.preventDefault()}
                onDrop={(e) => {
                  e.preventDefault();
                  if (!busy) publish(e.dataTransfer.files[0]);
                }}
              >
                <Upload aria-hidden className="size-5" />
                <strong>{t("static.drop")}</strong>
                <span>ZIP · tar.gz · {formatBytes(limits.archive_bytes)}</span>
              </button>
              {percent !== undefined && (
                <div role="status" className="flex items-center gap-3">
                  <progress max={100} value={percent} />
                  {percent}%
                  <Button variant="outline" onClick={() => active.current?.abort()}>
                    {t("common.cancel")}
                  </Button>
                </div>
              )}
              {applying && <p role="status">{t("static.applying")}</p>}
              {deploy?.state === "active" && <p role="status">{t("static.published")}</p>}
              {deploy?.error && (
                <p role="alert" className="text-destructive">
                  {reason(deploy.error)}
                </p>
              )}
              {!!deploy?.skipped && <p>{t("static.skipped", { total: deploy.skipped })}</p>}
              {deploy?.notices?.map((message, i) => (
                <p key={i}>{message}</p>
              ))}
            </CardContent>
          </Card>
          <Card>
            <CardHeader>
              <CardTitle>{t("static.versions")}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-4">
              {versionsError ? (
                <div role="alert">
                  {versionsError}{" "}
                  <Button variant="outline" onClick={readVersions}>
                    {t("common.retry")}
                  </Button>
                </div>
              ) : versions.length ? (
                <ul className="divide-y">
                  {versions.map((v) => (
                    <li key={v.id} className="flex flex-wrap items-center justify-between gap-3 py-3 text-sm">
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-2">
                          <strong className="min-w-0">{nameOf(v)}</strong>
                          {v.incomplete && <Badge variant="warning">{t("static.incomplete")}</Badge>}
                        </div>
                        <p className="text-muted-foreground">
                          {v.note && formatDateTime(v.created_at) + " · "}
                          {formatBytes(v.bytes)} · {t("static.files", { total: v.files })}
                          {!v.live && v.stored_bytes > 0 && " · " + t("static.stored", { size: formatBytes(v.stored_bytes) })}
                        </p>
                        {v.activation?.error && (
                          <p role="alert" className="text-destructive">
                            {reason(v.activation.error)}
                          </p>
                        )}
                      </div>
                      {v.live ? (
                        <Badge>{t("static.live")}</Badge>
                      ) : v.activation?.state === "running" ? (
                        <span>{t("static.applying")}</span>
                      ) : (
                        <div className="flex flex-wrap gap-2">
                          <Button
                            size="sm"
                            variant="outline"
                            disabled={busy}
                            onClick={() => setConfirmation({ action: "activate", version: v })}
                          >
                            {t("static.activate")}
                          </Button>
                          <Button
                            size="sm"
                            variant="ghost"
                            disabled={busy}
                            onClick={() => setConfirmation({ action: "remove", version: v })}
                          >
                            {t("static.remove")}
                          </Button>
                        </div>
                      )}
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="text-muted-foreground text-sm">{t("static.none")}</p>
              )}
              <StaticEarlierVersions refresh={refresh + activated} onConfirmed={readVersions} />
            </CardContent>
          </Card>
          {kind === "hosting" && <Button
            variant="outline"
            disabled={busy}
            onClick={() => {
              setDeleteAll(false);
              setConfirmation({ action: "disable" });
            }}
          >
            {t("static.disable")}
          </Button>}
          <AlertDialog
            open={!!confirmation}
            onOpenChange={(open) => {
              if (!open) setConfirmation(undefined);
            }}
          >
            {confirmation && (
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>{t("static." + confirmation.action)}</AlertDialogTitle>
                  <AlertDialogDescription>
                    {confirmation.action === "disable"
                      ? t("static.back")
                      : t(
                          confirmation.action === "activate" && confirmation.version.incomplete
                            ? "static.confirmincomplete"
                            : "static.confirm" + confirmation.action,
                          { version: nameOf(confirmation.version) },
                        )}
                  </AlertDialogDescription>
                </AlertDialogHeader>
                {confirmation.action === "disable" && (
                  <label className="flex items-center gap-2">
                    <input type="checkbox" checked={deleteAll} onChange={(e) => setDeleteAll(e.target.checked)} />
                    {t("static.deleteAll")}
                  </label>
                )}
                <AlertDialogFooter>
                  <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
                  <AlertDialogAction onClick={confirm}>{t("static." + confirmation.action)}</AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            )}
          </AlertDialog>
          {incomplete && (
            <StaticIncompleteVersion
              version={nameOf(incomplete.version)}
              count={incomplete.count}
              paths={incomplete.paths}
              onAccept={() => makeLive(incomplete.version, true)}
              onClose={() => setIncomplete(undefined)}
            />
          )}
        </>
      )}
    </div>
  );
}
