import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import type { NameserversResponse } from "../lib/api/account";
import { CopyButton } from "./CopyButton";

// Unknown covers a pending check too, so it is never reported as not pointed.
const notPointed = new Set(["partial", "not_pointed", "not_delegated"]);

export function NameserverList({ names }: { names: string[] }) {
  return (
    <ul className="space-y-1">
      {names.map((name) => (
        <li key={name} className="flex items-center gap-1">
          <span className="font-mono text-sm">{name}</span>
          <CopyButton value={name} />
        </li>
      ))}
    </ul>
  );
}

// NameserversCard shows the fleet names an account sets at its registrar
// and how many of its domains point there. It renders nothing until the
// operator has configured nameservers.
export function NameserversCard({
  data,
  className = "",
}: {
  data: NameserversResponse | null;
  className?: string;
}) {
  const { t } = useTranslation();
  if (!data?.configured) return null;

  const domains = data.domains;
  const pointed = domains.filter((d) => d.status === "pointed").length;
  const pending = domains.filter((d) => notPointed.has(d.status));

  return (
    <Card className={className}>
      <CardHeader className="pb-3">
        <CardTitle className="text-base">{t("nameservers.title")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3 text-sm">
        <p className="text-muted-foreground">{t("nameservers.instruction")}</p>
        <NameserverList names={data.nameservers} />
        {domains.length > 0 && (
          <p className="font-medium">{t("nameservers.pointedCount", { pointed, count: domains.length })}</p>
        )}
        {pending.length > 0 && (
          <div>
            <p className="text-muted-foreground">{t("nameservers.notYet")}</p>
            <ul className="mt-1 flex flex-wrap gap-x-3 gap-y-1">
              {pending.map((d) => (
                <li key={d.domain_id}>
                  <Link to={`/domains/${d.domain_id}`} className="hover:underline">{d.name}</Link>
                </li>
              ))}
            </ul>
          </div>
        )}
      </CardContent>
    </Card>
  );
}
