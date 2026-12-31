import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { RefreshCw } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { dns as dnsApi, nameservers as nameserversApi } from "../lib/api/account";
import type { DelegationView, NameserversResponse } from "../lib/api/account";
import { DelegationStatusBadge } from "./DelegationStatusBadge";
import { NameserverList } from "./NameserversCard";
import { pollDelay } from "../hooks/useNameservers";

type Fleet = Pick<NameserversResponse, "configured" | "nameservers">;

// A static account cannot read the list for all its domains, but the zone of
// its site names the same servers.
async function zoneNameservers(domainId: string): Promise<{ data?: Fleet }> {
  const { data } = await dnsApi.zone(domainId);
  return { data: data && { configured: true, nameservers: data.nameservers.map((name) => name.replace(/\.$/, "")) } };
}

// DomainDelegationPanel tells the owner of domainId which nameservers to
// set at the registrar and whether the domain already points there. Mount
// it with key={domainId} so a switch to another domain starts clean.
export function DomainDelegationPanel({ domainId }: { domainId: string }) {
  const { t } = useTranslation();
  const staticAccount = useAccountKind() === "static";
  const [fleet, setFleet] = useState<Fleet | null>(null);
  const [view, setView] = useState<DelegationView | null>(null);
  const [checking, setChecking] = useState(false);
  const [loadFailed, setLoadFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let active = true;
    const load: Promise<{ data?: Fleet }> = staticAccount ? zoneNameservers(domainId) : nameserversApi.list();
    load
      .then((r) => {
        if (!active) return;
        if (!r.data) {
          setLoadFailed(true);
          return;
        }
        setFleet(r.data);
        if (!r.data.configured) return;
        // A failed status read still leaves the names and Check now.
        return nameserversApi.get(domainId).then((v) => {
          if (active && v.data) setView(v.data);
        }).catch(() => {});
      })
      .catch(() => {
        if (active) setLoadFailed(true);
      });
    return () => {
      active = false;
    };
  }, [domainId, attempt, staticAccount]);

  useEffect(() => {
    if (!view?.stale || checking) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    let failures = 0;
    async function refresh() {
      try {
        const response = await nameserversApi.get(domainId);
        if (!active) return;
        if (response.data) {
          setView(response.data);
          return;
        }
      } catch {
        // Keep the cached view and retry a temporary read failure.
      }
      failures += 1;
      if (active) timer = setTimeout(() => void refresh(), pollDelay(failures));
    }
    timer = setTimeout(() => void refresh(), 5000);
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [domainId, view, checking]);

  async function checkNow() {
    setChecking(true);
    try {
      const r = await nameserversApi.checkNow(domainId);
      if (r.data) setView(r.data);
    } catch (err) {
      const { status, retryAfter } = err as { status?: number; retryAfter?: number };
      if (status === 429) {
        toast.error(t("nameservers.retryIn", { count: Math.ceil(retryAfter ?? 60) }));
      } else {
        toast.error(err instanceof Error ? err.message : t("nameservers.checkFailed"));
      }
    } finally {
      setChecking(false);
    }
  }

  if (loadFailed) {
    return (
      <ErrorBanner
        message={t("nameservers.loadFailed")}
        onRetry={() => { setLoadFailed(false); setAttempt((n) => n + 1); }}
      />
    );
  }
  if (!fleet) return null;
  if (!fleet.configured) {
    return <p className="mb-4 text-sm text-muted-foreground">{t("nameservers.notConfigured")}</p>;
  }

  return (
    <Card className="mb-4">
      <CardHeader className="pb-3">
        <CardTitle className="text-base">{t("nameservers.title")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3 text-sm">
        <p className="text-muted-foreground">{t("nameservers.instruction")}</p>
        <NameserverList names={fleet.nameservers} />
        {/* Check now stays available when the status could not be read. */}
        <div className="flex flex-wrap items-center gap-2">
          {view ? (
            <>
              <span className="text-muted-foreground">{t("nameservers.statusLabel")}</span>
              <DelegationStatusBadge status={view.status} checkedAt={view.checked_at} stale={view.stale || checking} />
            </>
          ) : checking && (
            <span className="text-xs text-muted-foreground">{t("nameservers.checking")}</span>
          )}
          <Button size="sm" variant="outline" onClick={() => void checkNow()} disabled={checking}>
            <RefreshCw className="h-3.5 w-3.5 mr-1" aria-hidden />
            {t("nameservers.checkNow")}
          </Button>
        </div>
        {view && view.status !== "pointed" && !(view.status === "unknown" && (view.stale || checking)) && (
          <p className="text-muted-foreground">{t(`nameservers.hint.${view.status}`)}</p>
        )}
        {view && view.status !== "pointed" && view.observed_ns.length > 0 && (
          <p className="text-muted-foreground">
            {t("nameservers.observed", { names: view.observed_ns.join(", ") })}
          </p>
        )}
      </CardContent>
    </Card>
  );
}
