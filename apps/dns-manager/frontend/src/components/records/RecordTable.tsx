import { useState, useMemo } from "react";
import { useTranslation } from "react-i18next";
import { useDNSStore } from "../../stores/dns.store";
import { useConnectionStore } from "../../stores/connection.store";
import { useUiStore } from "../../stores/ui.store";
import { getDNSAPI } from "../../lib/client";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Badge } from "@phpanel/ui/components/badge";
import { ScrollArea } from "@phpanel/ui/components/scroll-area";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Pencil, Trash2, Shield, Plus, Search, Check, X, Loader2 } from "lucide-react";
import { toast } from "sonner";
import type { DNSRecord, RecordInput } from "../../lib/types";

const typeBadgeColors: Record<string, string> = {
  A: "bg-blue-100 text-blue-700 dark:bg-blue-900 dark:text-blue-300",
  AAAA: "bg-blue-100 text-blue-600 dark:bg-blue-900 dark:text-blue-400",
  CNAME: "bg-green-100 text-green-700 dark:bg-green-900 dark:text-green-300",
  MX: "bg-orange-100 text-orange-700 dark:bg-orange-900 dark:text-orange-300",
  TXT: "bg-purple-100 text-purple-700 dark:bg-purple-900 dark:text-purple-300",
  NS: "bg-yellow-100 text-yellow-700 dark:bg-yellow-900 dark:text-yellow-300",
  SRV: "bg-pink-100 text-pink-700 dark:bg-pink-900 dark:text-pink-300",
  CAA: "bg-red-100 text-red-700 dark:bg-red-900 dark:text-red-300",
  SOA: "bg-gray-100 text-gray-700 dark:bg-gray-800 dark:text-gray-300",
};

const RECORD_TYPES = ["A", "AAAA", "CNAME", "MX", "TXT", "NS", "SRV", "CAA"];

const TTL_OPTIONS = [
  { value: "1", label: "Auto" },
  { value: "60", label: "1 min" },
  { value: "300", label: "5 min" },
  { value: "600", label: "10 min" },
  { value: "1800", label: "30 min" },
  { value: "3600", label: "1 hour" },
  { value: "7200", label: "2 hours" },
  { value: "18000", label: "5 hours" },
  { value: "43200", label: "12 hours" },
  { value: "86400", label: "1 day" },
];

function formatTTL(ttl: number): string {
  if (ttl === 1) return "Auto";
  if (ttl < 60) return `${ttl}s`;
  if (ttl < 3600) return `${Math.floor(ttl / 60)}m`;
  if (ttl < 86400) return `${Math.floor(ttl / 3600)}h`;
  return `${Math.floor(ttl / 86400)}d`;
}

const emptyForm: RecordInput = {
  type: "A",
  name: "",
  content: "",
  ttl: 1,
  priority: 0,
  proxied: false,
  comment: "",
};

