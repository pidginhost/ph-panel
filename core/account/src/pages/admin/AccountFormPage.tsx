import type { AccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { accounts as resellerAccountsApi, plans as plansApi } from "../../lib/api/reseller";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import type { Plan } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { ArrowLeft } from "lucide-react";

function overrideInputValue(value: unknown) {
  return typeof value === "number" ? String(value) : "";
}

function overridePayload(value: string) {
  const trimmed = value.trim();
  return trimmed === "" ? null : Number(trimmed);
}

// The key gives each record, and the empty create form, its own state.
export function AccountFormPage() {
  const { id } = useParams();
  return <AccountForm key={id ?? "new"} />;
}

function AccountForm() {
  const { t } = useTranslation();
  const { id } = useParams();
  const navigate = useNavigate();
  const isEdit = !!id;

  const [username, setUsername] = useState("");
  const [firstName, setFirstName] = useState("");
  const [lastName, setLastName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [passwordConfirm, setPasswordConfirm] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [firstDomain, setFirstDomain] = useState("");
  const [kind, setKind] = useState<AccountKind>("hosting");
  const [planId, setPlanId] = useState("");
  const [accountName, setAccountName] = useState("");
  const [overrideDiskSpaceMb, setOverrideDiskSpaceMb] = useState("");
  const [overrideBandwidthMb, setOverrideBandwidthMb] = useState("");
  const [overrideMaxDomains, setOverrideMaxDomains] = useState("");
  const [overrideMaxSubdomains, setOverrideMaxSubdomains] = useState("");
  const [overrideMaxEmailAccounts, setOverrideMaxEmailAccounts] = useState("");
  const [overrideMaxDatabases, setOverrideMaxDatabases] = useState("");
  const [plansList, setPlansList] = useState<Plan[]>([]);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    Promise.all([
      fetchAllPages(plansApi.list, controller.signal),
      id ? resellerAccountsApi.get(id) : Promise.resolve(null),
    ]).then(([plans, account]) => {
      if (controller.signal.aborted) return;
      setPlansList(plans);
      if (account?.data) {
        setAccountName(account.data.main_domain || account.data.home_dir || "");
        setKind(account.data.kind ?? "hosting");
        setPlanId(account.data.plan_id || "");
        setOverrideDiskSpaceMb(overrideInputValue(account.data.override_disk_space_mb));
        setOverrideBandwidthMb(overrideInputValue(account.data.override_bandwidth_mb));
        setOverrideMaxDomains(overrideInputValue(account.data.override_max_domains));
        setOverrideMaxSubdomains(overrideInputValue(account.data.override_max_subdomains));
        setOverrideMaxEmailAccounts(overrideInputValue(account.data.override_max_email_accounts));
        setOverrideMaxDatabases(overrideInputValue(account.data.override_max_databases));
      }
      setLoading(false);
    }).catch((err: unknown) => {
      if (controller.signal.aborted) return;
      setError(err instanceof Error ? err.message : String(err));
      controller.abort();
    });
    return () => { controller.abort(); };
  }, [id, attempt]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    if (!isEdit && password !== passwordConfirm) {
      setError(t("accountForm.passwordMismatch"));
      return;
    }
    setSubmitting(true);
    try {
      if (isEdit) {
        const data: Record<string, unknown> = {};
        if (planId) data.plan_id = planId;
        data.override_disk_space_mb = overridePayload(overrideDiskSpaceMb);
        data.override_bandwidth_mb = overridePayload(overrideBandwidthMb);
        data.override_max_domains = overridePayload(overrideMaxDomains);
        if (kind === "hosting") {
          data.override_max_subdomains = overridePayload(overrideMaxSubdomains);
          data.override_max_email_accounts = overridePayload(overrideMaxEmailAccounts);
          data.override_max_databases = overridePayload(overrideMaxDatabases);
        }
        await resellerAccountsApi.update(id, data);
        toast.success(t("accountForm.accountUpdated"));
      } else {
        await resellerAccountsApi.create({
          username,
          email,
          first_name: firstName.trim() || undefined,
          last_name: lastName.trim() || undefined,
          password,
          main_domain: firstDomain,
          display_name: displayName || undefined,
          plan_id: planId || undefined,
        });
        toast.success(t("accountForm.accountCreated"));
      }
      navigate("/accounts");
    } catch (err) {
      setError(err instanceof Error ? err.message : t("accountForm.saveFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  if (loading) return error
    ? <ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} />
    : <PageLoader />;

  const heading = (
    <div className="flex items-center gap-2 mb-4">
      <IconButton tooltip={t("accountForm.back")} size="icon-sm" onClick={() => navigate("/accounts")}>
        <ArrowLeft className="h-4 w-4" />
      </IconButton>
      <h2 className="text-2xl font-bold">
        {!isEdit ? t("accountForm.createAccount")
          : accountName ? t("accountForm.editAccountNamed", { name: accountName }) : t("accountForm.editAccount")}
      </h2>
    </div>
  );

  // An account needs one of the reseller's own plans, so without any the
  // form could never be submitted.
  if (!isEdit && plansList.length === 0) {
    return (
      <div>
        {heading}
        <div className="max-w-2xl">
          <EmptyState
            title={t("accountForm.noPlansTitle")}
            description={t("accountForm.noPlansDescription")}
            action={<Button asChild><Link to="/plans/new">{t("plans.newPlan")}</Link></Button>}
          />
        </div>
      </div>
    );
  }

  return (
    <div>
      {heading}
      <Card className="max-w-2xl">
        <CardHeader>
          <CardTitle>{t("accountForm.accountDetails")}</CardTitle>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSubmit} className="space-y-4">
            {error && (
              <div className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{error}</div>
            )}
            {!isEdit && (
              <>
                <div className="space-y-1.5">
                  <Label htmlFor="username">{t("accountForm.username")}</Label>
                  <Input id="username" value={username} onChange={(e) => setUsername(e.target.value)} required />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="email">{t("accountForm.email")}</Label>
                  <Input id="email" type="email" value={email} onChange={(e) => setEmail(e.target.value)} required />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="password">{t("accountForm.password")}</Label>
                  <Input id="password" type="password" autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} required />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="passwordConfirm">{t("accountForm.passwordConfirm")}</Label>
                  <Input id="passwordConfirm" type="password" autoComplete="new-password" value={passwordConfirm} onChange={(e) => setPasswordConfirm(e.target.value)} required />
                </div>
                <div className="grid gap-4 sm:grid-cols-2">
                  <div className="space-y-1.5">
                    <Label htmlFor="firstName">{t("accountForm.firstName")}</Label>
                    <Input id="firstName" autoComplete="off" maxLength={100} value={firstName} onChange={(e) => setFirstName(e.target.value)} />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="lastName">{t("accountForm.lastName")}</Label>
                    <Input id="lastName" autoComplete="off" maxLength={100} value={lastName} onChange={(e) => setLastName(e.target.value)} />
                  </div>
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="displayName">{t("accountForm.displayName")}</Label>
                  <Input id="displayName" value={displayName} onChange={(e) => setDisplayName(e.target.value)} />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="domain">{t("accountForm.firstDomain")}</Label>
                  <Input id="domain" value={firstDomain} onChange={(e) => setFirstDomain(e.target.value)} placeholder="example.com" />
                </div>
              </>
            )}
            <div className="space-y-1.5">
              <Label htmlFor="plan">{t("accountForm.plan")} *</Label>
              <Select value={planId} onValueChange={setPlanId} required>
                <SelectTrigger id="plan">
                  <SelectValue placeholder={t("accountForm.selectPlan")} />
                </SelectTrigger>
                <SelectContent>
                  {plansList.filter(p => !isEdit || (p.kind ?? "hosting") === kind).map((p) => (
                    <SelectItem key={p.id} value={p.id}>{p.name}{p.kind === "static" && " (" + t("nodeForm.nodeTypeStatic") + ")"}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            {isEdit && (
              <div className="space-y-3 rounded-md border p-3">
                <div>
                  <h3 className="text-sm font-medium">{t("accountForm.quotaOverrides")}</h3>
                  <p className="text-xs text-muted-foreground">{t("accountForm.quotaOverrideHint")}</p>
                </div>
                <div className="grid grid-cols-2 gap-4">
                  <div className="space-y-1.5">
                    <Label htmlFor="overrideDiskSpaceMb">{t("accountForm.overrideDiskSpace")}</Label>
                    <Input id="overrideDiskSpaceMb" type="number" min={0} value={overrideDiskSpaceMb} placeholder={t("accountForm.inheritPlan")} onChange={(e) => setOverrideDiskSpaceMb(e.target.value)} />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="overrideBandwidthMb">{t("accountForm.overrideBandwidth")}</Label>
                    <Input id="overrideBandwidthMb" type="number" min={0} value={overrideBandwidthMb} placeholder={t("accountForm.inheritPlan")} onChange={(e) => setOverrideBandwidthMb(e.target.value)} />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="overrideMaxDomains">{t("accountForm.overrideMaxDomains")}</Label>
                    <Input id="overrideMaxDomains" type="number" min={0} value={overrideMaxDomains} placeholder={t("accountForm.inheritPlan")} onChange={(e) => setOverrideMaxDomains(e.target.value)} />
                  </div>
                  {kind === "hosting" && <>
                    <div className="space-y-1.5">
                      <Label htmlFor="overrideMaxSubdomains">{t("accountForm.overrideMaxSubdomains")}</Label>
                      <Input id="overrideMaxSubdomains" type="number" min={0} value={overrideMaxSubdomains} placeholder={t("accountForm.inheritPlan")} onChange={(e) => setOverrideMaxSubdomains(e.target.value)} />
                    </div>
                    <div className="space-y-1.5">
                      <Label htmlFor="overrideMaxEmailAccounts">{t("accountForm.overrideMaxEmailAccounts")}</Label>
                      <Input id="overrideMaxEmailAccounts" type="number" min={0} value={overrideMaxEmailAccounts} placeholder={t("accountForm.inheritPlan")} onChange={(e) => setOverrideMaxEmailAccounts(e.target.value)} />
                    </div>
                    <div className="space-y-1.5">
                      <Label htmlFor="overrideMaxDatabases">{t("accountForm.overrideMaxDatabases")}</Label>
                      <Input id="overrideMaxDatabases" type="number" min={0} value={overrideMaxDatabases} placeholder={t("accountForm.inheritPlan")} onChange={(e) => setOverrideMaxDatabases(e.target.value)} />
                    </div>
                  </>}
                </div>
              </div>
            )}
            <div className="flex justify-end gap-2 pt-2">
              <Button variant="outline" type="button" onClick={() => navigate("/accounts")}>{t("common.cancel")}</Button>
              <Button type="submit" disabled={submitting || !planId}>
                {submitting ? t("common.saving") : isEdit ? t("accountForm.updateAccount") : t("accountForm.createAccount")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>
    </div>
  );
}
