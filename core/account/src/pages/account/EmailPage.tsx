import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link, useSearchParams } from "react-router";
import { Plus } from "lucide-react";
import type { EmailAccount, EmailForwarder } from "@phpanel/core-shared/lib/types";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@phpanel/ui/components/tabs";
import {
  apps as appsApi,
  domains as domainsApi,
  emailAccounts as emailAccountsApi,
  emailForwarders as emailForwardersApi,
} from "../../lib/api/account";
import { ForwarderDialog } from "../../components/email/ForwarderDialog";
import { DomainMailSettings } from "../../components/email/DomainMailSettings";
import { CreateMailboxDialog } from "../../components/email/CreateMailboxDialog";
import { ForwarderTable } from "../../components/email/ForwarderTable";
import { MailboxTable } from "../../components/email/MailboxTable";
import { SpamPolicyForm } from "../../components/email/SpamPolicyForm";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";
import { useQuota } from "../../hooks/useQuota";

const ALL_DOMAINS = "__all__";
const MAILBOXES_TAB = "mailboxes";
const FORWARDERS_TAB = "forwarders";
const SETTINGS_TAB = "settings";
const SPAM_TAB = "spam";
const TABS = [MAILBOXES_TAB, FORWARDERS_TAB, SETTINGS_TAB, SPAM_TAB];

