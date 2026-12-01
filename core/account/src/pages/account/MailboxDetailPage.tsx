import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link, useBlocker, useLocation, useNavigate, useParams } from "react-router";
import { ArrowLeft, ExternalLink } from "lucide-react";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { formatMB } from "@phpanel/core-shared/lib/format";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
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
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import { Progress } from "@phpanel/ui/components/progress";
import { cn } from "@phpanel/ui/lib/utils";
import { apps as appsApi, emailAccounts as emailAccountsApi } from "../../lib/api/account";
import { AutoresponderForm } from "../../components/email/AutoresponderForm";
import { DeleteMailboxPanel } from "../../components/email/DeleteMailboxPanel";
import { FiltersEditor } from "../../components/email/FiltersEditor";
import { MailboxBackupPanel } from "../../components/email/MailboxBackupPanel";
import { MailClientSettingsCard } from "../../components/email/MailClientSettingsCard";
import { MailboxForwardingPanel } from "../../components/email/MailboxForwardingPanel";
import { MailboxPasswordForm } from "../../components/email/MailboxPasswordForm";
import { MailboxQuotaForm } from "../../components/email/MailboxQuotaForm";
import { MailboxStatusBadges } from "../../components/email/MailboxStatusBadges";
import { MailboxStoragePanel } from "../../components/email/MailboxStoragePanel";
import { MailboxSuspensionForm } from "../../components/email/MailboxSuspensionForm";
import { openWebmail } from "../../components/email/open-webmail";

const SECTIONS = ["storage", "status", "autoresponder", "filters", "forwarding", "connect", "backup", "password", "delete"] as const;
type Section = (typeof SECTIONS)[number];

const SECTION_LABEL: Record<Section, string> = {
  storage: "emailPage.manageStorage",
  status: "emailPage.sectionStatus",
  autoresponder: "emailPage.autoresponder",
  filters: "emailPage.filters",
  forwarding: "emailPage.sectionForwarding",
  connect: "emailPage.sectionConnect",
  backup: "emailPage.sectionBackup",
  password: "emailPage.password",
  delete: "emailPage.deleteMailbox",
};

function isSection(value: string | undefined): value is Section {
  return SECTIONS.includes(value as Section);
}

function isNotFound(err: unknown) {
  return err instanceof Error && "status" in err && (err as { status?: unknown }).status === 404;
}

interface ListState {
  listSearch?: string;
}

