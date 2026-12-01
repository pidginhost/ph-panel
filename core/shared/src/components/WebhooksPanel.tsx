import { useCallback, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Switch } from "@phpanel/ui/components/switch";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { History, Pencil, Trash2 } from "lucide-react";
import { useLoadedList } from "../hooks/useLoadedList";
import type { WebhookDelivery, WebhookEndpoint } from "../lib/types";
import type { ApiResponse } from "../lib/types";
import { formatDateTime } from "../lib/format";
import { ErrorBanner } from "./ui/error-banner";
import { IconButton } from "./ui/icon-button";
import { PageLoader } from "./ui/page-loader";
import { StatusBadge } from "./ui/status-badge";

interface WebhookInput {
  name: string;
  url: string;
  secret?: string;
  event_types: string[];
  enabled?: boolean;
}

interface WebhooksAPI {
  events: () => Promise<ApiResponse<string[]>>;
  list: () => Promise<ApiResponse<WebhookEndpoint[]>>;
  create: (data: WebhookInput) => Promise<ApiResponse<WebhookEndpoint>>;
  update: (id: string, data: WebhookInput) => Promise<ApiResponse<WebhookEndpoint>>;
  delete: (id: string) => Promise<ApiResponse<unknown>>;
  deliveries: (id: string) => Promise<ApiResponse<WebhookDelivery[]>>;
}

const defaultEvents = ["account.created", "domain.created", "email.created"];

function errorMessage(err: unknown, fallback: string) {
  return err instanceof Error && err.message ? err.message : fallback;
}

