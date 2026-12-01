import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Plus, Trash2 } from "lucide-react";
import type { EmailAccount, EmailFilter } from "@phpanel/core-shared/lib/types";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Button } from "@phpanel/ui/components/button";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";

const FIELD_OPTIONS: EmailFilter["field"][] = ["from", "to", "cc", "subject", "body"];
const OPERATOR_OPTIONS: EmailFilter["operator"][] = ["contains", "is"];
const ACTION_OPTIONS: EmailFilter["action"][] = ["fileinto", "redirect", "discard", "keep"];
// Matches maxMailboxFilters in the email filters handler.
const MAX_FILTERS = 25;

function newFilter(): EmailFilter {
  return { id: "", name: "", enabled: true, field: "subject", operator: "contains", value: "", action: "fileinto", destination: "" };
}

function needsDestination(action: EmailFilter["action"]) {
  return action === "fileinto" || action === "redirect";
}

interface FiltersEditorProps {
  email: EmailAccount;
  onSaved: () => void;
  onDirtyChange?: (dirty: boolean) => void;
  actions: (state: { saving: boolean }) => ReactNode;
}

// FiltersEditor edits one mailbox's filter rules. It starts from the
// mailbox as given and keeps its draft when the mailbox prop refreshes; a
// successful save becomes the new clean baseline.
export function FiltersEditor({ email, onSaved, onDirtyChange, actions }: FiltersEditorProps) {
  const { t } = useTranslation();
  const [initial, setInitial] = useState(() => JSON.stringify(email.filters || []));
  const [draft, setDraft] = useState<EmailFilter[]>(() => (email.filters || []).map((filter) => ({ ...filter })));
  const [saving, setSaving] = useState(false);

  const dirty = JSON.stringify(draft) !== initial;
  useEffect(() => { onDirtyChange?.(dirty); }, [dirty, onDirtyChange]);

  function updateFilter(index: number, patch: Partial<EmailFilter>) {
    setDraft((current) => current.map((filter, i) => (i === index ? { ...filter, ...patch } : filter)));
  }

  async function save(event: React.FormEvent) {
    event.preventDefault();
    setSaving(true);
    try {
      const filters = draft.map((filter) => ({
        ...filter,
        destination: needsDestination(filter.action) ? filter.destination || "" : "",
      }));
      await emailAccountsApi.updateFilters(email.id, filters);
      setInitial(JSON.stringify(draft));
      toast.success(t("emailPage.filtersSaved"));
      onSaved();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.filtersSaveFailed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <form className="space-y-3" onSubmit={(event) => void save(event)}>
      {draft.map((filter, index) => {
        const id = `mail-filter-${index}`;
        return (
          <div key={filter.id || index} className="rounded-md border p-3">
            <div className="mb-3 flex items-center justify-between gap-3">
              <div className="flex items-center gap-2">
                <Checkbox
                  id={`${id}-enabled`}
                  checked={filter.enabled}
                  onCheckedChange={(checked) => updateFilter(index, { enabled: Boolean(checked) })}
                />
                <Label htmlFor={`${id}-enabled`} className="text-sm">{t("emailPage.filterEnabled")}</Label>
              </div>
              <IconButton
                type="button"
                tooltip={t("common.delete")}
                aria-label={t("emailPage.deleteNamed", { label: filter.name.trim() || t("emailPage.filterNumbered", { number: index + 1 }) })}
                onClick={() => setDraft((current) => current.filter((_, i) => i !== index))}
              >
                <Trash2 className="h-3.5 w-3.5" />
              </IconButton>
            </div>
            <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor={`${id}-name`}>{t("emailPage.filterName")}</Label>
                <Input
                  id={`${id}-name`}
                  value={filter.name}
                  onChange={(event) => updateFilter(index, { name: event.target.value })}
                  placeholder={t("emailPage.filterNamePlaceholder")}
                  maxLength={80}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor={`${id}-field`}>{t("emailPage.filterField")}</Label>
                <Select value={filter.field} onValueChange={(value) => updateFilter(index, { field: value as EmailFilter["field"] })}>
                  <SelectTrigger id={`${id}-field`} className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    {FIELD_OPTIONS.map((option) => (
                      <SelectItem key={option} value={option}>{t(`emailPage.filterField.${option}`)}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor={`${id}-operator`}>{t("emailPage.filterOperator")}</Label>
                <Select value={filter.operator} onValueChange={(value) => updateFilter(index, { operator: value as EmailFilter["operator"] })}>
                  <SelectTrigger id={`${id}-operator`} className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    {OPERATOR_OPTIONS.map((option) => (
                      <SelectItem key={option} value={option}>{t(`emailPage.filterOperator.${option}`)}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor={`${id}-value`}>{t("emailPage.filterValue")}</Label>
                <Input
                  id={`${id}-value`}
                  value={filter.value}
                  onChange={(event) => updateFilter(index, { value: event.target.value })}
                  maxLength={255}
                  required
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor={`${id}-action`}>{t("emailPage.filterAction")}</Label>
                <Select value={filter.action} onValueChange={(value) => updateFilter(index, { action: value as EmailFilter["action"] })}>
                  <SelectTrigger id={`${id}-action`} className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    {ACTION_OPTIONS.map((option) => (
                      <SelectItem key={option} value={option}>{t(`emailPage.filterAction.${option}`)}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor={`${id}-destination`}>{t("emailPage.filterDestination")}</Label>
                <Input
                  id={`${id}-destination`}
                  type={filter.action === "redirect" ? "email" : "text"}
                  value={filter.destination || ""}
                  disabled={!needsDestination(filter.action)}
                  required={needsDestination(filter.action)}
                  maxLength={255}
                  onChange={(event) => updateFilter(index, { destination: event.target.value })}
                  placeholder={filter.action === "redirect" ? t("emailPage.addressPlaceholder") : t("emailPage.filterFolderPlaceholder")}
                />
              </div>
            </div>
          </div>
        );
      })}
      {draft.length === 0 && <EmptyState title={t("emailPage.noFilters")} />}
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={draft.length >= MAX_FILTERS}
        onClick={() => setDraft((current) => [...current, newFilter()])}
      >
        <Plus className="mr-1 h-3.5 w-3.5" aria-hidden />
        {t("emailPage.addFilter")}
      </Button>
      {draft.length >= MAX_FILTERS && (
        <p className="text-xs text-muted-foreground">{t("emailPage.filterLimit", { max: MAX_FILTERS })}</p>
      )}
      {actions({ saving })}
    </form>
  );
}
