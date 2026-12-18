import { useEffect, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import {
  accounts as accountsApi,
  plans as plansApi,
  resellers as resellersApi,
  nodes as nodesApi,
  runtimes as runtimesApi,
} from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { formatMB } from "@phpanel/core-shared/lib/format";
import { buildRuntimeChoices } from "../../lib/runtime-choices";
import type { Account, Plan, User, Node } from "@phpanel/core-shared/lib/types";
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
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";

function overrideInputValue(value: unknown) {
  return typeof value === "number" ? String(value) : "";
}

function overridePayload(value: string) {
  const trimmed = value.trim();
  return trimmed === "" ? null : Number(trimmed);
}

// The key remounts the form when the address moves to another account, so nothing of the previous one stays.
export function AccountFormPage() {
  const { id } = useParams();
  return <AccountForm key={id ?? "new"} />;
}

function AccountForm() {
  const { t, i18n } = useTranslation();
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
  const [planId, setPlanId] = useState("");
  const [nodeId, setNodeId] = useState("");
  const [resellerId, setResellerId] = useState("");
  const [runtimeName, setRuntimeName] = useState("php");
  const [runtimeVersion, setRuntimeVersion] = useState("8.5");
  const [overrideDiskSpaceMb, setOverrideDiskSpaceMb] = useState("");
  const [overrideBandwidthMb, setOverrideBandwidthMb] = useState("");
  const [overrideMaxDomains, setOverrideMaxDomains] = useState("");
  const [overrideMaxSubdomains, setOverrideMaxSubdomains] = useState("");
  const [overrideMaxEmailAccounts, setOverrideMaxEmailAccounts] = useState("");
  const [overrideMaxDatabases, setOverrideMaxDatabases] = useState("");
  const [overrideRedisMaxMemoryMb, setOverrideRedisMaxMemoryMb] = useState("");
  const [billingHold, setBillingHold] = useState(false);
  const [suspensionReason, setSuspensionReason] = useState("");
  const [account, setAccount] = useState<Account | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [attempt, setAttempt] = useState(0);

  const [runtimeChoices, setRuntimeChoices] = useState<Record<string, string[]>>({});

  const [plansList, setPlansList] = useState<Plan[]>([]);
  const [resellersList, setResellersList] = useState<User[]>([]);
  const [nodesList, setNodesList] = useState<(Node & { account_count: number })[]>([]);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    Promise.all([
      fetchAllPages(plansApi.list, controller.signal),
      fetchAllPages(resellersApi.list, controller.signal),
      fetchAllPages(nodesApi.list, controller.signal),
      id ? accountsApi.get(id) : Promise.resolve(null),
    ]).then(async ([plans, resellers, nodes, account]) => {
      if (controller.signal.aborted) return;
      const a = account?.data;
      const runtimes = id && a?.kind !== "static" ? await runtimesApi.list(a?.node_id) : null;
      if (controller.signal.aborted) return;
      setPlansList(plans);
      setResellersList(resellers);
      const hostingNodes = nodes.filter((n) => (n.node_type ?? "hosting") === "hosting");
      setNodesList(nodes);
      setRuntimeChoices(buildRuntimeChoices(runtimes?.data || []));
      setNodeId(a?.node_id || (!id && hostingNodes.length === 1 ? hostingNodes[0].id : ""));
      if (a) {
        setAccount(a);
        setPlanId(a.plan_id || "");
        setRuntimeName(a.runtime_name || "php");
        setRuntimeVersion(a.runtime_version || "8.5");
        setOverrideDiskSpaceMb(overrideInputValue(a.override_disk_space_mb));
        setOverrideBandwidthMb(overrideInputValue(a.override_bandwidth_mb));
        setOverrideMaxDomains(overrideInputValue(a.override_max_domains));
        setOverrideMaxSubdomains(overrideInputValue(a.override_max_subdomains));
        setOverrideMaxEmailAccounts(overrideInputValue(a.override_max_email_accounts));
        setOverrideMaxDatabases(overrideInputValue(a.override_max_databases));
        setOverrideRedisMaxMemoryMb(overrideInputValue(a.override_redis_max_memory_mb));
        setBillingHold(Boolean(a.billing_hold));
        setSuspensionReason(a.status === "suspended" ? (a.suspension_reason || "") : "");
      }
      setLoading(false);
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setError(err instanceof Error ? err.message : String(err));
    });
    return () => { controller.abort(); };
  }, [id, attempt]);

  const kind = account?.kind ?? plansList.find((p) => p.id === planId)?.kind ?? "hosting";
  const eligibleNodes = nodesList.filter(n => (n.node_type ?? "hosting") === kind);

  function choosePlan(value: string) {
    const nextKind = plansList.find(p => p.id === value)?.kind ?? "hosting";
    if (kind !== nextKind) {
      const nodes = nodesList.filter(n => (n.node_type ?? "hosting") === nextKind);
      setNodeId(nodes.length === 1 ? nodes[0].id : "");
    }
    setPlanId(value);
  }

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
        await accountsApi.update(id, {
          email: email || undefined,
          display_name: displayName || undefined,
          plan_id: planId || undefined,
          override_disk_space_mb: overridePayload(overrideDiskSpaceMb),
          override_bandwidth_mb: overridePayload(overrideBandwidthMb),
          override_max_domains: overridePayload(overrideMaxDomains),
          ...(kind === "hosting" && {
            runtime_name: runtimeName,
            runtime_version: runtimeVersion,
            override_max_subdomains: overridePayload(overrideMaxSubdomains),
            override_max_email_accounts: overridePayload(overrideMaxEmailAccounts),
            override_max_databases: overridePayload(overrideMaxDatabases),
            override_redis_max_memory_mb: overridePayload(overrideRedisMaxMemoryMb),
          }),
        });
        toast.success(t("accountForm.accountUpdated"));
      } else {
        await accountsApi.create({
          username,
          email,
          first_name: firstName.trim() || undefined,
          last_name: lastName.trim() || undefined,
          password,
          display_name: displayName,
          main_domain: firstDomain,
          plan_id: planId || undefined,
          node_id: nodeId && nodeId !== "auto" ? nodeId : undefined,
          reseller_id: resellerId && resellerId !== "none" ? resellerId : undefined,
        });
        toast.success(t("accountForm.accountCreated"));
      }
      navigate("/accounts");
    } catch (err) {
      const message = err instanceof Error ? err.message : t("accountForm.saveFailed");
      setError(message);
      toast.error(message);
    } finally {
      setSubmitting(false);
    }
  }

  // Owner-made plans carry the owner's id, so only plans of a listed reseller are excluded (deleted resellers are not listed).
  const resellerIds = new Set(resellersList.map((r) => r.id));

  const header = (
    <div className="flex items-center gap-2 mb-4">
      <Button variant="ghost" size="icon-sm" aria-label={t("accountForm.back")} onClick={() => navigate("/accounts")}>
        <ArrowLeft className="h-4 w-4" />
      </Button>
      <div>
        <h2 className="text-2xl font-bold">
          {!isEdit
            ? t("accountForm.createAccount")
            : account?.main_domain
              ? t("accountForm.editAccountNamed", { name: account.main_domain })
              : t("accountForm.editAccount")}
        </h2>
        {account?.home_dir && <p className="font-mono text-sm text-muted-foreground">{account.home_dir}</p>}
      </div>
    </div>
  );

  // loading stays set after a failed load, so the form never opens on defaults.
  if (loading) return error
    ? <div>{header}<ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} /></div>
    : <PageLoader />;

  return (
    <div>
      {header}
      <Card className="max-w-2xl">
        <CardHeader>
          <CardTitle>{t("accountForm.accountDetails")}</CardTitle>
          {billingHold && <p className="text-sm font-medium">{t("accounts.billingHold")}. {t("accounts.holdOperator")}</p>}
          {suspensionReason && (
            <p className="text-sm text-destructive">
              {t("accounts.suspendedReason", {
                reason: i18n.exists(`accounts.suspensionReason.${suspensionReason}`)
                  ? t(`accounts.suspensionReason.${suspensionReason}`)
                  : suspensionReason,
              })}
            </p>
          )}
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSubmit} className="space-y-4">
            {error && (
              <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{error}</div>
            )}

            {!isEdit && (
              <>
                <div className="grid grid-cols-2 gap-4">
                  <div className="space-y-1.5">
                    <Label htmlFor="username">{t("accountForm.username")}</Label>
                    <Input id="username" value={username} onChange={(e) => setUsername(e.target.value)} required />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="email">{t("accountForm.email")}</Label>
                    <Input id="email" type="email" value={email} onChange={(e) => setEmail(e.target.value)} required />
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-4">
                  <div className="space-y-1.5">
                    <Label htmlFor="password">{t("accountForm.password")}</Label>
                    <Input
                      id="password"
                      type="password"
                      value={password}
                      onChange={(e) => setPassword(e.target.value)}
                      autoComplete="new-password"
                      required
                    />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="passwordConfirm">{t("accountForm.passwordConfirm")}</Label>
                    <Input
                      id="passwordConfirm"
                      type="password"
                      value={passwordConfirm}
                      onChange={(e) => setPasswordConfirm(e.target.value)}
                      autoComplete="new-password"
                      required
                      aria-invalid={passwordConfirm !== "" && passwordConfirm !== password}
                    />
                    {passwordConfirm !== "" && passwordConfirm !== password && (
                      <p className="text-xs text-destructive">{t("accountForm.passwordMismatch")}</p>
                    )}
                  </div>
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
                  <Label htmlFor="firstDomain">{t("accountForm.firstDomain")}</Label>
                  <Input id="firstDomain" value={firstDomain} onChange={(e) => setFirstDomain(e.target.value)} placeholder="example.com" />
                </div>

                {/* Reseller — optional, defaults to admin */}
                <div className="space-y-1.5">
                  <Label htmlFor="resellerId">{t("accountForm.reseller")}</Label>
                  <Select value={resellerId} onValueChange={setResellerId}>
                    <SelectTrigger id="resellerId">
                      <SelectValue placeholder={t("accountForm.directAccount")} />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="none">{t("accountForm.directAccount")}</SelectItem>
                      {resellersList.map((r) => (
                        <SelectItem key={r.id} value={r.id}>
                          {r.display_name || r.username}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              </>
            )}

            {/* Plan: required. System plans only, plus the plan the account already has. */}
            <div className="space-y-1.5">
              <Label htmlFor="planId">{t("accountForm.plan")} *</Label>
              <Select value={planId} onValueChange={choosePlan} required>
                <SelectTrigger id="planId">
                  <SelectValue placeholder={t("accountForm.selectPlan")} />
                </SelectTrigger>
                <SelectContent>
                  {plansList.filter(p => !isEdit || (p.kind ?? "hosting") === kind).filter((p) => !resellerIds.has(p.created_by ?? "") || p.id === account?.plan_id).map((p) => (
                    <SelectItem key={p.id} value={p.id}>
                      {p.name}{p.kind === "static" && " (" + t("nodeForm.nodeTypeStatic") + ")"} ({formatMB(p.disk_space_mb)})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            {isEdit && (
              <div className="space-y-3 rounded-md border p-3">
                <div>
                  <h3 className="text-sm font-medium">{t("accountForm.quotaOverrides")}</h3>
                  <p className="text-xs text-muted-foreground">{t(kind === "static" ? "accountForm.staticHint" : "accountForm.quotaOverrideHintAdmin")}</p>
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
                    <div className="space-y-1.5">
                      <Label htmlFor="overrideRedisMaxMemoryMb">{t("accountForm.overrideRedisMaxMemoryMb")}</Label>
                      <Input id="overrideRedisMaxMemoryMb" type="number" min={0} value={overrideRedisMaxMemoryMb} placeholder={t("accountForm.inheritPlan")} onChange={(e) => setOverrideRedisMaxMemoryMb(e.target.value)} />
                    </div>
                  </>}
                </div>
              </div>
            )}

            {/* Node — only on create */}
            {!isEdit && (
              <div className="space-y-1.5">
                <Label htmlFor="nodeId">{t("accountForm.node")}</Label>
                <Select value={nodeId} onValueChange={setNodeId}>
                  <SelectTrigger id="nodeId">
                    <SelectValue placeholder={t("accountForm.autoNode")} />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="auto">{t("accountForm.autoNode")}</SelectItem>
                    {eligibleNodes.map((n) => (
                      <SelectItem key={n.id} value={n.id}>
                        {n.name} ({n.hostname})
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            )}

            {/* Runtime — only on edit (create defaults server-side to
                php/8.5 so the form stays simple). Operator override
                lives here; tenants can also self-serve at /runtime
                in the account SPA. */}
            {isEdit && kind === "hosting" && (
              <div className="grid grid-cols-2 gap-4">
                <div className="space-y-1.5">
                  <Label htmlFor="runtimeName">{t("accountForm.runtimeName")}</Label>
                  <Select
                    value={runtimeName}
                    onValueChange={(v) => {
                      setRuntimeName(v);
                      // Reset version to first available so we never
                      // submit (php, 3.12) or similar mismatched pair.
                      const firstVer = runtimeChoices[v]?.[0] ?? "";
                      setRuntimeVersion(firstVer);
                    }}
                  >
                    <SelectTrigger id="runtimeName" aria-label={t("accountForm.runtimeName")}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {!runtimeChoices[runtimeName] && (
                        <SelectItem value={runtimeName} disabled>
                          {t("accountForm.runtimeUnavailable", { value: runtimeName })}
                        </SelectItem>
                      )}
                      {Object.keys(runtimeChoices).map((k) => (
                        <SelectItem key={k} value={k}>
                          {k}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="runtimeVersion">{t("accountForm.runtimeVersion")}</Label>
                  <Select value={runtimeVersion} onValueChange={setRuntimeVersion}>
                    <SelectTrigger id="runtimeVersion" aria-label={t("accountForm.runtimeVersion")}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {!runtimeChoices[runtimeName]?.includes(runtimeVersion) && runtimeVersion && (
                        <SelectItem value={runtimeVersion} disabled>
                          {t("accountForm.runtimeUnavailable", { value: runtimeVersion })}
                        </SelectItem>
                      )}
                      {(runtimeChoices[runtimeName] ?? []).map((v) => (
                        <SelectItem key={v} value={v}>
                          {v}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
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