export function MailboxDetailPage() {
  const { t } = useTranslation();
  const { id = "", section: sectionParam } = useParams();
  const location = useLocation();
  const navigate = useNavigate();
  const listState = (location.state as ListState | null) ?? null;
  const listPath = `/email${listState?.listSearch ?? ""}`;
  const section: Section = isSection(sectionParam) ? sectionParam : "storage";

  const [mailbox, setMailbox] = useState<EmailAccount | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notFound, setNotFound] = useState(false);
  const [webmailEnabled, setWebmailEnabled] = useState(false);
  const [dirty, setDirty] = useState(false);
  const generation = useRef(0);

  const load = useCallback(() => {
    const request = ++generation.current;
    setError(null);
    emailAccountsApi.get(id).then((res) => {
      if (generation.current !== request) return;
      setMailbox(res.data ?? null);
      setNotFound(!res.data);
    }).catch((err: unknown) => {
      if (generation.current !== request) return;
      if (isNotFound(err)) {
        setNotFound(true);
        return;
      }
      setError(err instanceof Error && err.message ? err.message : t("emailPage.mailboxLoadFailed"));
    });
  }, [id, t]);

  useEffect(() => {
    setMailbox(null);
    setNotFound(false);
    load();
    return () => { generation.current++; };
  }, [load]);

  useEffect(() => {
    let active = true;
    appsApi.list().then((res) => {
      if (active) setWebmailEnabled(Boolean(res.data?.some((app) => app.app === "webmail" && app.enabled)));
    }).catch(() => {
      // Without the app list the webmail button stays hidden.
    });
    return () => { active = false; };
  }, []);

  // A section starts clean; its form reports changes again once mounted.
  useEffect(() => { setDirty(false); }, [section, id]);

  useEffect(() => {
    if (!dirty) return;
    const warn = (event: BeforeUnloadEvent) => event.preventDefault();
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [dirty]);

  // Any route change away from this section with unsaved edits waits for
  // the user: section links, the back link, the sidebar and browser history
  // alike. Staying on the same path keeps the draft as it is.
  const blocker = useBlocker(({ currentLocation, nextLocation }) =>
    dirty && currentLocation.pathname !== nextLocation.pathname);
  // Closing the dialog after "Discard" must not reset the blocker it just
  // let through: Radix fires onOpenChange(false) right after the action's
  // onClick, still holding the blocked blocker.
  const discarding = useRef(false);
  useEffect(() => {
    if (blocker.state === "unblocked") discarding.current = false;
  }, [blocker.state]);

  if (notFound) {
    return (
      <EmptyState
        title={t("emailPage.mailboxNotFound")}
        action={(
          <Button asChild variant="outline" size="sm">
            <Link to={listPath}>{t("emailPage.backToEmail")}</Link>
          </Button>
        )}
      />
    );
  }
  if (error && !mailbox) return <ErrorBanner message={error} onRetry={load} />;
  if (!mailbox) return <PageLoader label={t("common.loading")} />;

  const address = `${mailbox.local_part}@${mailbox.domain_name ?? ""}`;
  const percent = mailbox.quota_mb > 0 ? Math.min(100, Math.round((mailbox.used_mb / mailbox.quota_mb) * 100)) : 0;
  const usage = t("emailPage.storageUsage", { used: formatMB(mailbox.used_mb), quota: formatMB(mailbox.quota_mb) });
  const sectionPath = (target: Section) => (target === "storage" ? `/email/${mailbox.id}` : `/email/${mailbox.id}/${target}`);

  function sectionContent(current: EmailAccount) {
    const saveAction = ({ saving }: { saving: boolean }) => (
      <Button type="submit" disabled={saving}>{saving ? t("common.saving") : t("common.save")}</Button>
    );
    switch (section) {
      case "status":
        return <MailboxSuspensionForm key={current.id} mailbox={current} onSaved={load} onDirtyChange={setDirty} />;
      case "autoresponder":
        return <AutoresponderForm key={current.id} email={current} address={address} onSaved={load} onDirtyChange={setDirty} actions={saveAction} />;
      case "filters":
        return <FiltersEditor key={current.id} email={current} onSaved={load} onDirtyChange={setDirty} actions={saveAction} />;
      case "forwarding":
        return <MailboxForwardingPanel mailbox={current} address={address} />;
      case "connect":
        return <MailClientSettingsCard domainId={current.domain_id} address={address} />;
      case "backup":
        return <MailboxBackupPanel mailbox={current} address={address} onChanged={load} />;
      case "password":
        return <MailboxPasswordForm mailbox={current} />;
      case "delete":
        return <DeleteMailboxPanel mailbox={current} address={address} onDeleted={() => navigate(listPath)} />;
      default:
        return (
          <div className="space-y-6">
            <MailboxQuotaForm key={current.quota_mb} mailbox={current} onSaved={load} />
            <MailboxStoragePanel mailbox={current} onChanged={load} onUsageLoaded={load} />
          </div>
        );
    }
  }

  return (
    <div className="space-y-6">
      <div className="space-y-3">
        <Link to={listPath} className="inline-flex items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
          <ArrowLeft className="h-3.5 w-3.5" aria-hidden />{t("emailPage.hubTitle")}
        </Link>
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="space-y-2">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="text-2xl font-bold">{address}</h2>
              <MailboxStatusBadges mailbox={mailbox} />
              {mailbox.autoresponder_enabled && <Badge variant="secondary">{t("emailPage.autoReplyOn")}</Badge>}
            </div>
            <div className="w-72 space-y-1">
              <Progress
                value={percent}
                aria-label={t("emailPage.storageUsageLabel", { address })}
                getValueLabel={() => usage}
                className={percent >= 90 ? "bg-destructive/20 [&>*]:bg-destructive" : undefined}
              />
              <p className="text-xs text-muted-foreground">{usage}</p>
            </div>
          </div>
          {webmailEnabled && (
            <Button variant="outline" onClick={() => void openWebmail(t)}>
              <ExternalLink className="mr-1 h-3.5 w-3.5" aria-hidden />{t("emailPage.openWebmail")}
            </Button>
          )}
        </div>
      </div>

      {error && <ErrorBanner message={error} onRetry={load} />}

      <div className="grid gap-6 md:grid-cols-[12rem_1fr]">
        <nav aria-label={t("emailPage.mailboxSections")} className="flex flex-row flex-wrap gap-1 md:flex-col">
          {SECTIONS.map((target) => {
            const path = sectionPath(target);
            return (
              <Link
                key={target}
                to={path}
                state={listState}
                aria-current={section === target ? "page" : undefined}
                className={cn(
                  "rounded-md px-3 py-1.5 text-sm hover:bg-muted",
                  section === target && "bg-muted font-medium",
                  target === "delete" && "text-destructive",
                )}
              >
                {t(SECTION_LABEL[target])}
              </Link>
            );
          })}
        </nav>
        <section aria-label={t(SECTION_LABEL[section])} className="min-w-0">
          {sectionContent(mailbox)}
        </section>
      </div>

      <AlertDialog open={blocker.state === "blocked"} onOpenChange={(open) => !open && !discarding.current && blocker.reset?.()}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("emailPage.unsavedTitle")}</AlertDialogTitle>
            <AlertDialogDescription>{t("emailPage.unsavedDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("emailPage.keepEditing")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => {
                discarding.current = true;
                setDirty(false);
                blocker.proceed?.();
              }}
            >
              {t("emailPage.discardChanges")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