export function RecordTable() {
  const { t } = useTranslation();
  const records = useDNSStore((s) => s.records);
  const selectedZone = useDNSStore((s) => s.selectedZone);
  const fetchRecords = useDNSStore((s) => s.fetchRecords);
  const providerName = useConnectionStore((s) => s.providerName);
  const openDialog = useUiStore((s) => s.openDialog);

  const [search, setSearch] = useState("");
  const [isAdding, setIsAdding] = useState(false);
  const [addForm, setAddForm] = useState<RecordInput>({ ...emptyForm });
  const [saving, setSaving] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [editForm, setEditForm] = useState<RecordInput>({ ...emptyForm });
  const [editSaving, setEditSaving] = useState(false);

  const isCloudflare = providerName === "cloudflare";
  const hasPriority = (type: string) => type === "MX" || type === "SRV";

  const filtered = useMemo(() => {
    if (!search) return records;
    const q = search.toLowerCase();
    return records.filter(
      (r) =>
        r.name.toLowerCase().includes(q) ||
        r.content.toLowerCase().includes(q) ||
        r.type.toLowerCase().includes(q),
    );
  }, [records, search]);

  async function handleAdd() {
    if (!selectedZone || !addForm.name || !addForm.content) return;
    setSaving(true);
    try {
      await getDNSAPI().createRecord(selectedZone.id, addForm);
      await fetchRecords(selectedZone.id);
      setIsAdding(false);
      setAddForm({ ...emptyForm });
      toast.success(t("recordAdded"));
    } catch (err) {
      toast.error(`${err}`);
    } finally {
      setSaving(false);
    }
  }

  function startEdit(record: DNSRecord) {
    setEditingId(record.id);
    setEditForm({
      type: record.type,
      name: record.name,
      content: record.content,
      ttl: record.ttl,
      priority: record.priority,
      proxied: record.proxied,
      comment: record.comment,
    });
  }

  async function handleEditSave() {
    if (!selectedZone || !editingId) return;
    setEditSaving(true);
    try {
      await getDNSAPI().updateRecord(selectedZone.id, editingId, editForm);
      await fetchRecords(selectedZone.id);
      setEditingId(null);
      toast.success(t("recordUpdated"));
    } catch (err) {
      toast.error(`${err}`);
    } finally {
      setEditSaving(false);
    }
  }

  const colSpan = isCloudflare ? 7 : 6;

  return (
    <div className="flex flex-col h-full">
      {/* Search + Add record bar */}
      <div className="flex items-center gap-2 px-3 py-2 border-b shrink-0">
        <div className="relative flex-1">
          <Search className="absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-muted-foreground" />
          <Input
            className="pl-8 h-8 text-sm"
            placeholder={t("searchRecords")}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>
        <Button
          size="sm"
          className="h-8 gap-1"
          onClick={() => { setIsAdding(!isAdding); setAddForm({ ...emptyForm }); }}
        >
          <Plus className="h-3.5 w-3.5" />
          {t("addRecord")}
        </Button>
      </div>

      {/* Table */}
      <ScrollArea className="flex-1">
        <table className="w-full text-sm">
          <thead className="sticky top-0 bg-muted/50 border-b z-10">
            <tr>
              <th className="text-left px-3 py-2 font-medium w-24">{t("type")}</th>
              <th className="text-left px-3 py-2 font-medium">{t("name")}</th>
              <th className="text-left px-3 py-2 font-medium">{t("content")}</th>
              <th className="text-left px-3 py-2 font-medium w-20">{t("ttl")}</th>
              <th className="text-left px-3 py-2 font-medium w-16">{t("priority")}</th>
              {isCloudflare && (
                <th className="text-center px-3 py-2 font-medium w-16">{t("proxied")}</th>
              )}
              <th className="text-right px-3 py-2 font-medium w-20">{t("actions")}</th>
            </tr>
          </thead>
          <tbody>
            {/* Inline add row */}
            {isAdding && (
              <tr className="border-b bg-green-50 dark:bg-green-950/20">
                <td className="px-3 py-1.5">
                  <Select value={addForm.type} onValueChange={(v) => setAddForm((f) => ({ ...f, type: v }))}>
                    <SelectTrigger className="h-7 text-xs w-20">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {RECORD_TYPES.map((t) => (
                        <SelectItem key={t} value={t}>{t}</SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </td>
                <td className="px-3 py-1.5">
                  <Input
                    className="h-7 text-xs"
                    value={addForm.name}
                    onChange={(e) => setAddForm((f) => ({ ...f, name: e.target.value }))}
                    placeholder={t("namePlaceholder")}
                    autoFocus
                  />
                </td>
                <td className="px-3 py-1.5">
                  <Input
                    className="h-7 text-xs"
                    value={addForm.content}
                    onChange={(e) => setAddForm((f) => ({ ...f, content: e.target.value }))}
                    placeholder={contentPlaceholder(addForm.type)}
                  />
                </td>
                <td className="px-3 py-1.5">
                  <Select value={String(addForm.ttl)} onValueChange={(v) => setAddForm((f) => ({ ...f, ttl: parseInt(v) }))}>
                    <SelectTrigger className="h-7 text-xs w-20">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {TTL_OPTIONS.map((o) => (
                        <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </td>
                <td className="px-3 py-1.5">
                  {hasPriority(addForm.type) && (
                    <Input
                      type="number"
                      className="h-7 text-xs w-14"
                      value={addForm.priority || ""}
                      onChange={(e) => setAddForm((f) => ({ ...f, priority: parseInt(e.target.value) || 0 }))}
                    />
                  )}
                </td>
                {isCloudflare && <td />}
                <td className="px-3 py-1.5 text-right">
                  <div className="flex items-center justify-end gap-1">
                    <Button variant="ghost" size="icon" className="h-6 w-6" onClick={handleAdd} disabled={saving}>
                      {saving ? <Loader2 className="h-3 w-3 animate-spin" /> : <Check className="h-3 w-3 text-green-600" />}
                    </Button>
                    <Button variant="ghost" size="icon" className="h-6 w-6" onClick={() => setIsAdding(false)}>
                      <X className="h-3 w-3" />
                    </Button>
                  </div>
                </td>
              </tr>
            )}

            {/* Data rows */}
            {filtered.map((record) => {
              const isEditing = editingId === record.id;

              if (isEditing) {
                return (
                  <tr key={record.id} className="border-b bg-yellow-50 dark:bg-yellow-950/20">
                    <td className="px-3 py-1.5">
                      <Badge variant="secondary" className={`text-[10px] font-mono ${typeBadgeColors[record.type] || ""}`}>
                        {record.type}
                      </Badge>
                    </td>
                    <td className="px-3 py-1.5">
                      <Input
                        className="h-7 text-xs"
                        value={editForm.name}
                        onChange={(e) => setEditForm((f) => ({ ...f, name: e.target.value }))}
                      />
                    </td>
                    <td className="px-3 py-1.5">
                      <Input
                        className="h-7 text-xs"
                        value={editForm.content}
                        onChange={(e) => setEditForm((f) => ({ ...f, content: e.target.value }))}
                      />
                    </td>
                    <td className="px-3 py-1.5">
                      <Select value={String(editForm.ttl)} onValueChange={(v) => setEditForm((f) => ({ ...f, ttl: parseInt(v) }))}>
                        <SelectTrigger className="h-7 text-xs w-20">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {TTL_OPTIONS.map((o) => (
                            <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </td>
                    <td className="px-3 py-1.5">
                      {hasPriority(record.type) && (
                        <Input
                          type="number"
                          className="h-7 text-xs w-14"
                          value={editForm.priority || ""}
                          onChange={(e) => setEditForm((f) => ({ ...f, priority: parseInt(e.target.value) || 0 }))}
                        />
                      )}
                    </td>
                    {isCloudflare && (
                      <td className="px-3 py-1.5 text-center">
                        {record.proxied && <Shield className="h-3.5 w-3.5 text-orange-500 inline" />}
                      </td>
                    )}
                    <td className="px-3 py-1.5 text-right">
                      <div className="flex items-center justify-end gap-1">
                        <Button variant="ghost" size="icon" className="h-6 w-6" onClick={handleEditSave} disabled={editSaving}>
                          {editSaving ? <Loader2 className="h-3 w-3 animate-spin" /> : <Check className="h-3 w-3 text-green-600" />}
                        </Button>
                        <Button variant="ghost" size="icon" className="h-6 w-6" onClick={() => setEditingId(null)}>
                          <X className="h-3 w-3" />
                        </Button>
                      </div>
                    </td>
                  </tr>
                );
              }

              return (
                <tr key={record.id} className="border-b hover:bg-muted/30 transition-colors">
                  <td className="px-3 py-1.5">
                    <Badge variant="secondary" className={`text-[10px] font-mono ${typeBadgeColors[record.type] || ""}`}>
                      {record.type}
                    </Badge>
                  </td>
                  <td className="px-3 py-1.5 font-mono text-xs truncate max-w-48">{record.name}</td>
                  <td className="px-3 py-1.5 font-mono text-xs truncate max-w-64">{record.content}</td>
                  <td className="px-3 py-1.5 text-xs text-muted-foreground">{formatTTL(record.ttl)}</td>
                  <td className="px-3 py-1.5 text-xs text-muted-foreground">
                    {hasPriority(record.type) ? record.priority : ""}
                  </td>
                  {isCloudflare && (
                    <td className="px-3 py-1.5 text-center">
                      {record.proxied && <Shield className="h-3.5 w-3.5 text-orange-500 inline" />}
                    </td>
                  )}
                  <td className="px-3 py-1.5 text-right">
                    <div className="flex items-center justify-end gap-1">
                      <Button variant="ghost" size="icon" className="h-6 w-6" onClick={() => startEdit(record)}>
                        <Pencil className="h-3 w-3" />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon"
                        className="h-6 w-6 text-destructive hover:text-destructive"
                        onClick={() => openDialog("delete-record", { record })}
                      >
                        <Trash2 className="h-3 w-3" />
                      </Button>
                    </div>
                  </td>
                </tr>
              );
            })}
            {filtered.length === 0 && (
              <tr>
                <td colSpan={colSpan} className="px-3 py-8 text-center text-muted-foreground text-sm">
                  {t("noRecords")}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </ScrollArea>
    </div>
  );
}

function contentPlaceholder(type: string): string {
  switch (type) {
    case "A": return "IPv4 address";
    case "AAAA": return "IPv6 address";
    case "CNAME": return "Target hostname";
    case "MX": return "Mail server";
    case "TXT": return "Text value";
    case "NS": return "Nameserver";
    case "SRV": return "Target";
    case "CAA": return "CA domain";
    default: return "Value";
  }
}
