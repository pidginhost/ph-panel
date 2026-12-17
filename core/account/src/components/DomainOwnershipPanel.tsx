import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { RefreshCw } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { ownership as ownershipApi } from "../lib/api/account";
import type { OwnershipView } from "../lib/api/account";
import { CopyButton } from "./CopyButton";

// DomainOwnershipPanel shows an unverified domain's owner how to prove
// ownership: point the domain at the fleet nameservers or publish a TXT
// record. Mount it with key={domainId} so a switch to another domain starts
// clean; onVerified reports a verification Check now found.
export function DomainOwnershipPanel({
  domainId,
  onVerified,
}: {
  domainId: string;
  onVerified: (verifiedAt: string, via: string) => void;
}) {
  const { t } = useTranslation();
  const [view, setView] = useState<OwnershipView | null>(null);
  const [checking, setChecking] = useState(false);
  const [notFound, setNotFound] = useState(false);

  const [loadFailed, setLoadFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let active = true;
    ownershipApi.get(domainId).then((r) => {
      if (!active) return;
      if (r.data) setView(r.data);
      else setLoadFailed(true);
    }).catch(() => {
      if (active) setLoadFailed(true);
    });
    return () => {
      active = false;
    };
  }, [domainId, attempt]);

  async function checkNow() {
    setChecking(true);
    try {
      const r = await ownershipApi.checkNow(domainId);
      if (!r.data) return;
      setView(r.data);
      if (r.data.verified && r.data.verified_at) {
        onVerified(r.data.verified_at, r.data.via);
      } else {
        setNotFound(true);
      }
    } catch (err) {
      const { status, retryAfter } = err as { status?: number; retryAfter?: number };
      if (status === 429) {
        toast.error(t("nameservers.retryIn", { count: Math.ceil(retryAfter ?? 60) }));
      } else {
        toast.error(err instanceof Error ? err.message : t("ownership.checkFailed"));
      }
    } finally {
      setChecking(false);
    }
  }

  if (loadFailed) {
    return (
      <Card className="mb-4 border-amber-500/30">
        <CardContent className="space-y-3 text-sm">
          <p>{t("ownership.mailOff")}</p>
          <p role="alert">{t("ownership.checkFailed")}</p>
          <Button size="sm" variant="outline" onClick={() => {
            setLoadFailed(false);
            setAttempt((n) => n + 1);
          }}>{t("common.retry")}</Button>
        </CardContent>
      </Card>
    );
  }
  if (!view || view.verified) return null;

  return (
    <Card className="mb-4 border-amber-500/30">
      <CardHeader className="pb-3">
        <CardTitle className="text-base">{t("ownership.title")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3 text-sm">
        <p className="text-muted-foreground">{t("ownership.mailOff")}</p>
        <p className="text-muted-foreground">{t("ownership.instruction")}</p>
        <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
          <dt className="text-muted-foreground">{t("ownership.recordName")}</dt>
          <dd className="flex items-center gap-1 break-all"><span className="font-mono">{view.txt_name}</span><CopyButton value={view.txt_name} /></dd>
          <dt className="text-muted-foreground">{t("ownership.recordType")}</dt>
          <dd className="font-mono">TXT</dd>
          <dt className="text-muted-foreground">{t("ownership.recordValue")}</dt>
          <dd className="flex items-center gap-1 break-all"><span className="font-mono">{view.txt_value}</span><CopyButton value={view.txt_value} /></dd>
        </dl>
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" variant="outline" onClick={() => void checkNow()} disabled={checking}>
            <RefreshCw className="h-3.5 w-3.5 mr-1" aria-hidden />
            {t("nameservers.checkNow")}
          </Button>
          {checking && <span className="text-xs text-muted-foreground">{t("nameservers.checking")}</span>}
        </div>
        {notFound && !checking && <p className="text-muted-foreground">{t("ownership.notFound")}</p>}
      </CardContent>
    </Card>
  );
}
