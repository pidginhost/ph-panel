import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useConnectionStore } from "../../stores/connection.store";
import { RECORD_TYPES } from "../../lib/types";
import type { DNSRecord, RecordInput } from "../../lib/types";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Switch } from "@phpanel/ui/components/switch";

interface RecordFormProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  record?: DNSRecord | null;
  onSubmit: (input: RecordInput) => Promise<void>;
}

export function RecordForm({
  open,
  onOpenChange,
  record,
  onSubmit,
}: RecordFormProps) {
  const { t } = useTranslation();
  const providerName = useConnectionStore((s) => s.providerName);
  const isCloudflare = providerName === "cloudflare";
  const isEdit = !!record;

  const [type, setType] = useState("A");
  const [name, setName] = useState("");
  const [content, setContent] = useState("");
  const [ttl, setTtl] = useState(3600);
  const [priority, setPriority] = useState(10);
  const [proxied, setProxied] = useState(false);
  const [comment, setComment] = useState("");
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    if (record) {
      setType(record.type);
      setName(record.name);
      setContent(record.content);
      setTtl(record.ttl);
      setPriority(record.priority);
      setProxied(record.proxied);
      setComment(record.comment);
    } else {
      setType("A");
      setName("");
      setContent("");
      setTtl(3600);
      setPriority(10);
      setProxied(false);
      setComment("");
    }
  }, [record, open]);

  const needsPriority = type === "MX" || type === "SRV";

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setLoading(true);
    try {
      await onSubmit({
        type,
        name,
        content,
        ttl,
        priority: needsPriority ? priority : undefined,
        proxied: isCloudflare ? proxied : undefined,
        comment: comment || undefined,
      });
      onOpenChange(false);
    } finally {
      setLoading(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {isEdit ? t("editRecord") : t("addRecord")}
          </DialogTitle>
        </DialogHeader>

        <form onSubmit={handleSubmit} className="space-y-4">
          <div className="space-y-2">
            <Label>{t("type")}</Label>
            <Select value={type} onValueChange={setType} disabled={isEdit}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {RECORD_TYPES.filter((t) => t !== "SOA").map((rt) => (
                  <SelectItem key={rt} value={rt}>
                    {rt}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <div className="space-y-2">
            <Label>{t("name")}</Label>
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="@ or subdomain"
            />
          </div>

          <div className="space-y-2">
            <Label>{t("content")}</Label>
            {type === "TXT" ? (
              <textarea
                className="flex w-full rounded-md border border-input bg-background px-3 py-2 text-sm ring-offset-background placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 min-h-[80px] font-mono"
                value={content}
                onChange={(e) => setContent(e.target.value)}
                placeholder={t("contentPlaceholder")}
              />
            ) : (
              <Input
                value={content}
                onChange={(e) => setContent(e.target.value)}
                placeholder={
                  type === "A"
                    ? "192.0.2.1"
                    : type === "AAAA"
                      ? "2001:db8::1"
                      : type === "CNAME"
                        ? "target.example.com"
                        : type === "MX"
                          ? "mail.example.com"
                          : ""
                }
              />
            )}
          </div>

          <div className="grid grid-cols-2 gap-4">
            <div className="space-y-2">
              <Label>{t("ttl")}</Label>
              <Select
                value={String(ttl)}
                onValueChange={(v) => setTtl(Number(v))}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {isCloudflare && (
                    <SelectItem value="1">Auto</SelectItem>
                  )}
                  <SelectItem value="60">1 min</SelectItem>
                  <SelectItem value="300">5 min</SelectItem>
                  <SelectItem value="600">10 min</SelectItem>
                  <SelectItem value="1800">30 min</SelectItem>
                  <SelectItem value="3600">1 hour</SelectItem>
                  <SelectItem value="14400">4 hours</SelectItem>
                  <SelectItem value="86400">1 day</SelectItem>
                </SelectContent>
              </Select>
            </div>

            {needsPriority && (
              <div className="space-y-2">
                <Label>{t("priority")}</Label>
                <Input
                  type="number"
                  value={priority}
                  onChange={(e) => setPriority(Number(e.target.value))}
                  min={0}
                  max={65535}
                />
              </div>
            )}
          </div>

          {isCloudflare && (type === "A" || type === "AAAA" || type === "CNAME") && (
            <div className="flex items-center gap-2">
              <Switch checked={proxied} onCheckedChange={setProxied} />
              <Label>{t("proxied")}</Label>
            </div>
          )}

          <div className="space-y-2">
            <Label>{t("comment")}</Label>
            <Input
              value={comment}
              onChange={(e) => setComment(e.target.value)}
              placeholder={t("optionalComment")}
            />
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => onOpenChange(false)}
            >
              {t("cancel")}
            </Button>
            <Button type="submit" disabled={loading || !name || !content}>
              {loading
                ? t("saving")
                : isEdit
                  ? t("save")
                  : t("create")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
