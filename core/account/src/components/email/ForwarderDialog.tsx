import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { Domain, EmailForwarder } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@phpanel/ui/components/dialog";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { emailForwarders as emailForwardersApi } from "../../lib/api/account";

interface ForwarderDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  domains: Pick<Domain, "id" | "name">[];
  defaultDomainId: string;
  // Local part a new forwarder starts with.
  defaultSource?: string;
  // When set, the dialog edits this forwarder on its own domain instead of
  // creating one.
  forwarder?: EmailForwarder | null;
  onSaved: () => void;
}

// The API stores a catch-all source as "@domain", with no local part.
function splitSource(source: string) {
  const at = source.lastIndexOf("@");
  return { local: source.slice(0, at), domain: source.slice(at + 1), catchAll: at === 0 };
}

export function ForwarderDialog({ open, onOpenChange, domains, defaultDomainId, defaultSource, forwarder, onSaved }: ForwarderDialogProps) {
  const { t } = useTranslation();
  const [domainId, setDomainId] = useState("");
  const [source, setSource] = useState("");
  const [destination, setDestination] = useState("");
  const [catchAll, setCatchAll] = useState(false);
  const [saving, setSaving] = useState(false);

  // Reset only as the dialog opens. A parent rerender that hands over an
  // equal but new domains array must not wipe what the user has typed.
  const wasOpen = useRef(false);
  useEffect(() => {
    if (open && !wasOpen.current) {
      if (forwarder) {
        const parts = splitSource(forwarder.source);
        setDomainId(forwarder.domain_id);
        setSource(parts.local);
        setDestination(forwarder.destination);
        setCatchAll(parts.catchAll);
      } else {
        setDomainId(defaultDomainId || domains[0]?.id || "");
        setSource(defaultSource ?? "");
        setDestination("");
        setCatchAll(false);
      }
    }
    wasOpen.current = open;
  }, [open, defaultDomainId, defaultSource, domains, forwarder]);

  const domainName = forwarder
    ? splitSource(forwarder.source).domain
    : domains.find((domain) => domain.id === domainId)?.name ?? "";
  const ready = Boolean(domainId && destination && (catchAll || source));

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!ready) return;
    setSaving(true);
    try {
      const body = { source: catchAll ? undefined : source, destination, catch_all: catchAll };
      if (forwarder) {
        await emailForwardersApi.update(forwarder.id, body);
        toast.success(t("emailPage.forwarderUpdated"));
      } else {
        await emailForwardersApi.create(domainId, body);
        toast.success(t("emailPage.forwarderCreated"));
      }
      onSaved();
      onOpenChange(false);
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t(forwarder ? "emailPage.forwarderUpdateFailed" : "emailPage.forwarderCreateFailed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !saving && onOpenChange(next)}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{forwarder ? t("emailPage.editForwarder") : t("emailPage.newForwarder")}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={(event) => void submit(event)}>
          {!forwarder && domains.length > 1 && (
            <div className="space-y-1.5">
              <Label htmlFor="new-forwarder-domain">{t("emailPage.domainFilter")}</Label>
              <Select value={domainId} onValueChange={setDomainId}>
                <SelectTrigger id="new-forwarder-domain" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {domains.map((domain) => (
                    <SelectItem key={domain.id} value={domain.id}>{domain.name}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          <div className="space-y-1.5">
            <Label htmlFor="new-forwarder-source">{t("emailPage.source")}</Label>
            <div className="flex items-center gap-2">
              <Input
                id="new-forwarder-source"
                value={catchAll ? "" : source}
                onChange={(event) => setSource(event.target.value)}
                placeholder={catchAll ? "*" : t("emailPage.localPartPlaceholder")}
                disabled={catchAll}
                autoComplete="off"
              />
              <span className="shrink-0 text-sm text-muted-foreground">@{domainName}</span>
            </div>
          </div>
          <div className="flex items-start gap-2">
            <Checkbox
              id="new-forwarder-catch-all"
              checked={catchAll}
              onCheckedChange={(checked) => setCatchAll(Boolean(checked))}
            />
            <div className="space-y-0.5">
              <Label htmlFor="new-forwarder-catch-all">{t("emailPage.catchAll")}</Label>
              <p className="text-xs text-muted-foreground">{t("emailPage.catchAllHint")}</p>
            </div>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="new-forwarder-destination">{t("emailPage.destination")}</Label>
            <Input
              id="new-forwarder-destination"
              type="email"
              value={destination}
              onChange={(event) => setDestination(event.target.value)}
              placeholder={t("emailPage.addressPlaceholder")}
              required
            />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)} disabled={saving}>
              {t("common.cancel")}
            </Button>
            <Button type="submit" disabled={saving || !ready}>
              {saving ? t("common.saving") : forwarder ? t("emailPage.saveChanges") : t("emailPage.createForwarder")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
