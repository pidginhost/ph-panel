// E4: granular restore picker for one tenant. Routes:
//   /admin/tenants/:id/restore
//
// Loads the snapshot list lazily (one HTTP roundtrip on date-select
// change), then loads the in-snapshot tree node-by-node so a huge
// /home does not blow the wire. Selection state is held in a
// component-level Set that survives expand/collapse — clicking a
// directory does NOT clear what's already checked elsewhere in the
// tree, only what's hidden by collapse remains visible at re-open.
//
// Overwrite mode triggers a red destructive confirmation because
// the tenant must remain suspended while overwrite runs and the
// operator must EXPLICITLY resume after verifying.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Badge } from "@phpanel/ui/components/badge";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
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
import { ChevronDown, ChevronRight, Folder, FileIcon, RotateCcw, ArrowLeft } from "lucide-react";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { formatBytes, formatDateTime } from "@phpanel/core-shared/lib/format";
import {
  accounts as accountsApi,
  restore as restoreApi,
  type RestoreEntry,
  type RestoreKind,
  type RestoreMode,
  type RestoreSnapshot,
} from "../../lib/api/admin";

// Per-directory load state. Keys are snapshot-absolute paths; the
// root is the empty string. Caching prevents a second click on an
// already-expanded directory from re-issuing the GET.
interface NodeState {
  entries: RestoreEntry[];
  loading: boolean;
  loaded: boolean;
  error?: string;
  expanded: boolean;
}

const RESTORE_KINDS: RestoreKind[] = [
  "RESTORE_KIND_SITE_FILES",
  "RESTORE_KIND_DATABASE",
  "RESTORE_KIND_MAILDIR_FOLDER",
  "RESTORE_KIND_VCARD",
  "RESTORE_KIND_CALENDAR",
];

// What the page shows once the server has accepted a restore.
interface RestoreResult {
  jobID: string;
  mode: RestoreMode;
  snapshotID: string;
  suspended: boolean;
}

