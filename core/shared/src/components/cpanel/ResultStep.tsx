import { useEffect, useId, useState } from "react";
import { Link, useNavigate } from "react-router";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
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
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Badge } from "@phpanel/ui/components/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@phpanel/ui/components/table";
import { apiErrorCode } from "../../lib/api/client";
import type { CpanelCredential, CpanelMigration } from "../../lib/api/cpanel-migrations";
import { formatDateTime } from "../../lib/format";
import { StatusBadge } from "./status";

export interface ResultStepProps {
  job: CpanelMigration;
  api: { credentials(id: string): Promise<CpanelCredential[]> };
  /** onClose returns to the list. Leaving asks first while passwords are on screen. */
  onClose?: () => void;
}

type RevealState =
  | { kind: "idle" }
  | { kind: "loading" }
  | { kind: "shown"; credentials: CpanelCredential[] }
  | { kind: "consumed" }
  | { kind: "retryable"; message: string };

/** What the import did to a resource, in the order the groups are shown. */
const OUTCOME_LABELS: Record<string, string> = {
  error: "cpanelMigrations.outcome.error",
  create: "cpanelMigrations.outcome.create",
  update: "cpanelMigrations.outcome.update",
  skip: "cpanelMigrations.outcome.skip",
};

const KIND_LABELS: Record<string, string> = {
  account: "cpanelMigrations.kind.account",
  domain: "cpanelMigrations.kind.domain",
  subdomain: "cpanelMigrations.kind.subdomain",
  database: "cpanelMigrations.kind.database",
  database_user: "cpanelMigrations.kind.database_user",
  grant: "cpanelMigrations.kind.grant",
  email: "cpanelMigrations.kind.email",
  forwarder: "cpanelMigrations.kind.forwarder",
  dns_zone: "cpanelMigrations.kind.dns_zone",
  dns: "cpanelMigrations.kind.dns",
  redirect: "cpanelMigrations.kind.redirect",
  ip_rule: "cpanelMigrations.kind.ip_rule",
  site_rule: "cpanelMigrations.kind.site_rule",
  site_setting: "cpanelMigrations.kind.site_setting",
};

/**
 * ResultStep reports what the import did and reveals the generated passwords.
 *
 * The reveal is never fired on mount. The server hands the blob over exactly
 * once and clears it in the same statement, so a page that fetched on render
 * would consume the operator's one chance by being opened -- including by a
 * reload they did not think of as a request.
 */
