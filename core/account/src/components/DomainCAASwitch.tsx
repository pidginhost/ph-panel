import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { Domain } from "@phpanel/core-shared/lib/types";
import { Label } from "@phpanel/ui/components/label";
import { Switch } from "@phpanel/ui/components/switch";
import { domains as domainsApi, type DnsRecord } from "../lib/api/account";

interface DomainCAASwitchProps {
  domain: Domain;
  records: DnsRecord[];
  onChanged: () => void;
}

// A CAA record of the tenant's own at the apex replaces the panel's rows.
function hasOwnApexCAA(domain: Domain, records: DnsRecord[]) {
  const apex = domain.name.toLowerCase();
  return records.some((r) => {
    const name = r.name.toLowerCase().replace(/\.$/, "");
    return r.type.toUpperCase() === "CAA" && !r.managed && (name === "@" || name === "" || name === apex);
  });
}

// DomainCAASwitch turns the panel's CAA records for a domain on or off.
export function DomainCAASwitch({ domain, records, onChanged }: DomainCAASwitchProps) {
  const { t } = useTranslation();
  const [saving, setSaving] = useState(false);
  // The value being saved, then the server's answer, until the reloaded
  // domain replaces the one the change was made on.
  const [saved, setSaved] = useState<{ base: Domain; value: boolean } | null>(null);
  const enabled = saved?.base === domain ? saved.value : domain.caa_enabled !== false;
  const ownRecords = hasOwnApexCAA(domain, records);

  async function update(value: boolean) {
    const before = saved;
    setSaving(true);
    setSaved({ base: domain, value });
    try {
      const res = await domainsApi.setCAA(domain.id, value);
      setSaved({ base: domain, value: res.data?.caa_enabled ?? value });
      toast.success(t("domainDetail.caaSaved"));
      onChanged();
    } catch (err) {
      setSaved(before);
      toast.error(err instanceof Error && err.message ? err.message : t("domainDetail.caaSaveFailed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="space-y-1 pt-1">
      <div className="flex items-center gap-2">
        <Switch
          id="domain-caa"
          checked={enabled}
          disabled={saving}
          onCheckedChange={(value) => void update(value)}
        />
        <Label htmlFor="domain-caa">{t("domainDetail.caa")}</Label>
      </div>
      <p className="text-xs text-muted-foreground">{t("domainDetail.caaHint")}</p>
      {enabled && ownRecords && <p className="text-xs text-muted-foreground">{t("domainDetail.caaOwnRecords")}</p>}
    </div>
  );
}