// EmailPage is the email hub: mailboxes and forwarders of every domain are
// loaded once, and the domain filter (?domain=) and search only narrow
// what is shown, so switching domains never races a request. Per-domain
// mail settings and the account spam policy live here too.
export function EmailPage() {
  const { t } = useTranslation();
  const [params, setParams] = useSearchParams();
  const { atLimit, remainingLabel, refresh: refreshQuota, error: quotaError } = useQuota();
  const domains = useLoadedList(domainsApi.list, t("emailPage.domainsLoadFailed"));
  const mailboxes = useLoadedList(emailAccountsApi.listAll, t("emailPage.mailboxesLoadFailed"));
  const forwarders = useLoadedList(emailForwardersApi.listAll, t("emailPage.forwardersLoadFailed"));
  const [webmailEnabled, setWebmailEnabled] = useState(false);
  const [search, setSearch] = useState("");
  const [createMailboxOpen, setCreateMailboxOpen] = useState(false);
  const [createForwarderOpen, setCreateForwarderOpen] = useState(false);

  useEffect(() => {
    let active = true;
    appsApi.list().then((res) => {
      if (active) setWebmailEnabled(Boolean(res.data?.some((app) => app.app === "webmail" && app.enabled)));
    }).catch(() => {
      // Without the app list the webmail shortcut stays hidden; the
      // Apps page reports the failure where it matters.
    });
    return () => { active = false; };
  }, []);

  const requestedTab = params.get("tab") ?? "";
  const tab = TABS.includes(requestedTab) ? requestedTab : MAILBOXES_TAB;
  const listTab = tab === MAILBOXES_TAB || tab === FORWARDERS_TAB;
  // The spam form holds an unsaved draft. Radix unmounts inactive tabs, so
  // once opened it stays mounted (hidden) for the rest of the visit.
  const [spamOpened, setSpamOpened] = useState(tab === SPAM_TAB);
  useEffect(() => {
    if (tab === SPAM_TAB) setSpamOpened(true);
  }, [tab]);
  const requestedDomain = params.get("domain") ?? "";
  // Until the domain list arrives, trust the link; afterwards drop an id
  // the account does not own.
  const domainFilter = domains.loading && domains.items.length === 0
    ? requestedDomain
    : domains.items.some((domain) => domain.id === requestedDomain) ? requestedDomain : "";

  function updateParam(key: string, value: string | null) {
    setParams((current) => {
      const next = new URLSearchParams(current);
      if (value) next.set(key, value);
      else next.delete(key);
      return next;
    }, { replace: true });
  }

  function domainNameOf(domainId: string) {
    return domains.items.find((domain) => domain.id === domainId)?.name ?? "";
  }

  function addressOf(mailbox: EmailAccount) {
    return `${mailbox.local_part}@${mailbox.domain_name || domainNameOf(mailbox.domain_id)}`;
  }

  const needle = search.trim().toLowerCase();
  const visibleMailboxes = mailboxes.items.filter((mailbox) =>
    (!domainFilter || mailbox.domain_id === domainFilter)
    && (!needle || addressOf(mailbox).toLowerCase().includes(needle)));
  const visibleForwarders = forwarders.items.filter((forwarder: EmailForwarder) =>
    (!domainFilter || forwarder.domain_id === domainFilter)
    && (!needle || forwarder.source.toLowerCase().includes(needle) || forwarder.destination.toLowerCase().includes(needle)));

  const narrowed = Boolean(domainFilter || needle);
  // An account with one domain has nothing to choose.
  const selectedDomain = domains.items.find((domain) => domain.id === domainFilter)
    ?? (domains.items.length === 1 ? domains.items[0] : undefined);
  const noDomains = !domains.loading && !domains.error && domains.items.length === 0;
  const mailboxLimit = atLimit("email_accounts");
  const forwarderLimit = atLimit("email_forwarders");

  function mailboxesChanged() {
    mailboxes.reload();
    refreshQuota();
  }

  function forwardersChanged() {
    forwarders.reload();
    refreshQuota();
  }

  return (
    <div className="space-y-4">
      <div>
        <h2 className="text-2xl font-bold">{t("emailPage.hubTitle")}</h2>
        <p className="text-sm text-muted-foreground">{t("emailPage.hubDescription")}</p>
      </div>

      {domains.error && <ErrorBanner message={domains.error} onRetry={domains.reload} />}
      {noDomains && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-dashed p-4 text-sm">
          <span className="text-muted-foreground">{t("emailPage.noDomains")}</span>
          <Button asChild size="sm" variant="outline">
            <Link to="/domains/new">{t("emailPage.addDomain")}</Link>
          </Button>
        </div>
      )}

      <Tabs value={tab} onValueChange={(value) => updateParam("tab", value === MAILBOXES_TAB ? null : value)}>
        <div className="flex flex-wrap items-center gap-2">
          <TabsList>
            <TabsTrigger value={MAILBOXES_TAB}>{t("emailPage.mailboxesTab")} ({visibleMailboxes.length})</TabsTrigger>
            <TabsTrigger value={FORWARDERS_TAB}>{t("emailPage.forwarders")} ({visibleForwarders.length})</TabsTrigger>
            <TabsTrigger value={SETTINGS_TAB}>{t("emailPage.domainSettingsTab")}</TabsTrigger>
            <TabsTrigger value={SPAM_TAB}>{t("emailPage.spamTab")}</TabsTrigger>
          </TabsList>
          {tab !== SPAM_TAB && <Select
            value={domainFilter || ALL_DOMAINS}
            onValueChange={(value) => updateParam("domain", value === ALL_DOMAINS ? null : value)}
          >
            <SelectTrigger className="w-56" aria-label={t("emailPage.domainFilter")}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL_DOMAINS}>{t("emailPage.allDomains")}</SelectItem>
              {domains.items.map((domain) => (
                <SelectItem key={domain.id} value={domain.id}>{domain.name}</SelectItem>
              ))}
            </SelectContent>
          </Select>}
          {listTab && <Input
            type="search"
            aria-label={t("emailPage.searchAddresses")}
            placeholder={t("emailPage.searchAddresses")}
            value={search}
            onChange={(event) => setSearch(event.target.value)}
            className="w-56"
          />}
          {listTab && <div className="ml-auto">
            {tab === MAILBOXES_TAB ? (
              <Button
                size="sm"
                onClick={() => setCreateMailboxOpen(true)}
                disabled={mailboxLimit || domains.items.length === 0}
              >
                <Plus className="mr-1 h-3.5 w-3.5" aria-hidden />{t("emailPage.newMailbox")}
              </Button>
            ) : (
              <Button
                size="sm"
                onClick={() => setCreateForwarderOpen(true)}
                disabled={forwarderLimit || domains.items.length === 0}
              >
                <Plus className="mr-1 h-3.5 w-3.5" aria-hidden />{t("emailPage.newForwarder")}
              </Button>
            )}
          </div>}
        </div>

        <TabsContent value={MAILBOXES_TAB} className="mt-4">
          {mailboxLimit && (
            <p className="mb-3 text-sm text-muted-foreground">
              {t("emailPage.emailLimitReached")}: {remainingLabel("email_accounts")}
            </p>
          )}
          {quotaError && <p className="mb-3 text-sm text-muted-foreground">{quotaError}</p>}
          {mailboxes.error && <ErrorBanner message={mailboxes.error} onRetry={mailboxes.reload} />}
          {!mailboxes.error && mailboxes.loading && mailboxes.items.length === 0 && <PageLoader label={t("common.loading")} />}
          {(mailboxes.items.length > 0 || (!mailboxes.error && !mailboxes.loading)) && (
            <MailboxTable
              mailboxes={visibleMailboxes}
              addressOf={addressOf}
              webmailEnabled={webmailEnabled}
              emptyMessage={narrowed && mailboxes.items.length > 0 ? t("emailPage.noMailboxMatches") : t("emailPage.noMailboxes")}
            />
          )}
        </TabsContent>

        <TabsContent value={FORWARDERS_TAB} className="mt-4">
          {forwarderLimit && (
            <p className="mb-3 text-sm text-muted-foreground">
              {t("emailPage.forwarderLimitReached")}: {remainingLabel("email_forwarders")}
            </p>
          )}
          {quotaError && <p className="mb-3 text-sm text-muted-foreground">{quotaError}</p>}
          {forwarders.error && <ErrorBanner message={forwarders.error} onRetry={forwarders.reload} />}
          {!forwarders.error && forwarders.loading && forwarders.items.length === 0 && <PageLoader label={t("common.loading")} />}
          {(forwarders.items.length > 0 || (!forwarders.error && !forwarders.loading)) && (
            <ForwarderTable
              forwarders={visibleForwarders}
              emptyMessage={narrowed && forwarders.items.length > 0 ? t("emailPage.noForwarderMatches") : t("emailPage.noForwarders")}
              onChanged={forwardersChanged}
            />
          )}
        </TabsContent>

        <TabsContent value={SETTINGS_TAB} className="mt-4">
          {selectedDomain
            ? <DomainMailSettings domain={selectedDomain} onChanged={domains.reload} />
            : domains.loading && domains.items.length === 0
              ? <PageLoader label={t("common.loading")} />
              // Nothing to choose from after a failed load or with no domains; the banners above say so.
              : domains.items.length > 0 && <p className="text-sm text-muted-foreground">{t("emailPage.chooseDomainForSettings")}</p>}
        </TabsContent>

        {spamOpened && (
          <TabsContent value={SPAM_TAB} forceMount className="mt-4 data-[state=inactive]:hidden">
            <SpamPolicyForm />
          </TabsContent>
        )}
      </Tabs>

      <CreateMailboxDialog
        open={createMailboxOpen}
        onOpenChange={setCreateMailboxOpen}
        domains={domains.items}
        defaultDomainId={domainFilter}
        onCreated={mailboxesChanged}
      />
      <ForwarderDialog
        open={createForwarderOpen}
        onOpenChange={setCreateForwarderOpen}
        domains={domains.items}
        defaultDomainId={domainFilter}
        onSaved={forwardersChanged}
      />
    </div>
  );
}
