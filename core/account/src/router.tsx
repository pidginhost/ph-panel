import { useState } from "react";
import { Link, Navigate, Route, createBrowserRouter, createRoutesFromElements } from "react-router";
import { RouterProvider } from "react-router/dom";
import { useTranslation } from "react-i18next";
import { FileQuestion } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { AuthGuard } from "@phpanel/core-shared/guards/AuthGuard";
import { RoleGuard } from "@phpanel/core-shared/guards/RoleGuard";
import { AccountKindGate, AccountShell } from "./guards/AccountKindGate";
import { FilesPage } from "./pages/account/FilesPage";
import { TenantOnlyGate } from "./guards/TenantOnlyGate";
import { LoginPage } from "./pages/auth/LoginPage";
import { ImpersonateHandoffPage } from "./pages/auth/ImpersonateHandoffPage";
import { DashboardPage } from "./pages/DashboardPage";
import { DomainsPage } from "./pages/account/DomainsPage";
import { DomainFormPage } from "./pages/account/DomainFormPage";
import { DomainDetailPage } from "./pages/account/DomainDetailPage";
import { EmailPage } from "./pages/account/EmailPage";
import { MailboxDetailPage } from "./pages/account/MailboxDetailPage";
import { DatabasesPage } from "./pages/account/DatabasesPage";
import { BackupsPage } from "./pages/account/BackupsPage";
import { APITokensPage } from "./pages/account/APITokensPage";
import { AppsPage } from "./pages/account/AppsPage";
import { RuntimePage } from "./pages/account/RuntimePage";
import { CronPage } from "./pages/account/CronPage";
import { GitPage } from "./pages/account/GitPage";
import { WebhooksPage } from "./pages/account/WebhooksPage";
import { AccountsPage } from "./pages/admin/AccountsPage";
import { AccountFormPage } from "./pages/admin/AccountFormPage";
import { AuditLogPage } from "./pages/admin/AuditLogPage";
import { CpanelMigrationsPage } from "./pages/admin/CpanelMigrationsPage";
import { PlansPage } from "./pages/admin/PlansPage";
import { PlanFormPage } from "./pages/admin/PlanFormPage";
import { DomainsPage as AllDomainsPage } from "./pages/admin/DomainsPage";
import { EmailsPage as AllEmailsPage } from "./pages/admin/EmailsPage";
import { WhitelabelPage } from "./pages/WhitelabelPage";
import { SettingsPage } from "./pages/SettingsPage";

function NotFoundPage() {
  const { t } = useTranslation();
  return (
    <EmptyState
      icon={FileQuestion}
      title={t("notFound.title")}
      description={t("notFound.description")}
      action={<Button asChild><Link to="/">{t("notFound.goHome")}</Link></Button>}
    />
  );
}

// Shown in place of React Router's developer error screen when a page throws.
function RouteError() {
  const { t } = useTranslation();
  return (
    <div className="mx-auto max-w-xl p-6">
      <ErrorBanner message={t("pageError.message")} onRetry={() => window.location.reload()} />
      <Link to="/" reloadDocument className="text-sm underline underline-offset-2">{t("notFound.goHome")}</Link>
    </div>
  );
}

// A data router, rather than <BrowserRouter>, so pages can block navigation
// (useBlocker) while they hold unsaved edits.
function accountRoutes() {
  return createRoutesFromElements(
    <Route errorElement={<RouteError />}>
      <Route path="/login" element={<LoginPage />} />
      {/* Impersonation handoff target: unauthenticated, exchanges the
          one-time code for a tenant session before the guards run. */}
      <Route path="/impersonate" element={<ImpersonateHandoffPage />} />
      <Route element={<AuthGuard />}>
        <Route element={<TenantOnlyGate />}>
          <Route element={<AccountShell />}>
            <Route path="/" element={<DashboardPage />} />

            {/* Reseller */}
            <Route element={<RoleGuard allowed={["reseller"]} />}>
              <Route path="/plans" element={<PlansPage />} />
              <Route path="/plans/new" element={<PlanFormPage />} />
              <Route path="/plans/:id" element={<PlanFormPage />} />
              <Route path="/accounts" element={<AccountsPage />} />
              <Route path="/accounts/new" element={<AccountFormPage />} />
              <Route path="/accounts/:id" element={<AccountFormPage />} />
              <Route path="/reseller-domains" element={<AllDomainsPage />} />
              <Route path="/reseller-emails" element={<AllEmailsPage />} />
              <Route path="/whitelabel" element={<WhitelabelPage />} />
              <Route path="/audit-log" element={<AuditLogPage />} />
              <Route path="/cpanel-migrations" element={<CpanelMigrationsPage />} />
            </Route>

            {/* Account user */}
            <Route element={<RoleGuard allowed={["account"]} />}>
              <Route element={<AccountKindGate />}>
                <Route path="/files" element={<FilesPage />} />
                <Route path="/domains" element={<DomainsPage />} />
                <Route path="/domains/new" element={<DomainFormPage />} />
                <Route path="/domains/:id" element={<DomainDetailPage />} />
                <Route path="/email" element={<EmailPage />} />
                <Route path="/email/:id/:section?" element={<MailboxDetailPage />} />
                <Route path="/databases" element={<DatabasesPage />} />
                <Route path="/backups" element={<BackupsPage />} />
                <Route path="/runtime" element={<RuntimePage />} />
                <Route path="/cron" element={<CronPage />} />
                <Route path="/git" element={<GitPage />} />
                <Route path="/webhooks" element={<WebhooksPage />} />
                <Route path="/api-tokens" element={<APITokensPage />} />
                <Route path="/apps" element={<AppsPage />} />
              </Route>
            </Route>
            <Route path="/profile" element={<Navigate to="/settings" replace />} />
            <Route path="/settings" element={<SettingsPage />} />
            <Route path="*" element={<NotFoundPage />} />
          </Route>
        </Route>
      </Route>
    </Route>,
  );
}

export function AccountRouter() {
  const [router] = useState(() => createBrowserRouter(accountRoutes()));
  return <RouterProvider router={router} />;
}
