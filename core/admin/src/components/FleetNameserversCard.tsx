import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { apiErrorCode, fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import type { Node } from "@phpanel/core-shared/lib/types";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { Plus, Trash2 } from "lucide-react";
import { dns, nodes as nodesApi, type FleetNameserverEntry, type NSApplyStatus, type NSStage } from "../lib/api/admin";

const MAX_NAMESERVERS = 4;
const POLL_MS = 5000;

const emptyRow = (): FleetNameserverEntry => ({ name: "", node_id: "", node_name: "", warnings: [] });
// rowsKey identifies what Save would send, to tell edited rows from saved ones.
const rowsKey = (rows: FleetNameserverEntry[]) => JSON.stringify(rows.map((r) => [r.name.trim(), r.node_id]));
// A stage is followed until it is canceled or every node applied the new list.
const stageOpen = (s: NSStage | null) =>
  s !== null && (s.phase === "staging" || s.phase === "canceling" || (s.phase === "activated" && !s.converged_at));
// stagedNames lists the names being added, the ones not yet published.
const stagedNames = (s: NSStage) => s.entries.filter((e) => s.candidates.includes(e.node_id)).map((e) => e.name).join(", ");

export function FleetNameserversCard() {
  const { t } = useTranslation();
  const [revision, setRevision] = useState<number | null>(null);
  const [rows, setRows] = useState<FleetNameserverEntry[]>([]);
  const [loadedKey, setLoadedKey] = useState("");
  const [loadError, setLoadError] = useState("");
  const [eligible, setEligible] = useState<Node[]>([]);
  const [nodesError, setNodesError] = useState("");
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState("");
  const [conflict, setConflict] = useState(false);
  const [justSaved, setJustSaved] = useState(false);
  const [apply, setApply] = useState<NSApplyStatus | null>(null);
  const [applyError, setApplyError] = useState("");
  const [applyLoadError, setApplyLoadError] = useState("");
  const [applyBusy, setApplyBusy] = useState(false);
  const [stage, setStage] = useState<NSStage | null>(null);
  const [stageError, setStageError] = useState("");
  // Only the server's reason is kept: translated text here would make a language change read everything again.
  const [stageLoadError, setStageLoadError] = useState("");
  const editVersion = useRef(0);
  const [stageBusy, setStageBusy] = useState(false);

  const load = useCallback(async (preserveEdits = false) => {
    const version = editVersion.current;
    setLoadError("");
    try {
      const r = await dns.nameservers();
      const d = r.data ?? { revision: 0, entries: [] };
      // A background activation read must not replace edits made while it ran.
      if (preserveEdits && version !== editVersion.current) {
        setConflict(true);
        return;
      }
      const loaded = d.entries.length > 0 ? d.entries : [emptyRow()];
      setRevision(d.revision);
      setRows(loaded);
      setLoadedKey(rowsKey(loaded));
      setConflict(false);
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  const loadApply = useCallback(async () => {
    try {
      const r = await dns.nameserverApply();
      setApply(r.data ?? null);
      setApplyLoadError("");
    } catch (err) {
      setApplyLoadError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  const loadStage = useCallback(async () => {
    try {
      const r = await dns.nameserverStage();
      setStage(r.data?.stage ?? null);
      setStageLoadError("");
    } catch (err) {
      setStageLoadError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  const loadNodes = useCallback(async () => {
    setNodesError("");
    try {
      const list = await fetchAllPages(nodesApi.list);
      // The picker offers only nodes the server accepts for a nameserver.
      setEligible(list.filter((n) => n.status === "active" && n.dns_enabled));
    } catch (err) {
      setNodesError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  useEffect(() => {
    void load();
    void loadApply();
    void loadStage();
    void loadNodes();
  }, [load, loadApply, loadStage, loadNodes]);

  const job = apply?.job ?? null;
  const running = job?.phase === "apply" || job?.phase === "verify";
  // Apply uses the saved list, so it waits until edits are saved.
  const dirty = rowsKey(rows) !== loadedKey;

  useEffect(() => {
    if (!running) return;
    const timer = setInterval(() => void loadApply(), POLL_MS);
    return () => clearInterval(timer);
  }, [running, loadApply]);

  // Activation writes a new revision of the list; read it so the editor
  // shows the published names and the next save is not a revision conflict.
  const activatedRevision = stage?.activated_revision ?? null;
  useEffect(() => {
    if (activatedRevision === null || revision === null || activatedRevision <= revision || conflict) return;
    if (dirty) setConflict(true);
    else void load(true);
  }, [activatedRevision, revision, dirty, conflict, load]);

  const following = stageOpen(stage);
  useEffect(() => {
    if (!following) return;
    const timer = setInterval(() => void loadStage(), POLL_MS);
    return () => clearInterval(timer);
  }, [following, loadStage]);

  function updateRow(i: number, patch: Partial<FleetNameserverEntry>) {
    editVersion.current++;
    // Warnings describe the saved entry; an edited row is checked again on save.
    setRows((prev) => prev.map((r, j) => (j === i ? { ...r, ...patch, warnings: [] } : r)));
    setJustSaved(false);
  }

  async function handleSave(e: React.FormEvent) {
    e.preventDefault();
    if (revision === null) return;
    setSaving(true);
    setSaveError("");
    setJustSaved(false);
    try {
      const r = await dns.saveNameservers({
        revision,
        entries: rows.map((r) => ({ name: r.name.trim(), node_id: r.node_id })),
      });
      // The save response has no node names or warnings; read them back.
      // A staged save leaves the published list as it was.
      await load();
      if (r.data?.stage) {
        setStage(r.data.stage);
      } else {
        setJustSaved(true);
        toast.success(t("settings.nsSaved"));
      }
    } catch (err) {
      if (apiErrorCode(err) === "nameservers_revision_conflict") setConflict(true);
      else setSaveError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  async function startApply() {
    setApplyBusy(true);
    setApplyError("");
    try {
      const r = await dns.startNameserverApply();
      if (r.data) setApply(r.data);
      setJustSaved(false);
    } catch (err) {
      // The list changed after it was loaded: same remedy as a refused save.
      if (apiErrorCode(err) === "nameservers_revision_conflict") setConflict(true);
      else setApplyError(err instanceof Error ? err.message : String(err));
      // A 409 means another job runs; show it.
      await loadApply();
    } finally {
      setApplyBusy(false);
    }
  }

  async function cancelApply() {
    setApplyBusy(true);
    setApplyError("");
    try {
      await dns.cancelNameserverApply();
    } catch (err) {
      // A job that ended on its own is not an error: the status read below shows its result.
      if (apiErrorCode(err) !== "nameserver_apply_not_running") setApplyError(err instanceof Error ? err.message : String(err));
    }
    // The cancel response carries no pending zones; read the full status.
    await loadApply();
    setApplyBusy(false);
  }

  async function cancelStage() {
    setStageBusy(true);
    setStageError("");
    try {
      const r = await dns.cancelNameserverStage();
      setStage(r.data?.stage ?? null);
    } catch (err) {
      setStageError(err instanceof Error ? err.message : String(err));
      await loadStage();
    } finally {
      setStageBusy(false);
    }
  }

  const stageTitle = (s: NSStage) => {
    const names = stagedNames(s);
    switch (s.phase) {
      case "staging":
        return t("settings.nsStaging", { names, ready: s.zones_ready, count: s.zones_total });
      case "canceling":
        return t("settings.nsStageCanceling", { names });
      case "canceled":
        return t("settings.nsStageCanceled", { names });
      default:
        return t("settings.nsStageActivating", { names });
    }
  };

  const phaseLabel: Record<string, string> = {
    apply: t("settings.nsPhaseApply"),
    verify: t("settings.nsPhaseVerify"),
    done: t("settings.nsPhaseDone"),
    canceled: t("settings.nsPhaseCanceled"),
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">{t("settings.nsTitle")}</CardTitle>
        <CardDescription>{t("settings.nsDescription")}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {loadError && <ErrorBanner message={`${t("settings.nsLoadFailed")}: ${loadError}`} onRetry={() => void load()} />}
        {revision === null && !loadError && <PageLoader />}
        {nodesError && <ErrorBanner message={`${t("settings.nsNodesLoadFailed")}: ${nodesError}`} onRetry={() => void loadNodes()} />}
        {revision === 0 && (
          <div className="text-sm text-amber-800 dark:text-amber-200 bg-amber-50 dark:bg-amber-950/40 rounded-md p-2">
            {t("settings.nsUnset")}
          </div>
        )}
        {revision !== null && (
          <form onSubmit={handleSave} className="space-y-3">
            {rows.map((row, i) => {
              const n = i + 1;
              // Keep a saved node that is no longer eligible visible, so its warning makes sense.
              const options = eligible.some((e) => e.id === row.node_id) || !row.node_id
                ? eligible
                : [...eligible, { id: row.node_id, name: row.node_name || row.node_id } as Node];
              return (
                <div key={i} className="space-y-1">
                  <div className="flex gap-2">
                    <Input
                      aria-label={t("settings.nsRowName", { n })}
                      value={row.name}
                      onChange={(e) => updateRow(i, { name: e.target.value })}
                      placeholder={`ns${n}.example.com`}
                    />
                    <Select value={row.node_id} onValueChange={(v) => updateRow(i, { node_id: v })}>
                      <SelectTrigger aria-label={t("settings.nsRowNode", { n })} className="w-56">
                        <SelectValue placeholder={t("settings.nsPickNode")} />
                      </SelectTrigger>
                      <SelectContent>
                        {options.map((o) => (
                          <SelectItem key={o.id} value={o.id}>{o.name || o.hostname}</SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                    <IconButton
                      type="button"
                      size="icon"
                      tooltip={t("settings.nsRemove", { n })}
                      disabled={rows.length <= 1}
                      onClick={() => { editVersion.current++; setRows((prev) => prev.filter((_, j) => j !== i)); setJustSaved(false); }}
                    >
                      <Trash2 className="h-4 w-4" />
                    </IconButton>
                  </div>
                  {row.warnings.map((w) => (
                    <p key={w} className="text-xs text-amber-700 dark:text-amber-300">{w}</p>
                  ))}
                </div>
              );
            })}
            <p className="text-xs text-muted-foreground">{t("settings.nsNodeHelp")}</p>
            {conflict && (
              <div role="alert" className="flex items-center justify-between gap-2 text-sm text-destructive bg-destructive/10 rounded-md p-2">
                <span>{t("settings.nsConflict")}</span>
                <Button type="button" size="sm" variant="outline" onClick={() => void load()}>{t("settings.nsReload")}</Button>
              </div>
            )}
            {saveError && <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{saveError}</div>}
            {justSaved && <div className="text-sm text-foreground bg-muted rounded-md p-2">{t("settings.nsSavedApply")}</div>}
            <div className="flex flex-wrap gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={rows.length >= MAX_NAMESERVERS}
                onClick={() => { editVersion.current++; setRows((prev) => [...prev, emptyRow()]); }}
              >
                <Plus className="h-4 w-4 mr-1" />
                {t("settings.nsAdd")}
              </Button>
              <Button type="submit" size="sm" disabled={saving || conflict || nodesError !== ""}>
                {saving ? t("common.saving") : t("settings.nsSave")}
              </Button>
              {revision > 0 && !running && (
                <Button
                  type="button"
                  size="sm"
                  variant={justSaved ? "default" : "outline"}
                  disabled={applyBusy || dirty || conflict}
                  onClick={() => void startApply()}
                >
                  {t("settings.nsApply")}
                </Button>
              )}
            </div>
            {revision > 0 && !running && dirty && !conflict && (
              <p className="text-xs text-muted-foreground">{t("settings.nsApplySaveFirst")}</p>
            )}
          </form>
        )}

        {stageLoadError && <ErrorBanner message={`${t("settings.nsStageLoadFailed")}: ${stageLoadError}`} onRetry={() => void loadStage()} />}
        {stageError && <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{stageError}</div>}
        {stage && (following || stage.phase === "canceled") && (
          <div className="space-y-2 rounded-md border p-3">
            <p className="text-sm font-medium">{stageTitle(stage)}</p>
            {stage.blocked_reason && stage.phase !== "canceled" && (
              <p className="text-xs text-amber-700 dark:text-amber-300">{t("settings.nsStageWaiting", { reason: stage.blocked_reason })}</p>
            )}
            {stage.phase === "staging" && (
              <>
                <p className="text-xs text-muted-foreground">{t("settings.nsStageHelp")}</p>
                <Button type="button" size="sm" variant="outline" disabled={stageBusy} onClick={() => void cancelStage()}>
                  {t("settings.nsStageCancel")}
                </Button>
              </>
            )}
          </div>
        )}
        {applyLoadError && <ErrorBanner message={`${t("settings.nsApplyLoadFailed")}: ${applyLoadError}`} onRetry={() => void loadApply()} />}
        {applyError && <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{applyError}</div>}
        {job && apply && (
          <div className="space-y-3 rounded-md border p-3">
            <div className="flex items-center justify-between gap-2">
              <div className="text-sm font-medium">{t("settings.nsJobTitle", { revision: job.settings_revision })}</div>
              {/* Shared colours: done reads as completed, apply and verify as running. */}
              <StatusBadge
                status={job.phase === "done" ? "completed" : job.phase === "canceled" ? "canceled" : "running"}
                label={phaseLabel[job.phase] ?? statusLabel(job.phase)}
              />
            </div>
            <dl className="grid grid-cols-2 sm:grid-cols-3 gap-2 text-sm">
              {([
                ["settings.nsChanged", job.changed],
                ["settings.nsUnchanged", job.unchanged],
                ["settings.nsFailed", job.failed],
                ["settings.nsVerified", job.verified],
                ["settings.nsPendingVerify", job.pending],
                ["settings.nsServingOld", apply.pending_zones_total],
                ["settings.nsNotServed", job.not_served],
              ] as const).map(([key, n]) => (
                <div key={key}>
                  <dt className="text-xs text-muted-foreground">{t(key)}</dt>
                  <dd className="font-medium">{n}</dd>
                </div>
              ))}
            </dl>
            {job.last_error && <p className="text-xs text-destructive">{t("settings.nsLastError", { error: job.last_error })}</p>}
            {apply.pending_zones.length > 0 && (
              <div className="space-y-1">
                <ul aria-label={t("settings.nsServingOld")} className="text-xs font-mono space-y-0.5 max-h-48 overflow-auto">
                  {apply.pending_zones.map((z) => (
                    <li key={z.domain}>
                      <span>{z.domain}</span>{" "}
                      <span className="text-muted-foreground">{t("settings.nsServed", { served: z.served || "-" })}</span>
                    </li>
                  ))}
                </ul>
                {apply.pending_zones_total > apply.pending_zones.length && (
                  <p className="text-xs text-muted-foreground">
                    {t("settings.nsListCapped", { shown: apply.pending_zones.length, total: apply.pending_zones_total })}
                  </p>
                )}
              </div>
            )}
            <p className="text-xs text-muted-foreground">{t("settings.nsApplyHelp")}</p>
            {running && (
              <Button type="button" size="sm" variant="outline" disabled={applyBusy} onClick={() => void cancelApply()}>
                {t("settings.nsApplyCancel")}
              </Button>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  );
}
