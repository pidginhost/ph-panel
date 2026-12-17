import { Component, type ReactNode } from "react";
import { BrowserRouter, Link, Routes, Route } from "react-router";
import { useTranslation } from "react-i18next";
import { FileQuestion } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { AuthGuard } from "@phpanel/core-shared/guards/AuthGuard";
import { RoleGuard } from "@phpanel/core-shared/guards/RoleGuard";
import { AppShell } from "@phpanel/core-shared/components/layout/AppShell";
import { LoginPage } from "./pages/auth/LoginPage";
import { DashboardPage } from "./pages/DashboardPage";
import { PlansPage } from "./pages/admin/PlansPage";
import { PlanFormPage } from "./pages/admin/PlanFormPage";
import { ResellersPage } from "./pages/admin/ResellersPage";
import { ResellerFormPage } from "./pages/admin/ResellerFormPage";
import { AccountsPage } from "./pages/admin/AccountsPage";
import { AccountFormPage } from "./pages/admin/AccountFormPage";
import { ServiceClientsPage } from "./pages/admin/ServiceClientsPage";
import { AuditLogPage } from "./pages/admin/AuditLogPage";
import { NodesPage } from "./pages/admin/NodesPage";
import { NodeFormPage } from "./pages/admin/NodeFormPage";
import { ProvidersPage } from "./pages/admin/ProvidersPage";
import { ProviderLaunchPage } from "./pages/admin/ProviderLaunchPage";
import { FleetHealthPage } from "./pages/admin/FleetHealthPage";
import { DbClustersPage } from "./pages/admin/DbClustersPage";
import { NodeEventsPage } from "./pages/admin/NodeEventsPage";
import { OrphansPage } from "./pages/admin/OrphansPage";
import { AlertsPage } from "./pages/admin/AlertsPage";
import { AlertChannelsPage } from "./pages/admin/AlertChannelsPage";
import { SecurityPage } from "./pages/admin/SecurityPage";
import { DNSPage } from "./pages/admin/DNSPage";
import { ConnectionLogsPage } from "./pages/admin/ConnectionLogsPage";
import { DomainsPage } from "./pages/admin/DomainsPage";
import { DomainDetailPage } from "./pages/admin/DomainDetailPage";
import { EmailsPage } from "./pages/admin/EmailsPage";
import { MailOpsPage } from "./pages/admin/MailOpsPage";
import { WhitelabelPage } from "./pages/WhitelabelPage";
import { SettingsPage } from "./pages/SettingsPage";
import { UpdatesPage } from "./pages/admin/UpdatesPage";
import { RuntimesPage } from "./pages/admin/RuntimesPage";
import { BackupsPage } from "./pages/admin/BackupsPage";
import { RestorePage } from "./pages/admin/RestorePage";
import { MigrationsPage } from "./pages/admin/MigrationsPage";
import { RuntimeFormPage } from "./pages/admin/RuntimeFormPage";
import { OperationalReportsPage } from "./pages/admin/OperationalReportsPage";
import { WebhooksPage } from "./pages/admin/WebhooksPage";
import { AppsPage } from "./pages/admin/AppsPage";
import { AppFormPage } from "./pages/admin/AppFormPage";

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

function CrashScreen({ onRetry }: { onRetry: () => void }) {
  const { t } = useTranslation();
  return (
    <div className="mx-auto max-w-xl p-6">
      <ErrorBanner message={t("pageError.message")} onRetry={onRetry} />
      {/* A plain link: the router is not mounted while this screen shows. */}
      <a href="/" className="text-sm underline underline-offset-2">{t("notFound.goHome")}</a>
    </div>
  );
}

// Without a boundary a page that throws while rendering leaves a blank screen.
class CrashBoundary extends Component<{ children: ReactNode }, { crashed: boolean }> {
  state = { crashed: false };

  static getDerivedStateFromError() {
    return { crashed: true };
  }

  render() {
    if (this.state.crashed) return <CrashScreen onRetry={() => this.setState({ crashed: false })} />;
    return this.props.children;
  }
}

export function AdminRouter() {
  return (
    <CrashBoundary>
      <AdminRoutes />
    </CrashBoundary>
  );
}

function AdminRoutes() {
  return (
    <BrowserRouter>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route element={<AuthGuard />}>
          <Route element={<AppShell />}>
            <Route path="/" element={<DashboardPage />} />
            <Route element={<RoleGuard allowed={["owner"]} />}>
              <Route path="/plans" element={<PlansPage />} />
              <Route path="/plans/new" element={<PlanFormPage />} />
              <Route path="/plans/:id" element={<PlanFormPage />} />
              <Route path="/service-clients" element={<ServiceClientsPage />} />
              <Route path="/resellers" element={<ResellersPage />} />
              <Route path="/resellers/new" element={<ResellerFormPage />} />
              <Route path="/resellers/:id" element={<ResellerFormPage />} />
              <Route path="/nodes" element={<NodesPage />} />
              <Route path="/nodes/new" element={<NodeFormPage />} />
              <Route path="/nodes/:id" element={<NodeFormPage />} />
              <Route path="/providers" element={<ProvidersPage />} />
              <Route path="/providers/:id/launch" element={<ProviderLaunchPage />} />
              <Route path="/fleet/health" element={<FleetHealthPage />} />
              <Route path="/fleet/db-clusters" element={<DbClustersPage />} />
              <Route path="/fleet/events" element={<NodeEventsPage />} />
              <Route path="/fleet/orphans" element={<OrphansPage />} />
              <Route path="/fleet/alerts" element={<AlertsPage />} />
              <Route path="/fleet/alerts/channels" element={<AlertChannelsPage />} />
              <Route path="/security" element={<SecurityPage />} />
              <Route path="/fleet/updates" element={<UpdatesPage />} />
              <Route path="/runtimes" element={<RuntimesPage />} />
              <Route path="/runtimes/new" element={<RuntimeFormPage />} />
              <Route path="/runtimes/:id" element={<RuntimeFormPage />} />
              <Route path="/apps" element={<AppsPage />} />
              <Route path="/apps/new" element={<AppFormPage />} />
              <Route path="/apps/:id" element={<AppFormPage />} />
              <Route path="/backups" element={<BackupsPage />} />
              <Route path="/tenants/:id/restore" element={<RestorePage />} />
              {/* One page, three paths: the old links still land on the tab
                  they named. */}
              <Route path="/migrations" element={<MigrationsPage />} />
              <Route path="/account-migrations" element={<MigrationsPage />} />
              <Route path="/cpanel-migrations" element={<MigrationsPage />} />
              <Route path="/operational-reports" element={<OperationalReportsPage />} />
              <Route path="/dns" element={<DNSPage />} />
              <Route path="/domains" element={<DomainsPage />} />
              <Route path="/domains/:id" element={<DomainDetailPage />} />
              <Route path="/emails" element={<EmailsPage />} />
              <Route path="/mail-ops" element={<MailOpsPage />} />
              <Route path="/accounts" element={<AccountsPage />} />
              <Route path="/accounts/new" element={<AccountFormPage />} />
              <Route path="/accounts/:id" element={<AccountFormPage />} />
              <Route path="/connection-logs" element={<ConnectionLogsPage />} />
              <Route path="/audit-log" element={<AuditLogPage />} />
              <Route path="/webhooks" element={<WebhooksPage />} />
              <Route path="/whitelabel" element={<WhitelabelPage />} />
            </Route>
            <Route path="/settings" element={<SettingsPage />} />
            <Route path="*" element={<NotFoundPage />} />
          </Route>
        </Route>
      </Routes>
    </BrowserRouter>
  );
}
