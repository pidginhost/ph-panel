import { Fragment, useEffect, useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { ShieldCheck, ShieldOff, X } from "lucide-react";
import { nodes as nodesApi, security } from "../../lib/api/admin";
import type {
  CSMBlock,
  SecurityFinding,
  SecurityFindingFilter,
  SecurityList,
} from "../../lib/api/admin";
import type { Node } from "@phpanel/core-shared/lib/types";
import { apiErrorCode, fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { formatDateTime, formatRelativeTime } from "@phpanel/core-shared/lib/format";
import { Badge } from "@phpanel/ui/components/badge";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@phpanel/ui/components/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@phpanel/ui/components/tabs";
import {
  Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle,
} from "@phpanel/ui/components/sheet";
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";

const PAGE_SIZE = 50;
const ANY = "__any__";

type Tab = "findings" | "attackers" | "blocks" | "verdicts";

// The findings filter as the form holds it. since is the datetime-local
// value, sent as RFC 3339; accountName labels the account filter.
interface FindingsFilter {
  node_id?: string;
  min_severity?: number;
  check?: string;
  attacker?: string;
  since?: string;
  account_id?: string;
  accountName?: string;
}

const WINDOWS = { "1h": 3600_000, "24h": 86_400_000, "7d": 7 * 86_400_000 } as const;
type Span = keyof typeof WINDOWS;

function errorMessage(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

function SeverityBadge({ severity }: { severity: number }) {
  const { t } = useTranslation();
  if (severity >= 2) return <StatusBadge status="error" label={t("security.severity.critical")} />;
  if (severity === 1) return <StatusBadge status="warning" label={t("security.severity.high")} />;
  // The lowest level stays neutral so it cannot be mistaken for High.
  return <StatusBadge status="info" label={t("security.severity.warning")} />;
}

function Pager({ offset, total, loading, onOffset }: {
  offset: number;
  total: number;
  loading: boolean;
  onOffset: (o: number) => void;
}) {
  const { t } = useTranslation();
  const page = Math.floor(offset / PAGE_SIZE) + 1;
  const pages = Math.max(1, Math.ceil(total / PAGE_SIZE));
  return (
    <div className="flex items-center justify-between mt-3 text-xs text-muted-foreground">
      <span>{loading ? t("common.loading") : offset === 0 || offset < total
        ? t("security.pagination", { page, pages, total }) : null}</span>
      <div className="flex gap-2">
        <Button size="sm" variant="outline" disabled={loading || offset === 0}
          onClick={() => onOffset(Math.max(0, offset - PAGE_SIZE))}
        >{t("security.prev")}</Button>
        <Button size="sm" variant="outline" disabled={loading || offset + PAGE_SIZE >= total}
          onClick={() => onOffset(offset + PAGE_SIZE)}
        >{t("security.next")}</Button>
      </div>
    </div>
  );
}

function NodeSelect({ id, nodes, value, onChange, placeholder, allowAny = false, disabled = false }: {
  id: string;
  nodes: Node[];
  value?: string;
  onChange: (id: string | undefined) => void;
  placeholder: string;
  allowAny?: boolean;
  disabled?: boolean;
}) {
  const { t } = useTranslation();
  return (
    <div className="space-y-1">
      <Label htmlFor={id}>{t("security.node")}</Label>
      <Select
        value={value || (allowAny ? ANY : "")}
        onValueChange={(v) => onChange(v === ANY ? undefined : v)}
        disabled={disabled}
      >
        <SelectTrigger id={id}><SelectValue placeholder={placeholder} /></SelectTrigger>
        <SelectContent>
          {allowAny ? <SelectItem value={ANY}>{t("security.anyNode")}</SelectItem> : null}
          {nodes.map((n) => (
            <SelectItem key={n.id} value={n.id}>{n.name}</SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  );
}

// usePagedList loads one page of a security list. key names every input
// load reads, so the request reruns exactly when one of them changes.
function usePagedList<T>(load: () => Promise<{ data?: SecurityList<T> }>, key: string) {
  const [attempt, setAttempt] = useState(0);
  const request = useMemo(() => ({ key, attempt }), [key, attempt]);
  const [result, setResult] = useState<{
    request: typeof request;
    items: T[];
    total: number;
    error: string | null;
  } | null>(null);

  useEffect(() => {
    let alive = true;
    load()
      .then((r) => {
        if (!alive) return;
        setResult({ request, items: r.data?.items ?? [], total: r.data?.total ?? 0, error: null });
      })
      .catch((e) => {
        if (alive) setResult({ request, items: [], total: 0, error: errorMessage(e) });
      });
    return () => {
      alive = false;
    };
    // load is a new closure every render; request covers what it reads.
  }, [request]);

  // Never label a previous page or filter's rows as the current result.
  const current = result?.request === request ? result : null;
  return {
    items: current?.items ?? [],
    total: current?.total ?? 0,
    loading: current === null,
    error: current?.error ?? null,
    retry: () => setAttempt((n) => n + 1),
  };
}

function ListBody({ loading, error, emptyTitle, empty, count, onRetry, children }: {
  loading: boolean;
  error: string | null;
  emptyTitle: string;
  empty: string;
  count: number;
  onRetry: () => void;
  children: ReactNode;
}) {
  return (
    <>
      {error ? <ErrorBanner message={error} onRetry={onRetry} /> : null}
      {loading && count === 0 ? <PageLoader /> : count === 0 ? (error ? null : <EmptyState title={emptyTitle} description={empty} />) : children}
    </>
  );
}

function FindingsTab({ nodes, filter, onFilter }: {
  nodes: Node[];
  filter: FindingsFilter;
  onFilter: (f: FindingsFilter) => void;
}) {
  const { t } = useTranslation();
  // The parent remounts this tab whenever a filter is applied, so the
  // draft and the page start from it.
  const [draft, setDraft] = useState<FindingsFilter>(filter);
  const [offset, setOffset] = useState(0);
  const [selected, setSelected] = useState<SecurityFinding | null>(null);

  const params: SecurityFindingFilter = {
    node_id: filter.node_id,
    account_id: filter.account_id,
    min_severity: filter.min_severity,
    check: filter.check,
    attacker: filter.attacker,
    since: filter.since ? new Date(filter.since).toISOString() : undefined,
    limit: PAGE_SIZE,
    offset,
  };
  const { items, total, loading, error, retry } = usePagedList(
    () => security.findings(params),
    JSON.stringify(params),
  );

  const apply = () =>
    onFilter({
      ...draft,
      check: draft.check?.trim() || undefined,
      attacker: draft.attacker?.trim() || undefined,
      // A browser without datetime-local falls back to free text.
      since: draft.since && !Number.isNaN(Date.parse(draft.since)) ? draft.since : undefined,
    });

  return (
    <div>
      <form
        className="grid grid-cols-1 md:grid-cols-5 gap-3 mb-4 rounded border p-3 bg-muted/30"
        onSubmit={(e) => {
          e.preventDefault();
          apply();
        }}
      >
        <NodeSelect
          id="security-findings-node"
          nodes={nodes}
          value={draft.node_id}
          allowAny
          placeholder={t("security.anyNode")}
          onChange={(v) => setDraft({ ...draft, node_id: v })}
        />
        <div className="space-y-1">
          <Label htmlFor="security-findings-severity">{t("security.filter.minSeverity")}</Label>
          <Select
            value={draft.min_severity === undefined ? ANY : String(draft.min_severity)}
            onValueChange={(v) => setDraft({ ...draft, min_severity: v === ANY ? undefined : Number(v) })}
          >
            <SelectTrigger id="security-findings-severity"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value={ANY}>{t("security.filter.anySeverity")}</SelectItem>
              <SelectItem value="1">{t("security.filter.highUp")}</SelectItem>
              <SelectItem value="2">{t("security.filter.criticalOnly")}</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div className="space-y-1">
          <Label htmlFor="security-findings-check">{t("security.filter.check")}</Label>
          <Input
            id="security-findings-check"
            placeholder={t("security.filter.checkPlaceholder")}
            value={draft.check ?? ""}
            onChange={(e) => setDraft({ ...draft, check: e.target.value })}
          />
        </div>
        <div className="space-y-1">
          <Label htmlFor="security-findings-attacker">{t("security.filter.attacker")}</Label>
          <Input
            id="security-findings-attacker"
            className="font-mono"
            placeholder={t("security.filter.attackerPlaceholder")}
            value={draft.attacker ?? ""}
            onChange={(e) => setDraft({ ...draft, attacker: e.target.value })}
          />
        </div>
        <div className="space-y-1">
          <Label htmlFor="security-findings-since">{t("security.filter.since")}</Label>
          <Input
            id="security-findings-since"
            type="datetime-local"
            value={draft.since ?? ""}
            onChange={(e) => setDraft({ ...draft, since: e.target.value })}
          />
        </div>
        <div className="md:col-span-5 flex items-center gap-2 justify-end">
          {filter.account_id ? (
            <span className="mr-auto inline-flex items-center gap-1">
              <Badge variant="outline">
                {t("security.filter.account", { account: filter.accountName || filter.account_id })}
              </Badge>
              <Button
                type="button"
                size="icon-xs"
                variant="ghost"
                aria-label={t("security.filter.clearAccount")}
                onClick={() => onFilter({ ...filter, account_id: undefined, accountName: undefined })}
              >
                <X />
              </Button>
            </span>
          ) : null}
          <Button type="button" variant="outline" size="sm" onClick={() => onFilter({})}>{t("security.filter.clear")}</Button>
          <Button type="submit" size="sm">{t("security.filter.apply")}</Button>
        </div>
      </form>

      <ListBody loading={loading} error={error} emptyTitle={t("security.findings.emptyTitle")} empty={t("security.findings.empty")} count={items.length} onRetry={retry}>
        <div className="rounded border overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="bg-muted/50">
              <tr className="text-left">
                <th className="p-2 font-medium">{t("security.col.lastSeen")}</th>
                <th className="p-2 font-medium">{t("security.col.node")}</th>
                <th className="p-2 font-medium">{t("security.col.check")}</th>
                <th className="p-2 font-medium">{t("security.col.severity")}</th>
                <th className="p-2 font-medium">{t("security.col.message")}</th>
                <th className="p-2 font-medium">{t("security.col.attacker")}</th>
                <th className="p-2 font-medium">{t("security.col.account")}</th>
                <th className="p-2 font-medium text-right">{t("security.col.occurrences")}</th>
              </tr>
            </thead>
            <tbody>
              {items.map((f) => (
                <tr key={f.id} className="border-t align-top">
                  <td className="p-2 whitespace-nowrap text-muted-foreground">
                    <span title={formatDateTime(f.last_seen_at, true)}>{formatRelativeTime(f.last_seen_at)}</span>
                  </td>
                  <td className="p-2 font-mono text-xs">{f.node_hostname}</td>
                  <td className="p-2 font-mono text-xs">{f.check}</td>
                  <td className="p-2"><SeverityBadge severity={f.severity} /></td>
                  <td className="p-2">
                    <button type="button" className="text-left hover:underline" onClick={() => setSelected(f)}>
                      {f.message}
                    </button>
                  </td>
                  <td className="p-2">
                    {f.attacker ? (
                      <button
                        type="button"
                        className="font-mono text-xs hover:underline"
                        aria-label={t("security.findings.showAttacker", { attacker: f.attacker })}
                        onClick={() => onFilter({ ...filter, attacker: f.attacker })}
                      >
                        {f.attacker}
                      </button>
                    ) : "-"}
                  </td>
                  <td className="p-2 text-xs">
                    {f.account_id ? (
                      <button
                        type="button"
                        className="hover:underline"
                        aria-label={t("security.findings.showAccount", {
                          account: f.account_username || f.account_id,
                        })}
                        onClick={() =>
                          onFilter({ ...filter, account_id: f.account_id, accountName: f.account_username })
                        }
                      >
                        {f.account_username || f.account_id}
                      </button>
                    ) : (f.tenant_id || "-")}
                  </td>
                  <td className="p-2 text-right tabular-nums">{f.occurrences}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </ListBody>
      {!error || offset > 0 ? <Pager offset={offset} total={total} loading={loading} onOffset={setOffset} /> : null}

      <Sheet open={!!selected} onOpenChange={(open) => !open && setSelected(null)}>
        <SheetContent className="w-full sm:max-w-xl overflow-y-auto">
          {selected ? <FindingDetail finding={selected} /> : null}
        </SheetContent>
      </Sheet>
    </div>
  );
}

function FindingDetail({ finding: f }: { finding: SecurityFinding }) {
  const { t } = useTranslation();
  const fields: [string, ReactNode][] = [
    [t("security.col.severity"), <SeverityBadge severity={f.severity} />],
    [t("security.col.node"), f.node_hostname],
    [t("security.detail.reportedHost"), f.hostname],
    [t("security.detail.sourceIp"), f.source_ip],
    [t("security.col.attacker"), f.attacker],
    [t("security.col.account"), f.account_username || f.tenant_id],
    [t("security.detail.domain"), f.domain],
    [t("security.detail.mailbox"), f.mailbox],
    [t("security.detail.occurredAt"), formatDateTime(f.occurred_at, true)],
    [t("security.col.firstSeen"), formatDateTime(f.first_seen_at, true)],
    [t("security.col.lastSeen"), formatDateTime(f.last_seen_at, true)],
    [t("security.col.occurrences"), f.occurrences],
    [t("security.detail.remoteId"), f.remote_finding_id],
  ];
  return (
    <>
      <SheetHeader>
        <SheetTitle className="font-mono">{f.check}</SheetTitle>
        <SheetDescription>{f.message}</SheetDescription>
      </SheetHeader>
      <div className="px-4 pb-4 space-y-4 text-sm">
        <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1">
          {fields.map(([label, value]) =>
            value === undefined || value === "" ? null : (
              <Fragment key={label}>
                <dt className="text-muted-foreground">{label}</dt>
                <dd className="break-all">{value}</dd>
              </Fragment>
            ),
          )}
        </dl>
        {f.details ? (
          <section>
            <h3 className="font-medium mb-1">{t("security.detail.details")}</h3>
            <pre className="whitespace-pre-wrap break-words rounded bg-muted p-2 text-xs">{f.details}</pre>
          </section>
        ) : null}
        <section>
          <h3 className="font-medium mb-1">{t("security.detail.payload")}</h3>
          <pre data-payload className="overflow-x-auto rounded bg-muted p-2 text-xs">
            {JSON.stringify(f.payload, null, 2)}
          </pre>
        </section>
      </div>
    </>
  );
}

function AttackersTab({ onShowAttacker }: { onShowAttacker: (attacker: string) => void }) {
  const { t } = useTranslation();
  const [span, setSpan] = useState<Span>("24h");
  const [offset, setOffset] = useState(0);
  // since is computed per request, so a retry or a later page keeps the
  // window anchored to now.
  const { items, total, loading, error, retry } = usePagedList(
    () => security.attackers({
      since: new Date(Date.now() - WINDOWS[span]).toISOString(),
      limit: PAGE_SIZE,
      offset,
    }),
    `${span}:${offset}`,
  );

  return (
    <div>
      <div className="mb-4 max-w-xs space-y-1">
        <Label htmlFor="security-attackers-window">{t("security.attackers.window")}</Label>
        <Select value={span} onValueChange={(v) => { setSpan(v as Span); setOffset(0); }}>
          <SelectTrigger id="security-attackers-window"><SelectValue /></SelectTrigger>
          <SelectContent>
            {(Object.keys(WINDOWS) as Span[]).map((w) => (
              <SelectItem key={w} value={w}>{t(`security.attackers.${w}`)}</SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>

      <ListBody loading={loading} error={error} emptyTitle={t("security.attackers.emptyTitle")} empty={t("security.attackers.empty")} count={items.length} onRetry={retry}>
        <div className="rounded border overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="bg-muted/50">
              <tr className="text-left">
                <th className="p-2 font-medium">{t("security.col.attacker")}</th>
                <th className="p-2 font-medium text-right">{t("security.col.nodes")}</th>
                <th className="p-2 font-medium text-right">{t("security.col.findings")}</th>
                <th className="p-2 font-medium text-right">{t("security.col.occurrences")}</th>
                <th className="p-2 font-medium">{t("security.col.maxSeverity")}</th>
                <th className="p-2 font-medium">{t("security.col.firstSeen")}</th>
                <th className="p-2 font-medium">{t("security.col.lastSeen")}</th>
                <th className="p-2 font-medium">{t("security.col.checks")}</th>
              </tr>
            </thead>
            <tbody>
              {items.map((a) => (
                // The row takes the click; the attacker button inside gives
                // keyboard users the same target, and its click bubbles here.
                <tr
                  key={a.attacker}
                  className="border-t align-top cursor-pointer hover:bg-muted/40"
                  onClick={() => onShowAttacker(a.attacker)}
                >
                  <td className="p-2">
                    <button
                      type="button"
                      className="font-mono text-xs hover:underline"
                      aria-label={t("security.findings.showAttacker", { attacker: a.attacker })}
                    >
                      {a.attacker}
                    </button>
                  </td>
                  <td className="p-2 text-right tabular-nums">{a.node_count}</td>
                  <td className="p-2 text-right tabular-nums">{a.findings}</td>
                  <td className="p-2 text-right tabular-nums">{a.occurrences}</td>
                  <td className="p-2"><SeverityBadge severity={a.max_severity} /></td>
                  <td className="p-2 whitespace-nowrap text-muted-foreground">
                    <span title={formatDateTime(a.first_seen, true)}>{formatRelativeTime(a.first_seen)}</span>
                  </td>
                  <td className="p-2 whitespace-nowrap text-muted-foreground">
                    <span title={formatDateTime(a.last_seen, true)}>{formatRelativeTime(a.last_seen)}</span>
                  </td>
                  <td className="p-2 font-mono text-xs">{a.checks.join(", ")}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </ListBody>
      {!error || offset > 0 ? <Pager offset={offset} total={total} loading={loading} onOffset={setOffset} /> : null}
    </div>
  );
}

// The unban takes one address and lifts every block that covers it. A
// subnet's network address lies inside the subnet, so it stands in for the
// subnet row.
function unbanTarget(b: CSMBlock): string {
  return b.subnet ? b.address.split("/")[0] : b.address;
}

function blockSnapshot(blocks: CSMBlock[]): string {
  return JSON.stringify(blocks.map((b) => JSON.stringify([
    b.address, b.subnet, b.reason, b.source, b.blocked_at, b.expires_at,
  ])).sort());
}

function BlocksTab({ nodes }: { nodes: Node[] }) {
  const { t } = useTranslation();
  const [nodeId, setNodeId] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [data, setData] = useState<{ firewall_enabled: boolean; blocks: CSMBlock[] } | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [search, setSearch] = useState("");
  const [address, setAddress] = useState("");
  const [checking, setChecking] = useState(false);
  const [pending, setPending] = useState<{ nodeId: string; ip: string; covering: CSMBlock[] } | null>(null);
  const [confirmationChanged, setConfirmationChanged] = useState(false);
  const [unbanning, setUnbanning] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    if (!nodeId) return;
    let alive = true;
    setLoading(true);
    setError(null);
    security
      .blocks(nodeId)
      .then((r) => {
        if (alive) setData(r.data ?? null);
      })
      .catch((e) => {
        if (!alive) return;
        setData(null);
        setError(e);
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [nodeId, attempt]);

  const csmError = (e: unknown) => {
    switch (apiErrorCode(e)) {
      case "csm_not_enabled":
        return t("security.blocks.notEnabled");
      case "csm_unavailable":
        return t("security.blocks.unavailable");
      default:
        return errorMessage(e);
    }
  };

  const chooseNode = (id: string | undefined) => {
    setNodeId(id ?? "");
    setData(null);
    setError(null);
    setNotice(null);
    setSearch("");
  };

  const startUnban = async (ip: string) => {
    setNotice(null);
    setConfirmationChanged(false);
    setChecking(true);
    try {
      const r = await security.checkBlock(nodeId, ip);
      const checked = r.data?.ip ?? ip;
      const covering = r.data?.covering ?? [];
      if (covering.length === 0) {
        setNotice(t("security.blocks.notCovered", { ip: checked }));
      } else {
        setPending({ nodeId, ip: checked, covering });
      }
    } catch (e) {
      toast.error(csmError(e));
    } finally {
      setChecking(false);
    }
  };

  const confirmUnban = async () => {
    if (!pending) return;
    setUnbanning(true);
    try {
      // Blocks can change while the dialog is open or after a failed RPC.
      // A changed preview needs the operator's confirmation again.
      const check = await security.checkBlock(pending.nodeId, pending.ip);
      const covering = check.data?.covering ?? [];
      if (covering.length === 0) {
        setPending(null);
        setNotice(t("security.blocks.notCovered", { ip: pending.ip }));
        setAttempt((n) => n + 1);
        return;
      }
      if (blockSnapshot(covering) !== blockSnapshot(pending.covering)) {
        setPending({ ...pending, covering });
        setConfirmationChanged(true);
        return;
      }
      const r = await security.unban(pending.nodeId, pending.ip);
      const removed = r.data?.removed ?? [];
      setNotice(
        removed.length > 0
          ? t("security.blocks.removed", { ip: pending.ip, list: removed.map((b) => b.address).join(", ") })
          : t("security.blocks.removedNone", { ip: pending.ip }),
      );
      setPending(null);
      setAddress("");
      setAttempt((n) => n + 1);
    } catch (e) {
      toast.error(csmError(e));
    } finally {
      setUnbanning(false);
    }
  };

  const needle = search.trim().toLowerCase();
  const blocks = (data?.blocks ?? []).filter(
    (b) => !needle || [b.address, b.reason, b.source].some((s) => s.toLowerCase().includes(needle)),
  );
  const subnets = pending?.covering.filter((b) => b.subnet) ?? [];
  const nodeName = nodes.find((n) => n.id === (pending?.nodeId ?? nodeId))?.name ?? nodeId;

  return (
    <div className="space-y-4">
      <div className="max-w-xs">
        <NodeSelect
          id="security-blocks-node"
          nodes={nodes}
          value={nodeId}
          placeholder={t("security.blocks.chooseNode")}
          onChange={chooseNode}
          // A check or unban runs against the node it started on.
          disabled={checking || !!pending || unbanning}
        />
      </div>

      {!nodeId ? <EmptyState title={t("security.blocks.pickNodeTitle")} description={t("security.blocks.pickNode")} /> : null}
      {error ? (
        <ErrorBanner
          message={csmError(error)}
          onRetry={apiErrorCode(error) === "csm_not_enabled" ? undefined : () => setAttempt((n) => n + 1)}
        />
      ) : null}
      {nodeId && loading && !data ? <PageLoader /> : null}

      {data ? (
        <>
          {data.firewall_enabled ? (
            <div className="flex items-center gap-2 text-sm text-muted-foreground">
              <ShieldCheck className="h-4 w-4 text-emerald-600" />
              {t("security.blocks.firewallOn")}
            </div>
          ) : (
            <div className="flex items-start gap-2 rounded border border-amber-500/40 bg-amber-500/10 p-3 text-sm font-medium text-amber-800 dark:text-amber-200">
              <ShieldOff className="mt-0.5 h-4 w-4 shrink-0" />
              {t("security.blocks.firewallOff")}
            </div>
          )}

          {notice ? <div role="status" className="rounded border bg-muted/30 p-3 text-sm">{notice}</div> : null}

          <div className="flex flex-wrap items-end justify-between gap-3">
            <form
              className="flex items-end gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                const ip = address.trim();
                if (ip) void startUnban(ip);
              }}
            >
              <div className="space-y-1">
                <Label htmlFor="security-unban-address">{t("security.blocks.unbanAddress")}</Label>
                <Input
                  id="security-unban-address"
                  className="w-56 font-mono"
                  placeholder={t("security.blocks.unbanAddressPlaceholder")}
                  value={address}
                  onChange={(e) => setAddress(e.target.value)}
                />
              </div>
              <Button type="submit" variant="outline" disabled={checking || !address.trim()}>
                {t("security.blocks.unban")}
              </Button>
            </form>
            <div className="space-y-1">
              <Label htmlFor="security-blocks-filter">{t("security.blocks.filter")}</Label>
              <Input
                id="security-blocks-filter"
                className="w-64"
                placeholder={t("security.blocks.filterPlaceholder")}
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
            </div>
          </div>

          {data.blocks.length === 0 ? (
            <EmptyState title={t("security.blocks.emptyTitle")} description={t("security.blocks.empty")} />
          ) : blocks.length === 0 ? (
            <EmptyState title={t("security.blocks.noMatchTitle")} description={t("security.blocks.noMatch")} />
          ) : (
            <div className="rounded border overflow-x-auto">
              <table className="w-full text-sm">
                <thead className="bg-muted/50">
                  <tr className="text-left">
                    <th className="p-2 font-medium">{t("security.col.address")}</th>
                    <th className="p-2 font-medium">{t("security.col.type")}</th>
                    <th className="p-2 font-medium">{t("security.col.reason")}</th>
                    <th className="p-2 font-medium">{t("security.col.source")}</th>
                    <th className="p-2 font-medium">{t("security.col.blockedAt")}</th>
                    <th className="p-2 font-medium">{t("security.col.expires")}</th>
                    <th className="p-2 font-medium text-right"><span className="sr-only">{t("common.actions")}</span></th>
                  </tr>
                </thead>
                <tbody>
                  {blocks.map((b) => (
                    <tr key={b.address} className="border-t align-top">
                      <td className="p-2 font-mono text-xs">{b.address}</td>
                      <td className="p-2">
                        {b.subnet ? <Badge variant="outline">{t("security.blocks.subnet")}</Badge> : t("security.blocks.single")}
                      </td>
                      <td className="p-2 font-mono text-xs">{b.reason || "-"}</td>
                      <td className="p-2 font-mono text-xs">{b.source || "-"}</td>
                      <td className="p-2 whitespace-nowrap text-muted-foreground">
                        {b.blocked_at ? formatDateTime(b.blocked_at) : t("security.blocks.unknown")}
                      </td>
                      <td className="p-2 whitespace-nowrap">
                        {b.expires_at ? formatDateTime(b.expires_at) : t("security.blocks.permanent")}
                      </td>
                      <td className="p-2 text-right">
                        <Button
                          size="xs"
                          variant="outline"
                          disabled={checking}
                          aria-label={t("security.blocks.unbanRow", { address: b.address })}
                          onClick={() => void startUnban(unbanTarget(b))}
                        >
                          {t("security.blocks.unban")}
                        </Button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </>
      ) : null}

      <AlertDialog open={!!pending} onOpenChange={(open) => !open && !unbanning && setPending(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("security.blocks.confirmTitle", { ip: pending?.ip })}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("security.blocks.confirmDesc", { ip: pending?.ip, node: nodeName })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          {confirmationChanged ? (
            <p role="status" className="text-sm font-medium">{t("security.blocks.changed")}</p>
          ) : null}
          <ul className="space-y-1 text-sm">
            {pending?.covering.map((b) => (
              <li key={b.address} className="flex flex-wrap items-center gap-2">
                <span className="font-mono">{b.address}</span>
                {b.subnet ? <Badge variant="outline">{t("security.blocks.subnet")}</Badge> : null}
                <span className="text-muted-foreground">{b.reason}</span>
                <span className="text-muted-foreground">
                  {b.expires_at ? formatDateTime(b.expires_at) : t("security.blocks.permanent")}
                </span>
              </li>
            ))}
          </ul>
          {subnets.map((b) => (
            <p key={b.address} className="text-sm font-medium text-destructive">
              {t("security.blocks.subnetWarning", { subnet: b.address, ip: pending?.ip })}
            </p>
          ))}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={unbanning}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the node answers,
                so a failed unban can be retried from it. */}
            <AlertDialogAction
              variant="destructive"
              disabled={unbanning}
              onClick={(e) => {
                e.preventDefault();
                void confirmUnban();
              }}
            >
              {unbanning ? t("common.loading") : t("security.blocks.unban")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function VerdictsTab({ nodes }: { nodes: Node[] }) {
  const { t } = useTranslation();
  const [nodeId, setNodeId] = useState<string | undefined>();
  const [offset, setOffset] = useState(0);
  const params = { node_id: nodeId, limit: PAGE_SIZE, offset };
  const { items, total, loading, error, retry } = usePagedList(
    () => security.verdicts(params),
    JSON.stringify(params),
  );

  return (
    <div>
      <div className="mb-4 max-w-xs">
        <NodeSelect
          id="security-verdicts-node"
          nodes={nodes}
          value={nodeId}
          allowAny
          placeholder={t("security.anyNode")}
          onChange={(v) => { setNodeId(v); setOffset(0); }}
        />
      </div>

      <ListBody loading={loading} error={error} emptyTitle={t("security.verdicts.emptyTitle")} empty={t("security.verdicts.empty")} count={items.length} onRetry={retry}>
        <div className="rounded border overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="bg-muted/50">
              <tr className="text-left">
                <th className="p-2 font-medium">{t("security.col.time")}</th>
                <th className="p-2 font-medium">{t("security.col.node")}</th>
                <th className="p-2 font-medium">{t("security.col.ip")}</th>
                <th className="p-2 font-medium">{t("security.col.verdict")}</th>
                <th className="p-2 font-medium">{t("security.col.reason")}</th>
                <th className="p-2 font-medium">{t("security.col.note")}</th>
                <th className="p-2 font-medium">{t("security.col.source")}</th>
              </tr>
            </thead>
            <tbody>
              {items.map((v) => (
                <tr key={v.id} className="border-t align-top">
                  <td className="p-2 whitespace-nowrap text-muted-foreground">
                    <span title={formatDateTime(v.created_at, true)}>{formatRelativeTime(v.created_at)}</span>
                  </td>
                  <td className="p-2 font-mono text-xs">{v.node_hostname}</td>
                  <td className="p-2 font-mono text-xs">{v.ip}</td>
                  <td className="p-2">
                    {v.verdict === "block" ? (
                      <StatusBadge status="error" label={t("security.verdict.block")} />
                    ) : (
                      <StatusBadge status="success" label={t("security.verdict.allow")} />
                    )}
                  </td>
                  <td className="p-2 font-mono text-xs">{v.reason}</td>
                  <td className="p-2 text-sm">{v.note || "-"}</td>
                  <td className="p-2 font-mono text-xs">{v.source || "-"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </ListBody>
      {!error || offset > 0 ? <Pager offset={offset} total={total} loading={loading} onOffset={setOffset} /> : null}
    </div>
  );
}

/**
 * SecurityPage is the owner's view of CSM across the fleet: what each node
 * reported, the attackers behind it, each node's blocks and the verdict
 * callbacks the panel answered.
 */
export function SecurityPage() {
  const { t } = useTranslation();
  const [tab, setTab] = useState<Tab>("findings");
  const [nodes, setNodes] = useState<Node[]>([]);
  const [nodesError, setNodesError] = useState<string | null>(null);
  const [nodesAttempt, setNodesAttempt] = useState(0);
  // Kept here, not in the tab, so the attackers view can open findings
  // already filtered.
  const [findingsQuery, setFindingsQuery] = useState<{ filter: FindingsFilter; version: number }>({
    filter: {}, version: 0,
  });
  const applyFindingsFilter = (filter: FindingsFilter) =>
    setFindingsQuery(({ version }) => ({ filter, version: version + 1 }));

  useEffect(() => {
    const controller = new AbortController();
    setNodesError(null);
    const loadNodes = async () => {
      const all = await fetchAllPages(nodesApi.list, controller.signal);
      if (!controller.signal.aborted) setNodes(all);
    };
    void loadNodes().catch((e) => {
      if (!controller.signal.aborted) setNodesError(errorMessage(e));
    });
    return () => { controller.abort(); };
  }, [nodesAttempt]);

  const showAttacker = (attacker: string) => {
    applyFindingsFilter({ attacker });
    setTab("findings");
  };

  return (
    <div>
      <h2 className="text-2xl font-bold mb-1">{t("security.title")}</h2>
      <p className="text-sm text-muted-foreground mb-4">{t("security.intro")}</p>
      {nodesError ? (
        <ErrorBanner message={nodesError} onRetry={() => setNodesAttempt((n) => n + 1)} />
      ) : null}
      <Tabs value={tab} onValueChange={(v) => setTab(v as Tab)}>
        <TabsList>
          <TabsTrigger value="findings">{t("security.tab.findings")}</TabsTrigger>
          <TabsTrigger value="attackers">{t("security.tab.attackers")}</TabsTrigger>
          <TabsTrigger value="blocks">{t("security.tab.blocks")}</TabsTrigger>
          <TabsTrigger value="verdicts">{t("security.tab.verdicts")}</TabsTrigger>
        </TabsList>
        {/* Only the open tab is mounted, so only it fetches. Remounting
            findings on Apply or Clear also refreshes unchanged filters. */}
        <TabsContent value="findings">
          {tab === "findings" ? (
            <FindingsTab
              key={findingsQuery.version}
              nodes={nodes}
              filter={findingsQuery.filter}
              onFilter={applyFindingsFilter}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="attackers">
          {tab === "attackers" ? <AttackersTab onShowAttacker={showAttacker} /> : null}
        </TabsContent>
        <TabsContent value="blocks">
          {tab === "blocks" ? <BlocksTab nodes={nodes} /> : null}
        </TabsContent>
        <TabsContent value="verdicts">
          {tab === "verdicts" ? <VerdictsTab nodes={nodes} /> : null}
        </TabsContent>
      </Tabs>
    </div>
  );
}