export function RestorePage() {
  const { id: tenantID = "" } = useParams();
  const { t, i18n } = useTranslation();

  const [snapshots, setSnapshots] = useState<RestoreSnapshot[]>([]);
  const [snapshotsLoading, setSnapshotsLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [accountName, setAccountName] = useState("");
  const [loadedTenantID, setLoadedTenantID] = useState("");
  const [snapshotID, setSnapshotID] = useState<string>("");
  // tree[path] = NodeState
  const [tree, setTree] = useState<Record<string, NodeState>>({});
  // Set of selected absolute paths. Survives expand/collapse.
  const [selected, setSelected] = useState<Set<string>>(new Set());
  // Empty until the operator says what the ticked paths are.
  const [restoreKind, setRestoreKind] = useState<RestoreKind | "">("");
  const [mode, setMode] = useState<RestoreMode>("RESTORE_MODE_STAGING");
  const [submitting, setSubmitting] = useState(false);
  const [confirmOverwrite, setConfirmOverwrite] = useState(false);
  const [result, setResult] = useState<RestoreResult | null>(null);
  const activeScope = useRef({ tenantID: "", snapshotID: "" });

  useEffect(() => {
    activeScope.current = { tenantID, snapshotID };
  }, [tenantID, snapshotID]);

  useEffect(() => {
    let cancelled = false;
    setSnapshots([]);
    setLoadedTenantID("");
    setSnapshotID("");
    setTree({});
    setSelected(new Set());
    setResult(null);
    setLoadError(null);
    setAccountName("");
    if (!tenantID) {
      setSnapshotsLoading(false);
      return () => {
        cancelled = true;
      };
    }
    setSnapshotsLoading(true);
    // The name is only a label; without it the page shows the short id.
    accountsApi
      .get(tenantID)
      .then((resp) => {
        if (!cancelled) setAccountName(resp.data?.main_domain || "");
      })
      .catch(() => undefined);
    restoreApi
      .listSnapshots(tenantID)
      .then((resp) => {
        if (cancelled) return;
        const list = resp.data?.snapshots || [];
        setSnapshots(list);
        setLoadedTenantID(tenantID);
        setSnapshotID(list[0]?.id || "");
      })
      .catch((err) => {
        if (cancelled) return;
        setLoadError(err instanceof Error ? err.message : "");
      })
      .finally(() => {
        if (!cancelled) setSnapshotsLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [tenantID, loadAttempt]);

  const loadDirectory = useCallback(async (path: string) => {
    if (!tenantID || !snapshotID || loadedTenantID !== tenantID) return;
    const requestTenantID = tenantID;
    const requestSnapshotID = snapshotID;
    setTree((prev) => ({
      ...prev,
      [path]: {
        ...(prev[path] || { entries: [], loaded: false, expanded: true }),
        loading: true,
        expanded: true,
      },
    }));
    try {
      const resp = await restoreApi.browse(requestTenantID, requestSnapshotID, path);
      if (
        activeScope.current.tenantID !== requestTenantID ||
        activeScope.current.snapshotID !== requestSnapshotID
      ) {
        return;
      }
      const entries = resp.data?.entries || [];
      setTree((prev) => ({
        ...prev,
        [path]: { entries, loading: false, loaded: true, expanded: true },
      }));
    } catch (err) {
      if (
        activeScope.current.tenantID !== requestTenantID ||
        activeScope.current.snapshotID !== requestSnapshotID
      ) {
        return;
      }
      const message = err instanceof Error ? err.message : String(err);
      setTree((prev) => ({
        ...prev,
        [path]: { entries: [], loading: false, loaded: false, expanded: true, error: message },
      }));
      // A failed root shows its own banner with a retry.
      if (path) toast.error(message);
    }
  }, [tenantID, loadedTenantID, snapshotID]);

  // Resetting the tree when the snapshot changes is mandatory: a path
  // that exists in snap-A may not exist in snap-B and the operator
  // would otherwise be left selecting ghosts.
  useEffect(() => {
    setTree({});
    setSelected(new Set());
    setResult(null);
    if (!snapshotID || loadedTenantID !== tenantID) return;
    loadDirectory("");
  }, [tenantID, loadedTenantID, snapshotID, loadDirectory]);

  function toggleDirectory(path: string) {
    const state = tree[path];
    if (state?.expanded) {
      // Collapse — keep entries cached so re-expand is instant.
      setTree((prev) => ({ ...prev, [path]: { ...state, expanded: false } }));
      return;
    }
    if (state?.loaded) {
      setTree((prev) => ({ ...prev, [path]: { ...state, expanded: true } }));
      return;
    }
    loadDirectory(path);
  }

  function toggleSelect(path: string) {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(path)) next.delete(path);
      else next.add(path);
      return next;
    });
  }

  async function submitRestore() {
    if (!restoreKind) return;
    if (selected.size === 0) {
      toast.error(t("restore.noPaths"));
      return;
    }
    const submittedMode = mode;
    const submittedSnapshotID = snapshotID;
    setSubmitting(true);
    try {
      const resp = await restoreApi.submit(tenantID, {
        snapshot_id: submittedSnapshotID,
        paths: Array.from(selected),
        restore_kind: restoreKind,
        mode: submittedMode,
      });
      setResult({
        jobID: resp.data?.job_id || "",
        mode: submittedMode,
        snapshotID: submittedSnapshotID,
        suspended: resp.data?.tenant_suspended === true,
      });
      toast.success(t("restore.started"));
      setConfirmOverwrite(false);
    } catch (err) {
      // The overwrite dialog stays open so the restore can be retried from it.
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setSubmitting(false);
    }
  }

  function handleSubmit() {
    if (selected.size === 0) {
      toast.error(t("restore.noPaths"));
      return;
    }
    if (mode === "RESTORE_MODE_OVERWRITE") {
      setConfirmOverwrite(true);
      return;
    }
    void submitRestore();
  }

  const rootEntries = tree[""];
  const totalSelected = selected.size;
  const accountLabel = accountName || tenantID.slice(0, 8);

  const snapshotOptions = useMemo(() => {
    return snapshots.map((s) => {
      const when = s.time ? formatDateTime(s.time) : s.id.slice(0, 12);
      return { value: s.id, when, label: `${when} - ${s.id.slice(0, 12)}${s.host ? ` (${s.host})` : ""}` };
    });
    // The language is a dependency so the dates follow a language switch.
  }, [snapshots, i18n.language]);
  const snapshotWhen = snapshotOptions.find((o) => o.value === snapshotID)?.when ?? "";

  if (snapshotsLoading) return <PageLoader />;

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <Button asChild variant="ghost" size="sm">
            <Link to="/backups">
              <ArrowLeft className="mr-2 h-4 w-4" />
              {t("common.back")}
            </Link>
          </Button>
          <h1 className="text-2xl font-semibold">
            {t("restore.title")}
          </h1>
          <Badge variant="outline">{accountLabel}</Badge>
        </div>
      </div>

      {loadError !== null ? (
        <ErrorBanner
          message={loadError ? `${t("restore.loadFailed")}: ${loadError}` : t("restore.loadFailed")}
          onRetry={() => setLoadAttempt((n) => n + 1)}
        />
      ) : snapshots.length === 0 ? (
        <EmptyState
          icon={RotateCcw}
          title={t("restore.noSnapshots")}
          description={t("restore.noSnapshotsDesc")}
        />
      ) : (
        <div className="space-y-4 rounded-md border p-4">
          <div className="grid gap-3 md:grid-cols-3">
            <div className="space-y-1">
              <label htmlFor="restore-snapshot" className="text-sm font-medium">{t("restore.snapshot")}</label>
              <Select value={snapshotID} onValueChange={(v) => setSnapshotID(v)}>
                <SelectTrigger id="restore-snapshot">
                  <SelectValue placeholder={t("restore.pickSnapshot")} />
                </SelectTrigger>
                <SelectContent>
                  {snapshotOptions.map((o) => (
                    <SelectItem key={o.value} value={o.value}>
                      {o.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1">
              <label htmlFor="restore-kind" className="text-sm font-medium">{t("restore.kind")}</label>
              <Select value={restoreKind} onValueChange={(v) => setRestoreKind(v as RestoreKind)}>
                <SelectTrigger id="restore-kind">
                  <SelectValue placeholder={t("restore.kindPlaceholder")} />
                </SelectTrigger>
                <SelectContent>
                  {RESTORE_KINDS.map((kind) => (
                    <SelectItem key={kind} value={kind}>
                      {t(`restore.kindOption.${kind}`)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-xs text-muted-foreground">{t("restore.kindHelp")}</p>
            </div>
            <div className="space-y-1">
              <label htmlFor="restore-mode" className="text-sm font-medium">{t("restore.mode")}</label>
              <Select value={mode} onValueChange={(v) => setMode(v as RestoreMode)}>
                <SelectTrigger id="restore-mode">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="RESTORE_MODE_STAGING">
                    {t("restore.modeStaging")}
                  </SelectItem>
                  <SelectItem value="RESTORE_MODE_OVERWRITE">
                    {t("restore.modeOverwrite")}
                  </SelectItem>
                </SelectContent>
              </Select>
              <p className="text-xs text-muted-foreground">
                {mode === "RESTORE_MODE_OVERWRITE" ? t("restore.hintOverwrite") : t("restore.hintStaging")}
              </p>
            </div>
          </div>

          <div className="rounded-md border bg-muted/30 p-3">
            <div className="mb-2 flex items-center justify-between">
              <span className="text-sm font-medium">{t("restore.tree")}</span>
              <Badge variant="secondary">
                {t("restore.selectedCount", { count: totalSelected })}
              </Badge>
            </div>
            {!rootEntries || rootEntries.loading ? (
              <PageLoader label={t("restore.loadingTree")} />
            ) : rootEntries.error !== undefined ? (
              <ErrorBanner
                message={rootEntries.error ? `${t("restore.treeLoadFailed")}: ${rootEntries.error}` : t("restore.treeLoadFailed")}
                onRetry={() => void loadDirectory("")}
              />
            ) : (
              <TreeNode
                path=""
                tree={tree}
                selected={selected}
                onToggleDir={toggleDirectory}
                onToggleSelect={toggleSelect}
              />
            )}
          </div>

          {result && (
            <div role="status" className="space-y-1 rounded-md border bg-muted/30 p-3 text-sm">
              <p>
                {result.mode === "RESTORE_MODE_OVERWRITE"
                  ? t("restore.resultOverwrite", { account: accountLabel })
                  : t("restore.resultStaging", { path: `.restore-staging/${result.snapshotID}` })}
              </p>
              {result.suspended ? (
                <p>
                  {t("restore.resultSuspended")}{" "}
                  <Link to="/accounts" className="underline underline-offset-2">
                    {t("restore.openAccounts")}
                  </Link>
                </p>
              ) : result.mode === "RESTORE_MODE_OVERWRITE" ? (
                <p>{t("restore.resultAlreadySuspended")}</p>
              ) : null}
              <p className="text-xs text-muted-foreground">
                {t("restore.resultBackground")} {t("restore.jobLabel")}: <code>{result.jobID}</code>
              </p>
            </div>
          )}

          <div className="flex justify-end">
            <Button onClick={handleSubmit} disabled={submitting || totalSelected === 0 || !restoreKind}>
              <RotateCcw className="mr-2 h-4 w-4" />
              {submitting
                ? t("backups.working")
                : mode === "RESTORE_MODE_OVERWRITE"
                ? t("restore.submitOverwrite")
                : t("restore.submitStaging")}
            </Button>
          </div>
        </div>
      )}

      <AlertDialog open={confirmOverwrite} onOpenChange={(open) => !submitting && setConfirmOverwrite(open)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle className="text-destructive">
              {t("restore.overwriteTitle", { account: accountLabel })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t("restore.overwriteBody", { count: totalSelected, account: accountLabel, date: snapshotWhen })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={submitting}>
              {t("common.cancel")}
            </AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              // preventDefault keeps the dialog open until the request ends.
              onClick={(e) => {
                e.preventDefault();
                void submitRestore();
              }}
              disabled={submitting}
            >
              {submitting ? t("backups.working") : t("restore.overwriteConfirm")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

interface TreeNodeProps {
  path: string;
  tree: Record<string, NodeState>;
  selected: Set<string>;
  onToggleDir: (path: string) => void;
  onToggleSelect: (path: string) => void;
  depth?: number;
}

function TreeNode({ path, tree, selected, onToggleDir, onToggleSelect, depth = 0 }: TreeNodeProps) {
  const { t } = useTranslation();
  const state = tree[path];
  if (!state || !state.expanded) return null;
  if (state.error) {
    return (
      <p className="pl-4 text-xs text-destructive">
        {state.error}
      </p>
    );
  }
  if (state.loading) {
    return <p role="status" className="pl-4 text-xs text-muted-foreground">{t("common.loading")}</p>;
  }
  if (state.entries.length === 0) {
    return <p className="pl-4 text-xs text-muted-foreground">{t("restore.emptyFolder")}</p>;
  }
  return (
    <ul className="space-y-0.5">
      {state.entries.map((entry) => {
        const childState = tree[entry.path];
        const expanded = entry.is_dir && childState?.expanded;
        // The tree is already indented, so a row shows only its own name.
        const name = entry.path.split("/").filter(Boolean).pop() ?? entry.path;
        return (
          <li key={entry.path}>
            <div
              className="flex items-center gap-1.5 rounded px-1 py-0.5 text-sm hover:bg-muted/60"
              style={{ paddingLeft: `${depth * 16}px` }}
            >
              {entry.is_dir ? (
                <button
                  type="button"
                  className="flex h-5 w-5 items-center justify-center text-muted-foreground hover:text-foreground"
                  onClick={() => onToggleDir(entry.path)}
                  aria-label={expanded ? t("restore.collapseFolder", { name }) : t("restore.expandFolder", { name })}
                >
                  {expanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                </button>
              ) : (
                <span className="inline-block w-5" />
              )}
              <Checkbox
                checked={selected.has(entry.path)}
                onCheckedChange={() => onToggleSelect(entry.path)}
                aria-label={t("restore.selectPath", { path: entry.path })}
              />
              {entry.is_dir ? (
                <Folder className="h-3.5 w-3.5 text-muted-foreground" />
              ) : (
                <FileIcon className="h-3.5 w-3.5 text-muted-foreground" />
              )}
              <span className="truncate font-mono text-xs" title={entry.path}>{name}</span>
              <span className="ml-auto pr-2 text-[11px] text-muted-foreground">
                {entry.is_dir ? "" : formatBytes(entry.size)}
              </span>
            </div>
            {entry.is_dir && expanded && (
              <TreeNode
                path={entry.path}
                tree={tree}
                selected={selected}
                onToggleDir={onToggleDir}
                onToggleSelect={onToggleSelect}
                depth={depth + 1}
              />
            )}
          </li>
        );
      })}
    </ul>
  );
}