export function ResultStep({ job, api, onClose }: ResultStepProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  // The row records a reveal, so a job opened again does not offer a button
  // that can only fail.
  const [reveal, setReveal] = useState<RevealState>(
    job.credentials_revealed_at ? { kind: "consumed" } : { kind: "idle" },
  );
  // Where the operator asked to go while the passwords were on screen.
  const [leaveTo, setLeaveTo] = useState<"list" | "account" | null>(null);
  const result = job.result_json;
  // An account was created, so passwords exist to hand over. A job that failed
  // before that has none, and offering the button would invite a click that
  // can only fail.
  const accountId = job.account_id || result?.account_id;
  const accountPath = `/accounts/${accountId}`;
  const shown = reveal.kind === "shown";

  // The table is the only copy of the passwords, so a reload or a closed tab
  // asks first.
  useEffect(() => {
    if (!shown) return;
    const warn = (event: BeforeUnloadEvent) => event.preventDefault();
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [shown]);

  // A status or kind this build does not know is shown as the panel sent it.
  const label = (labels: Record<string, string>, value: string) =>
    labels[value] ? t(labels[value]) : value;

  async function showCredentials() {
    setReveal({ kind: "loading" });
    try {
      setReveal({ kind: "shown", credentials: await api.credentials(job.id) });
    } catch (err) {
      if (apiErrorCode(err) === "credentials_already_revealed") {
        setReveal({ kind: "consumed" });
        return;
      }
      setReveal({ kind: "retryable", message: err instanceof Error ? err.message : String(err) });
    }
  }

  async function copyAll(credentials: CpanelCredential[]) {
    try {
      await navigator.clipboard.writeText(
        credentials
          .map((c) => `${label(KIND_LABELS, c.kind)}\t${c.identity}\t${c.password}`)
          .join("\n"),
      );
      toast.success(t("cpanelMigrations.passwordsCopied"));
    } catch {
      toast.error(t("common.copyFailed"));
    }
  }

  const actions = result?.actions ?? [];
  const actionGroup = (status: string) => {
    const items = actions
      .filter((action) => action.status === status)
      .map(
        (action) =>
          `${label(KIND_LABELS, action.kind)} ${action.name}${action.detail ? ` (${action.detail})` : ""}`,
      );
    if (items.length === 0) return null;
    return (
      <ActionGroup
        key={status}
        title={status === "error" ? t("cpanelMigrations.notImported") : label(OUTCOME_LABELS, status)}
        failed={status === "error"}
        items={items}
      />
    );
  };
  const otherStatuses = [
    ...new Set(["create", "update", "skip", ...actions.map((action) => action.status)]),
  ].filter((status) => status !== "error");

  return (
    <div className="space-y-4">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            {t("cpanelMigrations.resultTitle")}
            <StatusBadge status={job.status} />
          </CardTitle>
        </CardHeader>
        <CardContent className="space-y-6">
          {result?.summary ? (
            <div className="flex flex-wrap gap-2">
              {Object.entries(result.summary).map(([outcome, count]) => (
                <Badge
                  key={outcome}
                  variant={outcome === "error" && count > 0 ? "destructive" : "outline"}
                >
                  {label(OUTCOME_LABELS, outcome)}: {count}
                </Badge>
              ))}
            </div>
          ) : null}

          {job.error ? (
            // A cancel is the operator's own decision, not a failure to report.
            job.status === "failed" ? (
              <p role="alert" className="text-sm text-destructive">
                {job.error}
              </p>
            ) : (
              <p className="text-sm text-muted-foreground">{job.error}</p>
            )
          ) : null}

          {actionGroup("error")}

          {result?.warnings?.length ? (
            <div className="space-y-2">
              <h3 className="text-sm font-medium">{t("cpanelMigrations.needsLook")}</h3>
              <ul className="space-y-1 text-sm text-muted-foreground">
                {result.warnings.map((warning) => (
                  <li key={warning}>{warning}</li>
                ))}
              </ul>
            </div>
          ) : null}

          {accountId ? (
            <div className="space-y-3">
              <h3 className="text-sm font-medium">{t("cpanelMigrations.passwordsTitle")}</h3>
              {reveal.kind === "consumed" ? null : (
                <p className="text-sm text-muted-foreground">
                  {t("cpanelMigrations.passwordsHelp")}
                </p>
              )}

              {reveal.kind === "idle" || reveal.kind === "retryable" ? (
                <Button onClick={showCredentials}>{t("cpanelMigrations.showPasswords")}</Button>
              ) : null}
              {reveal.kind === "loading" ? <Button disabled>{t("cpanelMigrations.loadingPasswords")}</Button> : null}

              {reveal.kind === "retryable" ? (
                <p role="alert" className="text-sm text-destructive">
                  {reveal.message}
                </p>
              ) : null}

              {reveal.kind === "consumed" ? (
                job.credentials_revealed_at ? (
                  <p className="text-sm text-muted-foreground">
                    {t("cpanelMigrations.passwordsShownOn", {
                      date: formatDateTime(job.credentials_revealed_at),
                    })}
                  </p>
                ) : (
                  <p role="alert" className="text-sm text-destructive">
                    {t("cpanelMigrations.passwordsShownOnce")}
                  </p>
                )
              ) : null}

              {reveal.kind === "shown" ? (
                <>
                  <Button variant="outline" onClick={() => copyAll(reveal.credentials)}>
                    {t("cpanelMigrations.copyAll")}
                  </Button>
                  <CredentialTable
                    credentials={reveal.credentials}
                    kindLabel={(kind) => label(KIND_LABELS, kind)}
                  />
                </>
              ) : null}
            </div>
          ) : null}

          {otherStatuses.map(actionGroup)}
        </CardContent>
      </Card>

      {onClose || accountId ? (
        <div className="flex flex-wrap gap-2">
          {onClose ? (
            <Button onClick={() => (shown ? setLeaveTo("list") : onClose())}>
              {t("cpanelMigrations.backToList")}
            </Button>
          ) : null}
          {accountId ? (
            <Button asChild variant="outline">
              <Link
                to={accountPath}
                onClick={(event) => {
                  if (!shown) return;
                  event.preventDefault();
                  setLeaveTo("account");
                }}
              >
                {t("cpanelMigrations.openAccount")}
              </Link>
            </Button>
          ) : null}
        </div>
      ) : null}

      <AlertDialog
        open={leaveTo !== null}
        onOpenChange={(open) => {
          if (!open) setLeaveTo(null);
        }}
      >
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("cpanelMigrations.leaveTitle")}</AlertDialogTitle>
            <AlertDialogDescription>{t("cpanelMigrations.leaveDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("cpanelMigrations.leaveStay")}</AlertDialogCancel>
            <AlertDialogAction onClick={() => (leaveTo === "account" ? navigate(accountPath) : onClose?.())}>
              {t("cpanelMigrations.leaveConfirm")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function ActionGroup({ title, failed, items }: { title: string; failed: boolean; items: string[] }) {
  const id = useId();
  return (
    <div className="space-y-2">
      <h3 id={id} className={failed ? "text-sm font-medium text-destructive" : "text-sm font-medium"}>
        {title}
      </h3>
      <ul
        aria-labelledby={id}
        className={failed ? "space-y-1 text-sm text-destructive" : "space-y-1 text-sm text-muted-foreground"}
      >
        {items.map((item, index) => (
          <li key={`${index}:${item}`}>{item}</li>
        ))}
      </ul>
    </div>
  );
}

function CredentialTable({
  credentials,
  kindLabel,
}: {
  credentials: CpanelCredential[];
  kindLabel: (kind: string) => string;
}) {
  const { t } = useTranslation();
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{t("cpanelMigrations.colKind")}</TableHead>
          <TableHead>{t("cpanelMigrations.colIdentity")}</TableHead>
          <TableHead>{t("cpanelMigrations.colPassword")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {credentials.map((credential) => (
          <TableRow key={`${credential.kind}:${credential.identity}`}>
            <TableCell>{kindLabel(credential.kind)}</TableCell>
            <TableCell>{credential.identity}</TableCell>
            <TableCell className="font-mono">{credential.password}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
