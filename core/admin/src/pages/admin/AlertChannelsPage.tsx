import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router";
import { alertChannels as channelsApi } from "../../lib/api/admin";
import type { AlertChannelEntry, AlertChannelFormat, AlertChannelInput } from "../../lib/api/admin";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Switch } from "@phpanel/ui/components/switch";
import { Badge } from "@phpanel/ui/components/badge";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@phpanel/ui/components/select";
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { toast } from "sonner";
import { Plus, Trash2, Pencil, Send, ArrowLeft, Loader2 } from "lucide-react";

const emptyForm: AlertChannelInput = {
  name: "",
  kind: "webhook",
  enabled: true,
  min_severity: "warn",
  config: { url: "", secret: "", format: "" },
};

// Radix Select items cannot carry an empty value, so the generic format
// travels as "json" inside the form only.
const formatOptionValue = (format: AlertChannelFormat | undefined) => (format === "slack" ? "slack" : "json");
const formatFromOption = (value: string): AlertChannelFormat => (value === "slack" ? "slack" : "");

export function AlertChannelsPage() {
  const { t } = useTranslation();
  const { items: rows, loading, error, reload } = useLoadedList(channelsApi.list, t("common.loadFailed"));
  const [editing, setEditing] = useState<AlertChannelEntry | null>(null);
  const [form, setForm] = useState<AlertChannelInput>(emptyForm);
  const [saving, setSaving] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<AlertChannelEntry | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [showForm, setShowForm] = useState(false);
  const [testingId, setTestingId] = useState<string | null>(null);

  const startCreate = () => {
    setEditing(null);
    setForm({ ...emptyForm, config: { url: "", secret: "", format: "" } });
    setShowForm(true);
  };

  const startEdit = (c: AlertChannelEntry) => {
    setEditing(c);
    setForm({
      name: c.name, kind: c.kind, enabled: c.enabled, min_severity: c.min_severity,
      // The secret stays blank: the backend keeps the stored one when none is sent.
      config: { url: c.url || "", secret: "", format: c.format || "" },
    });
    setShowForm(true);
  };

  const submit = async () => {
    if (!form.name.trim()) {
      toast.error(t("alertChannels.nameRequired"));
      return;
    }
    if (!form.config.url.trim()) {
      toast.error(t("alertChannels.urlRequired"));
      return;
    }
    setSaving(true);
    try {
      if (editing) {
        // PATCH semantics: when secret is empty, the backend keeps the
        // existing one. The URL and format are always sent.
        const format = form.config.format || "";
        await channelsApi.update(editing.id, {
          name: form.name, enabled: form.enabled, min_severity: form.min_severity,
          config: form.config.secret
            ? { url: form.config.url, secret: form.config.secret, format }
            : { url: form.config.url, format },
        });
      } else {
        await channelsApi.create(form);
      }
      toast.success(t("alertChannels.saved"));
      setShowForm(false);
      reload();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("alertChannels.saveFailed"));
    } finally {
      setSaving(false);
    }
  };

  const onTest = async (c: AlertChannelEntry) => {
    setTestingId(c.id);
    try {
      const res = await channelsApi.test(c.id);
      const status = res.data?.status;
      const reason = res.data?.error || res.data?.http_status;
      if (status === "sent") {
        toast.success(t("alertChannels.testSent"));
      } else {
        toast.error(reason ? t("alertChannels.testFailed", { error: reason }) : t("alertChannels.testNotSent"));
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("alertChannels.testNotSent"));
    } finally {
      setTestingId(null);
    }
  };

  const onDelete = async () => {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await channelsApi.delete(deleteTarget.id);
      toast.success(t("alertChannels.deleted"));
      setDeleteTarget(null);
      reload();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("alertChannels.deleteFailed"));
    } finally {
      setDeleting(false);
    }
  };

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <div className="flex items-center gap-2">
          <Button asChild size="sm" variant="ghost">
            <Link to="/fleet/alerts"><ArrowLeft className="h-4 w-4 mr-1" />{t("alertChannels.back")}</Link>
          </Button>
          <h2 className="text-2xl font-bold">{t("alertChannels.title")}</h2>
        </div>
        <Button size="sm" onClick={startCreate}>
          <Plus className="h-4 w-4 mr-1" />{t("alertChannels.new")}
        </Button>
      </div>

      <p className="text-sm text-muted-foreground mb-4">{t("alertChannels.intro")}</p>

      {error && <ErrorBanner message={error} onRetry={reload} />}
      {error && rows.length === 0 ? null : loading && rows.length === 0 ? (
        <PageLoader />
      ) : rows.length === 0 ? (
        <EmptyState title={t("alertChannels.emptyTitle")} description={t("alertChannels.emptyDescription")} />
      ) : (
        <div className="rounded border overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="bg-muted/50">
              <tr className="text-left">
                <th className="p-2 font-medium">{t("alertChannels.col.name")}</th>
                <th className="p-2 font-medium">{t("alertChannels.col.kind")}</th>
                <th className="p-2 font-medium">{t("alertChannels.col.url")}</th>
                <th className="p-2 font-medium">{t("alertChannels.col.minSeverity")}</th>
                <th className="p-2 font-medium">{t("alertChannels.col.enabled")}</th>
                <th className="p-2 font-medium">{t("alertChannels.col.signed")}</th>
                <th className="p-2 font-medium text-right">{t("alertChannels.col.actions")}</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((c) => (
                <tr key={c.id} className="border-t align-top">
                  <td className="p-2 font-medium">{c.name}</td>
                  <td className="p-2"><Badge variant="secondary">{c.format === "slack" ? t("alertChannels.formatSlack") : t("alertChannels.kindWebhook")}</Badge></td>
                  <td className="p-2 font-mono text-xs break-all">{c.url}</td>
                  <td className="p-2">{t(`alerts.severity.${c.min_severity}`)}</td>
                  <td className="p-2">{c.enabled ? t("common.yes") : t("common.no")}</td>
                  <td className="p-2">{c.secret_set ? t("alertChannels.signed") : t("alertChannels.unsigned")}</td>
                  <td className="p-2 text-right">
                    <div className="inline-flex gap-1 justify-end">
                      <IconButton
                        tooltip={t("alertChannels.testTooltip")}
                        disabled={testingId !== null}
                        onClick={() => onTest(c)}
                      >
                        {testingId === c.id
                          ? <Loader2 className="h-3.5 w-3.5 animate-spin" />
                          : <Send className="h-3.5 w-3.5" />}
                      </IconButton>
                      <IconButton tooltip={t("alertChannels.editTooltip")} onClick={() => startEdit(c)}>
                        <Pencil className="h-3.5 w-3.5" />
                      </IconButton>
                      <IconButton tooltip={t("alertChannels.deleteTooltip")} onClick={() => setDeleteTarget(c)}>
                        <Trash2 className="h-3.5 w-3.5" />
                      </IconButton>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <AlertDialog open={showForm} onOpenChange={(o) => !o && setShowForm(false)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {editing ? t("alertChannels.editTitle") : t("alertChannels.newTitle")}
            </AlertDialogTitle>
            <AlertDialogDescription>{t("alertChannels.formDesc")}</AlertDialogDescription>
          </AlertDialogHeader>
          <div className="grid gap-3 py-2">
            <div className="grid gap-1 text-sm">
              <label htmlFor="alert-channel-name" className="text-muted-foreground">{t("alertChannels.name")}</label>
              <Input id="alert-channel-name" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
            </div>
            <div className="grid gap-1 text-sm">
              <label htmlFor="alert-channel-url" className="text-muted-foreground">{t("alertChannels.url")}</label>
              <Input
                id="alert-channel-url"
                value={form.config.url}
                onChange={(e) => setForm({ ...form, config: { ...form.config, url: e.target.value } })}
                placeholder={t("alertChannels.urlPlaceholder")}
              />
            </div>
            <div className="grid gap-1 text-sm">
              <label htmlFor="alert-channel-format" className="text-muted-foreground">{t("alertChannels.format")}</label>
              <Select
                value={formatOptionValue(form.config.format)}
                onValueChange={(v) => setForm({ ...form, config: { ...form.config, format: formatFromOption(v) } })}
              >
                <SelectTrigger id="alert-channel-format" aria-describedby="alert-channel-format-hint"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="json">{t("alertChannels.formatJSON")}</SelectItem>
                  <SelectItem value="slack">{t("alertChannels.formatSlack")}</SelectItem>
                </SelectContent>
              </Select>
              <span id="alert-channel-format-hint" className="text-xs text-muted-foreground">{t("alertChannels.formatHint")}</span>
            </div>
            <div className="grid gap-1 text-sm">
              <label htmlFor="alert-channel-secret" className="text-muted-foreground">
                {editing ? t("alertChannels.secretEditLabel") : t("alertChannels.secretLabel")}
              </label>
              <Input
                id="alert-channel-secret"
                type="password"
                value={form.config.secret || ""}
                onChange={(e) => setForm({ ...form, config: { ...form.config, secret: e.target.value } })}
                placeholder={editing ? t("alertChannels.secretEditPlaceholder") : ""}
                aria-describedby="alert-channel-secret-hint"
              />
              <span id="alert-channel-secret-hint" className="text-xs text-muted-foreground">{t("alertChannels.secretHint")}</span>
            </div>
            <div className="grid gap-1 text-sm">
              <label htmlFor="alert-channel-severity" className="text-muted-foreground">{t("alertChannels.minSeverity")}</label>
              <Select value={form.min_severity} onValueChange={(v) => setForm({ ...form, min_severity: v as "warn" | "error" })}>
                <SelectTrigger id="alert-channel-severity"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="warn">{t("alertChannels.minWarnDesc")}</SelectItem>
                  <SelectItem value="error">{t("alertChannels.minErrorDesc")}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="flex items-center gap-2 text-sm">
              <Switch id="alert-channel-enabled" checked={form.enabled} onCheckedChange={(v) => setForm({ ...form, enabled: v })} />
              <label htmlFor="alert-channel-enabled">{t("alertChannels.enabled")}</label>
            </div>
          </div>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={saving}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the form open, so a rejected save loses nothing typed. */}
            <AlertDialogAction
              disabled={saving}
              onClick={(e) => {
                e.preventDefault();
                void submit();
              }}
            >
              {saving ? t("common.saving") : t("common.save")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!deleteTarget} onOpenChange={(o) => !o && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("alertChannels.deleteTitle")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("alertChannels.deleteDesc", { name: deleteTarget?.name || "" })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers, so a failed delete can be retried from it. */}
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                e.preventDefault();
                void onDelete();
              }}
            >
              {deleting ? t("common.loading") : t("alertChannels.deleteAction")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
