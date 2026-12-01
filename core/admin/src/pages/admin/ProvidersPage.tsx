import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { providers as providersApi, type Provider, type ProviderCreateInput } from "../../lib/api/admin";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Badge } from "@phpanel/ui/components/badge";
import { Card, CardContent } from "@phpanel/ui/components/card";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@phpanel/ui/components/dialog";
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
import { Plus, Trash2, Cloud, ServerCog } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";

// PROVIDER_TYPES is the operator-facing label table. The backend
// exposes the canonical slug ("pidginhost") in Provider.type; this
// adds a friendly label, an icon hint, and the credential-form
// shape the SPA renders for that type. New providers land here.
const PROVIDER_TYPES = [
  {
    slug: "pidginhost",
    label: "PidginHost",
    descriptionKey: "providers.typeDescription.pidginhost",
    docsURL: "https://www.pidginhost.com/developers-docs/",
  },
] as const;

/** Display name of a provider type; an unknown type is shown as stored. */
export function providerTypeLabel(slug: string): string {
  return PROVIDER_TYPES.find((p) => p.slug === slug)?.label ?? slug;
}

export function ProvidersPage() {
  const { t } = useTranslation();
  const [list, setList] = useState<Provider[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<Provider | null>(null);
  // The dialog still shows its title while it animates closed, so keep the last target for it.
  const [shownDelete, setShownDelete] = useState(deleteTarget);
  if (deleteTarget && deleteTarget !== shownDelete) setShownDelete(deleteTarget);
  const [deleting, setDeleting] = useState(false);

  async function refresh() {
    try {
      const r = await providersApi.list();
      setList(r.data || []);
      setLoadError(null);
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : "");
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void refresh();
  }, []);

  async function handleDelete() {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await providersApi.delete(deleteTarget.id);
      setList((prev) => prev.filter((p) => p.id !== deleteTarget.id));
      toast.success(t("providers.deleted"));
      setDeleteTarget(null);
    } catch (err) {
      // The dialog stays open so the delete can be retried from it.
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setDeleting(false);
    }
  }

  const columns: ColumnDef<DataTableFeatures, Provider>[] = [
    {
      accessorKey: "name",
      header: ({ column }) => <ColumnHeader column={column} title={t("common.name")} />,
      cell: ({ row }) => <span className="font-medium">{row.getValue("name") as string}</span>,
    },
    {
      accessorKey: "type",
      header: t("common.type"),
      cell: ({ row }) => <span className="text-sm">{providerTypeLabel(row.getValue("type") as string)}</span>,
    },
    {
      id: "capabilities",
      header: t("providers.capabilities"),
      cell: ({ row }) => {
        const c = row.original.capabilities || {};
        const tags = [
          c.set_rdns && "providers.capability.rdns",
          c.list_sizes && "providers.capability.sizes",
          c.list_images && "providers.capability.images",
          c.list_regions && "providers.capability.regions",
        ].filter(Boolean) as string[];
        if (!tags.length) return <span className="text-xs text-muted-foreground">{NO_VALUE}</span>;
        return (
          <div className="flex gap-1 flex-wrap">
            {tags.map((key) => (
              <Badge key={key} variant="secondary" className="text-xs">{t(key)}</Badge>
            ))}
          </div>
        );
      },
      enableSorting: false,
    },
    {
      accessorKey: "enabled",
      header: t("common.status"),
      cell: ({ row }) => (
        <StatusBadge
          status={row.original.enabled ? "active" : "disabled"}
          label={row.original.enabled ? t("common.enabled") : t("common.disabled")}
          className="text-xs"
        />
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex gap-1 justify-end">
          <IconButton tooltip={t("providers.launchNode")} asChild>
            <Link to={`/providers/${row.original.id}/launch`}>
              <ServerCog className="h-3.5 w-3.5" />
            </Link>
          </IconButton>
          <IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget(row.original)}>
            <Trash2 className="h-3.5 w-3.5" />
          </IconButton>
        </div>
      ),
      enableSorting: false,
    },
  ];

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <div>
          <h2 className="text-2xl font-bold">{t("providers.title")}</h2>
          <p className="text-sm text-muted-foreground mt-1">
            {t("providers.subtitle")}
          </p>
        </div>
        <Button size="sm" onClick={() => setAdding(true)}>
          <Plus className="h-4 w-4 mr-1" />
          {t("providers.add")}
        </Button>
      </div>

      {loading ? (
        <PageLoader />
      ) : loadError !== null ? (
        <ErrorBanner
          message={loadError ? `${t("providers.loadFailed")}: ${loadError}` : t("providers.loadFailed")}
          onRetry={() => {
            setLoading(true);
            void refresh();
          }}
        />
      ) : list.length === 0 ? (
        <EmptyState
          icon={Cloud}
          title={t("providers.emptyTitle")}
          description={t("providers.emptyDescription")}
          action={
            <Button onClick={() => setAdding(true)}>
              <Plus className="h-4 w-4 mr-1" />
              {t("providers.add")}
            </Button>
          }
        />
      ) : (
        <DataTable
          columns={columns}
          data={list}
          searchKey="name"
          searchPlaceholder={t("common.name")}
        />
      )}

      <AddProviderDialog
        open={adding}
        onOpenChange={setAdding}
        onCreated={() => {
          setAdding(false);
          void refresh();
        }}
      />

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t("providers.deleteTitle", { name: shownDelete?.name })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t("providers.deleteDescription")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the request ends. */}
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                e.preventDefault();
                void handleDelete();
              }}
            >
              {t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function AddProviderDialog({
  open,
  onOpenChange,
  onCreated,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCreated: () => void;
}) {
  const { t } = useTranslation();
  const [type, setType] = useState<string>(PROVIDER_TYPES[0].slug);
  const [name, setName] = useState("");
  const [apiToken, setApiToken] = useState("");
  const [baseURL, setBaseURL] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setError(null);
    const body: ProviderCreateInput = {
      type, name, enabled: true,
    };
    if (type === "pidginhost") {
      if (!apiToken) {
        setError(t("providers.apiTokenRequired"));
        return;
      }
      body.pidginhost = { api_token: apiToken, base_url: baseURL || undefined };
    }
    setBusy(true);
    try {
      await providersApi.create(body);
      toast.success(t("providers.created"));
      // Reset form for the next add.
      setName("");
      setApiToken("");
      setBaseURL("");
      onCreated();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  const meta = PROVIDER_TYPES.find((p) => p.slug === type);

  // Stays open while the request runs; a refusal is not shown again on the next open.
  function changeOpen(next: boolean) {
    if (busy) return;
    if (!next) setError(null);
    onOpenChange(next);
  }

  return (
    <Dialog open={open} onOpenChange={changeOpen}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("providers.addTitle")}</DialogTitle>
          <DialogDescription>
            {t("providers.addDescription")}
          </DialogDescription>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submit}>
          <div className="space-y-1.5">
            <Label htmlFor="prov-type">{t("common.type")}</Label>
            <Select value={type} onValueChange={setType}>
              <SelectTrigger id="prov-type" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {PROVIDER_TYPES.map((p) => (
                  <SelectItem key={p.slug} value={p.slug}>{p.label}</SelectItem>
                ))}
              </SelectContent>
            </Select>
            {meta && (
              <p className="text-xs text-muted-foreground">
                {t(meta.descriptionKey)}{" "}
                <a href={meta.docsURL} target="_blank" rel="noopener noreferrer" className="underline">
                  {t("providers.docs")}
                </a>
              </p>
            )}
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="prov-name">{t("providers.nameLabel")}</Label>
            <Input
              id="prov-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="main"
              required
            />
            <p className="text-xs text-muted-foreground">
              {t("providers.nameHint")}
            </p>
          </div>

          {type === "pidginhost" && (
            <>
              <div className="space-y-1.5">
                <Label htmlFor="prov-token">{t("providers.apiToken")}</Label>
                <Input
                  id="prov-token"
                  type="password"
                  value={apiToken}
                  onChange={(e) => setApiToken(e.target.value)}
                  required
                  autoComplete="off"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="prov-base">
                  {t("providers.baseURL")}
                </Label>
                <Input
                  id="prov-base"
                  value={baseURL}
                  onChange={(e) => setBaseURL(e.target.value)}
                  placeholder="https://www.pidginhost.com"
                />
              </div>
            </>
          )}

          {error && (
            <Card role="alert" className="border-destructive bg-destructive/10">
              <CardContent className="pt-4 text-sm text-destructive">{error}</CardContent>
            </Card>
          )}

          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => changeOpen(false)} disabled={busy}>
              {t("common.cancel")}
            </Button>
            <Button type="submit" disabled={busy}>
              {busy ? t("providers.adding") : t("providers.add")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