export function WebhooksPanel({ title, api }: { title: string; api: WebhooksAPI }) {
  const { t } = useTranslation();
  const events = useLoadedList(api.events, t("webhooks.loadFailed"));
  const list = useLoadedList(api.list, t("webhooks.loadFailed"));
  const rows = list.items;
  const [selected, setSelected] = useState("");
  const [editing, setEditing] = useState<WebhookEndpoint | null>(null);
  const [name, setName] = useState("");
  const [url, setURL] = useState("");
  const [secret, setSecret] = useState("");
  const [eventTypes, setEventTypes] = useState(defaultEvents);
  const [enabled, setEnabled] = useState(true);
  const [saving, setSaving] = useState(false);
  const [toggling, setToggling] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<WebhookEndpoint | null>(null);
  const [deleting, setDeleting] = useState(false);

  const loadError = list.error || events.error;
  const selectedRow = rows.find((row) => row.id === selected);

  function toggleEvent(eventType: string) {
    setEventTypes((current) => {
      if (current.includes(eventType)) return current.filter((v) => v !== eventType);
      // "*" already covers every event, so it never sits next to a single one.
      return eventType === "*" ? ["*"] : [...current.filter((v) => v !== "*"), eventType];
    });
  }

  function startEdit(row: WebhookEndpoint) {
    setEditing(row);
    setName(row.name);
    setURL(row.url);
    setSecret("");
    setEventTypes(row.event_types);
    setEnabled(row.enabled);
  }

  function resetForm() {
    if (editing) {
      setEventTypes(defaultEvents);
      setEnabled(true);
    }
    setEditing(null);
    setName("");
    setURL("");
    setSecret("");
  }

  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (!name || !url || eventTypes.length === 0) return;
    setSaving(true);
    const data = { name, url, secret: secret || undefined, event_types: eventTypes, enabled };
    try {
      if (editing) await api.update(editing.id, data);
      else await api.create(data);
      resetForm();
      toast.success(t("webhooks.saved"));
      list.reload();
    } catch (err) {
      toast.error(errorMessage(err, t("webhooks.saveFailed")));
    } finally {
      setSaving(false);
    }
  }

  async function toggle(row: WebhookEndpoint) {
    setToggling(row.id);
    try {
      await api.update(row.id, { name: row.name, url: row.url, event_types: row.event_types, enabled: !row.enabled });
      toast.success(t(row.enabled ? "webhooks.pausedToast" : "webhooks.enabledToast", { name: row.name }));
      list.reload();
    } catch (err) {
      toast.error(errorMessage(err, t("webhooks.saveFailed")));
    } finally {
      setToggling("");
    }
  }

  async function remove() {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await api.delete(deleteTarget.id);
      toast.success(t("webhooks.deleted", { name: deleteTarget.name }));
      if (selected === deleteTarget.id) setSelected("");
      if (editing?.id === deleteTarget.id) resetForm();
      setDeleteTarget(null);
      list.reload();
    } catch (err) {
      toast.error(errorMessage(err, t("webhooks.deleteFailed")));
    } finally {
      setDeleting(false);
    }
  }

  const loadBanner = loadError && (
    <ErrorBanner
      message={loadError}
      onRetry={() => {
        events.reload();
        list.reload();
      }}
    />
  );

  // Without rows or event names there is nothing to keep on screen.
  if (loadError && (rows.length === 0 || events.items.length === 0)) {
    return (
      <div className="space-y-6">
        <h2 className="text-2xl font-bold">{title}</h2>
        {loadBanner}
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <h2 className="text-2xl font-bold">{title}</h2>
      {loadBanner}
      <Card>
        <CardHeader>
          <CardTitle className="text-base">
            {editing ? t("webhooks.editTitle", { name: editing.name }) : t("webhooks.newTitle")}
          </CardTitle>
        </CardHeader>
        <CardContent>
          <form onSubmit={save} className="grid gap-3 md:grid-cols-[1fr_2fr_1fr_auto] md:items-end">
            <div className="space-y-1">
              <Label htmlFor="webhook-name">{t("common.name")}</Label>
              <Input id="webhook-name" value={name} onChange={(e) => setName(e.target.value)} placeholder={t("webhooks.namePlaceholder")} />
            </div>
            <div className="space-y-1">
              <Label htmlFor="webhook-url">{t("webhooks.url")}</Label>
              <Input id="webhook-url" value={url} onChange={(e) => setURL(e.target.value)} placeholder="https://example.com/phpanel/webhook" />
            </div>
            <div className="space-y-1">
              <Label htmlFor="webhook-secret">{t("webhooks.secret")}</Label>
              <Input
                id="webhook-secret"
                value={secret}
                onChange={(e) => setSecret(e.target.value)}
                type="password"
                autoComplete="new-password"
                aria-describedby="webhook-secret-help"
              />
            </div>
            <div className="flex items-center gap-2 pb-2">
              <Checkbox id="webhook-enabled" checked={enabled} onCheckedChange={(checked) => setEnabled(Boolean(checked))} />
              <Label htmlFor="webhook-enabled">{t("common.enabled")}</Label>
            </div>
            <p id="webhook-secret-help" className="text-xs text-muted-foreground md:col-span-4">
              {t("webhooks.secretHelp")}
              {editing ? ` ${t("webhooks.secretKeepHelp")}` : ""}
            </p>
            <div className="space-y-1 md:col-span-3">
              <Label id="webhook-events-label">{t("webhooks.events")}</Label>
              <p className="text-xs text-muted-foreground">{t("webhooks.eventsHelp")}</p>
              <div role="group" aria-labelledby="webhook-events-label" className="flex flex-wrap gap-1 pt-1">
                {/* A stored event the panel no longer offers still gets a chip, so it can be removed. */}
                {[...events.items, ...eventTypes.filter((v) => !events.items.includes(v))].map((eventType) => {
                  const pressed = eventTypes.includes(eventType);
                  return (
                    <button
                      key={eventType}
                      type="button"
                      aria-pressed={pressed}
                      className={`text-xs rounded border px-2 py-1 ${pressed ? "border-primary bg-primary text-primary-foreground" : "hover:bg-accent"}`}
                      onClick={() => toggleEvent(eventType)}
                    >
                      {eventType === "*" ? t("webhooks.allEvents") : eventType}
                    </button>
                  );
                })}
              </div>
            </div>
            <div className="flex gap-2">
              {editing && (
                <Button type="button" variant="outline" onClick={resetForm} disabled={saving}>
                  {t("common.cancel")}
                </Button>
              )}
              <Button type="submit" disabled={saving || !name || !url || eventTypes.length === 0}>
                {saving ? t("common.saving") : editing ? t("common.save") : t("common.create")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">{t("webhooks.listTitle")}</CardTitle>
        </CardHeader>
        <CardContent>
          {list.loading && rows.length === 0 ? (
            <PageLoader label={t("common.loading")} />
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("common.name")}</TableHead>
                  <TableHead>{t("webhooks.url")}</TableHead>
                  <TableHead>{t("webhooks.events")}</TableHead>
                  <TableHead>{t("common.enabled")}</TableHead>
                  <TableHead className="w-28 text-right">{t("common.actions")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell className="font-medium">{row.name}</TableCell>
                    <TableCell className="font-mono text-xs">{row.url}</TableCell>
                    <TableCell className="max-w-72 truncate">{row.event_types.join(", ")}</TableCell>
                    <TableCell>
                      <Switch
                        checked={row.enabled}
                        disabled={toggling === row.id}
                        onCheckedChange={() => void toggle(row)}
                        aria-label={t("webhooks.toggleLabel", { name: row.name })}
                      />
                    </TableCell>
                    <TableCell>
                      <div className="flex justify-end gap-1">
                        <IconButton size="icon-sm" tooltip={t("webhooks.viewDeliveries", { name: row.name })} onClick={() => setSelected(row.id)}>
                          <History className="h-4 w-4" />
                        </IconButton>
                        <IconButton size="icon-sm" tooltip={t("webhooks.edit", { name: row.name })} onClick={() => startEdit(row)}>
                          <Pencil className="h-4 w-4" />
                        </IconButton>
                        <IconButton size="icon-sm" tooltip={t("webhooks.delete", { name: row.name })} onClick={() => setDeleteTarget(row)}>
                          <Trash2 className="h-4 w-4" />
                        </IconButton>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
                {rows.length === 0 && <TableRow><TableCell colSpan={5} className="text-center text-muted-foreground">{t("webhooks.empty")}</TableCell></TableRow>}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      {selectedRow && <DeliveriesCard key={selectedRow.id} endpoint={selectedRow} loadDeliveries={api.deliveries} />}

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("webhooks.deleteTitle", { name: deleteTarget?.name || "" })}</AlertDialogTitle>
            <AlertDialogDescription>{t("webhooks.deleteDesc", { url: deleteTarget?.url || "" })}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                // Keep the dialog open until the request ends, so a failure is not lost behind a closed dialog.
                e.preventDefault();
                void remove();
              }}
            >
              {deleting ? t("webhooks.deleting") : t("webhooks.deleteAction")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function DeliveriesCard({ endpoint, loadDeliveries }: { endpoint: WebhookEndpoint; loadDeliveries: WebhooksAPI["deliveries"] }) {
  const { t } = useTranslation();
  const load = useCallback(() => loadDeliveries(endpoint.id), [loadDeliveries, endpoint.id]);
  const deliveries = useLoadedList(load, t("webhooks.deliveriesLoadFailed"));

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between gap-2">
        <CardTitle className="text-base">{t("webhooks.deliveriesTitle", { name: endpoint.name })}</CardTitle>
        <Button variant="outline" size="sm" onClick={deliveries.reload} disabled={deliveries.loading}>
          {t("webhooks.deliveriesRefresh")}
        </Button>
      </CardHeader>
      <CardContent>
        {deliveries.error && <ErrorBanner message={deliveries.error} onRetry={deliveries.reload} />}
        {!deliveries.error && deliveries.loading && deliveries.items.length === 0 && <PageLoader label={t("common.loading")} />}
        {(deliveries.items.length > 0 || (!deliveries.error && !deliveries.loading)) && (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("webhooks.colWhen")}</TableHead>
                <TableHead>{t("webhooks.colEvent")}</TableHead>
                <TableHead>{t("common.status")}</TableHead>
                <TableHead>{t("webhooks.colAttempts")}</TableHead>
                <TableHead>{t("webhooks.colHttp")}</TableHead>
                <TableHead>{t("webhooks.colError")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {deliveries.items.map((row) => (
                <TableRow key={row.id}>
                  <TableCell className="whitespace-nowrap text-xs">{formatDateTime(row.created_at)}</TableCell>
                  <TableCell>{row.event_type}</TableCell>
                  <TableCell><StatusBadge status={row.status} /></TableCell>
                  <TableCell>{row.attempts}</TableCell>
                  <TableCell>{row.http_status || ""}</TableCell>
                  <TableCell className="text-xs text-muted-foreground">{row.error}</TableCell>
                </TableRow>
              ))}
              {deliveries.items.length === 0 && <TableRow><TableCell colSpan={6} className="text-center text-muted-foreground">{t("webhooks.deliveriesEmpty")}</TableCell></TableRow>}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  );
}
