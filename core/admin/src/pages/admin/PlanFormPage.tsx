import { PlanKindField } from "@phpanel/core-shared/components/PlanKindField";
import type { AccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useEffect, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { plans as plansApi } from "../../lib/api/admin";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Switch } from "@phpanel/ui/components/switch";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Separator } from "@phpanel/ui/components/separator";
import { Textarea } from "@phpanel/ui/components/textarea";
import { ArrowLeft } from "lucide-react";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";

const BACKUP_SELF_RESTORE_FEATURE = "feature:backup-self-restore";

function NumberField({ id, label, value, onChange, hint }: {
  id: string;
  label: string;
  value: number;
  onChange: (value: number) => void;
  hint?: string;
}) {
  return (
    <div className="space-y-1.5">
      <Label htmlFor={id}>{label}</Label>
      <Input id={id} type="number" min={0} value={value} onChange={(e) => onChange(Number(e.target.value))} />
      {hint ? <p className="text-xs text-muted-foreground">{hint}</p> : null}
    </div>
  );
}

// The key gives each record, and the empty create form, its own state.
export function PlanFormPage() {
  const { id } = useParams();
  return <PlanForm key={id ?? "new"} />;
}

function PlanForm() {
  const { t } = useTranslation();
  const { id } = useParams();
  const navigate = useNavigate();
  const isEdit = !!id;

  const [kind, setKind] = useState<AccountKind>("hosting");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [diskSpaceMb, setDiskSpaceMb] = useState(1024);
  const [bandwidthMb, setBandwidthMb] = useState(10240);
  const [memoryMb, setMemoryMb] = useState(1024);
  const [cpuCores, setCpuCores] = useState(1);
  const [maxDomains, setMaxDomains] = useState(1);
  const [maxSubdomains, setMaxSubdomains] = useState(5);
  const [maxParkedDomains, setMaxParkedDomains] = useState(0);
  const [maxEmailAccounts, setMaxEmailAccounts] = useState(5);
  const [maxEmailForwarders, setMaxEmailForwarders] = useState(10);
  const [maxEmailLists, setMaxEmailLists] = useState(0);
  const [emailQuotaMb, setEmailQuotaMb] = useState(0);
  const [outboundMailPerHour, setOutboundMailPerHour] = useState(0);
  const [redisMaxMemoryMb, setRedisMaxMemoryMb] = useState(0);
  const [maxDatabases, setMaxDatabases] = useState(1);
  const [maxDatabaseUsers, setMaxDatabaseUsers] = useState(1);
  const [isDefault, setIsDefault] = useState(false);
  const [dedicatedIp, setDedicatedIp] = useState(false);
  const [appsEnabled, setAppsEnabled] = useState<string[]>([]);
  const [backupSelfRestore, setBackupSelfRestore] = useState(false);
  // LVE
  const [cpuLimit, setCpuLimit] = useState(800);
  const [pmemMb, setPmemMb] = useState(6144);
  const [vmemMb, setVmemMb] = useState(0);
  const [maxEntryProcs, setMaxEntryProcs] = useState(40);
  const [nproc, setNproc] = useState(200);
  const [ioLimit, setIoLimit] = useState(0);
  const [iopsLimit, setIopsLimit] = useState(1024);
  const [inodesSoft, setInodesSoft] = useState(0);
  const [inodesHard, setInodesHard] = useState(0);
  const [mysqlCpuLimit, setMysqlCpuLimit] = useState(0);
  const [mysqlIoLimit, setMysqlIoLimit] = useState(0);

  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(isEdit);
  const [loadError, setLoadError] = useState("");
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    if (!id) return;
    let stale = false;
    setLoading(true);
    setLoadError("");
    plansApi.get(id).then((r) => {
      if (stale) return;
      if (r.data) {
        const p = r.data;
        setKind(p.kind ?? "hosting");
        setName(p.name);
        setDescription(p.description || "");
        setDiskSpaceMb(p.disk_space_mb);
        setBandwidthMb(p.bandwidth_mb);
        setMemoryMb(p.memory_mb || 0);
        setCpuCores(p.cpu_cores || 0);
        setMaxDomains(p.max_domains);
        setMaxSubdomains(p.max_subdomains);
        setMaxParkedDomains(p.max_parked_domains || 0);
        setMaxEmailAccounts(p.max_email_accounts);
        setMaxEmailForwarders(p.max_email_forwarders);
        setMaxEmailLists(p.max_email_lists || 0);
        setEmailQuotaMb(p.email_quota_mb || 0);
        setOutboundMailPerHour(p.outbound_mail_per_hour || 0);
        setRedisMaxMemoryMb(p.redis_max_memory_mb || 0);
        setMaxDatabases(p.max_databases);
        setMaxDatabaseUsers(p.max_database_users);
        setIsDefault(p.is_default);
        setDedicatedIp(p.dedicated_ip);
        setAppsEnabled(p.apps_enabled || []);
        setBackupSelfRestore((p.apps_enabled || []).includes(BACKUP_SELF_RESTORE_FEATURE));
        setCpuLimit(p.cpu_limit);
        setPmemMb(p.pmem_mb);
        setVmemMb(p.vmem_mb);
        setMaxEntryProcs(p.max_entry_procs);
        setNproc(p.nproc);
        setIoLimit(p.io_limit);
        setIopsLimit(p.iops_limit);
        setInodesSoft(p.inodes_soft);
        setInodesHard(p.inodes_hard);
        setMysqlCpuLimit(p.mysql_cpu_limit);
        setMysqlIoLimit(p.mysql_io_limit);
      }
    }).catch((err: unknown) => {
      if (!stale) setLoadError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (!stale) setLoading(false);
    });
    return () => { stale = true; };
  }, [id, attempt]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    setSubmitting(true);
    const data = {
      name, description, kind, max_domains: maxDomains,
      disk_space_mb: diskSpaceMb, bandwidth_mb: bandwidthMb,
      apps_enabled: [
        ...appsEnabled.filter((app) => app !== BACKUP_SELF_RESTORE_FEATURE),
        ...(backupSelfRestore ? [BACKUP_SELF_RESTORE_FEATURE] : []),
      ],
      is_default: isDefault,
      dedicated_ip: dedicatedIp,
      ...(kind === "hosting" && {
        memory_mb: memoryMb, cpu_cores: cpuCores,
        max_subdomains: maxSubdomains,
        max_parked_domains: maxParkedDomains,
        max_email_accounts: maxEmailAccounts, max_email_forwarders: maxEmailForwarders,
        max_email_lists: maxEmailLists, email_quota_mb: emailQuotaMb,
        outbound_mail_per_hour: outboundMailPerHour,
        redis_max_memory_mb: redisMaxMemoryMb,
        max_databases: maxDatabases, max_database_users: maxDatabaseUsers,
        cpu_limit: cpuLimit, pmem_mb: pmemMb, vmem_mb: vmemMb,
        max_entry_procs: maxEntryProcs, nproc, io_limit: ioLimit, iops_limit: iopsLimit,
        inodes_soft: inodesSoft, inodes_hard: inodesHard,
        mysql_cpu_limit: mysqlCpuLimit, mysql_io_limit: mysqlIoLimit,
      }),
    };
    try {
      if (isEdit) {
        await plansApi.update(id, data);
        toast.success(t("planForm.planUpdated"));
      } else {
        await plansApi.create(data);
        toast.success(t("planForm.planCreated"));
      }
      navigate("/plans");
    } catch (err) {
      // The inline message sits above a long form, out of view of the submit button.
      const message = err instanceof Error ? err.message : t("planForm.saveFailed");
      setError(message);
      toast.error(message);
    } finally {
      setSubmitting(false);
    }
  }

  if (loading) return <PageLoader />;

  const header = (
    <div className="flex items-center gap-2 mb-4">
      <Button variant="ghost" size="icon-sm" aria-label={t("planForm.back")} onClick={() => navigate("/plans")}>
        <ArrowLeft className="h-4 w-4" />
      </Button>
      <h2 className="text-2xl font-bold">{isEdit ? t("planForm.editPlan") : t("planForm.createPlan")}</h2>
    </div>
  );

  // A failed load must not fall through to the default form: saving it would overwrite the plan.
  if (loadError) {
    return (
      <div>
        {header}
        <ErrorBanner message={loadError} onRetry={() => setAttempt((n) => n + 1)} />
      </div>
    );
  }

  return (
    <div>
      {header}
      <Card className="max-w-2xl">
        <CardHeader>
          <CardTitle>{t("planForm.planDetails")}</CardTitle>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSubmit} className="space-y-4">
            {error && (
              <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{error}</div>
            )}
            <PlanKindField value={kind} onChange={setKind} disabled={isEdit} />
            <div className="space-y-1.5">
              <Label htmlFor="name">{t("planForm.name")}</Label>
              <Input id="name" value={name} onChange={(e) => setName(e.target.value)} required />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="description">{t("planForm.description")}</Label>
              <Textarea id="description" value={description} onChange={(e) => setDescription(e.target.value)} rows={2} />
            </div>

            {/* Resource limits */}
            <p className="text-xs text-muted-foreground">{t(kind === "static" ? "planForm.zeroUnlimited" : "planForm.limitsHint")}</p>
            <div className="grid grid-cols-2 gap-4">
              <NumberField id="diskSpaceMb" label={t("planForm.diskSpace")} value={diskSpaceMb} onChange={setDiskSpaceMb} />
              <NumberField id="bandwidthMb" label={t("planForm.bandwidth")} value={bandwidthMb} onChange={setBandwidthMb} />
              <NumberField id="maxDomains" label={t("planForm.maxDomains")} value={maxDomains} onChange={setMaxDomains} />
              {kind === "hosting" && <>
                <NumberField id="memoryMb" label={t("planForm.memoryMb")} value={memoryMb} onChange={setMemoryMb} />
                <NumberField id="cpuCores" label={t("planForm.cpuCores")} value={cpuCores} onChange={setCpuCores} />
                <NumberField id="maxSubdomains" label={t("planForm.maxSubdomains")} value={maxSubdomains} onChange={setMaxSubdomains} />
                <NumberField id="maxParkedDomains" label={t("planForm.maxParkedDomains")} value={maxParkedDomains} onChange={setMaxParkedDomains} />
                <NumberField id="maxEmailAccounts" label={t("planForm.maxEmailAccounts")} value={maxEmailAccounts} onChange={setMaxEmailAccounts} />
                <NumberField id="maxEmailForwarders" label={t("planForm.maxEmailForwarders")} value={maxEmailForwarders} onChange={setMaxEmailForwarders} />
                <NumberField id="maxEmailLists" label={t("planForm.maxEmailLists")} value={maxEmailLists} onChange={setMaxEmailLists} />
                <NumberField id="emailQuotaMb" label={t("planForm.emailQuotaMb")} value={emailQuotaMb} onChange={setEmailQuotaMb} />
                <NumberField id="outboundMailPerHour" label={t("planForm.outboundMailPerHour")} value={outboundMailPerHour} onChange={setOutboundMailPerHour} />
                <NumberField id="redisMaxMemoryMb" label={t("planForm.redisMaxMemoryMb")} value={redisMaxMemoryMb} onChange={setRedisMaxMemoryMb} hint={t("planForm.redisZeroHint")} />
                <NumberField id="maxDatabases" label={t("planForm.maxDatabases")} value={maxDatabases} onChange={setMaxDatabases} />
                <NumberField id="maxDatabaseUsers" label={t("planForm.maxDatabaseUsers")} value={maxDatabaseUsers} onChange={setMaxDatabaseUsers} />
              </>}
            </div>

            {kind === "hosting" && <>
              <Separator />

              {/* LVE settings */}
              <h3 className="font-medium text-sm">{t("planForm.lveSettings")}</h3>
              <p className="text-xs text-muted-foreground -mt-2">{t("planForm.zeroDefault")}</p>
              <div className="grid grid-cols-2 gap-4">
                <NumberField id="cpuLimit" label={t("planForm.cpuLimit")} value={cpuLimit} onChange={setCpuLimit} />
                <NumberField id="pmemMb" label={t("planForm.pmemMb")} value={pmemMb} onChange={setPmemMb} />
                <NumberField id="vmemMb" label={t("planForm.vmemMb")} value={vmemMb} onChange={setVmemMb} />
                <NumberField id="maxEntryProcs" label={t("planForm.maxEntryProcs")} value={maxEntryProcs} onChange={setMaxEntryProcs} />
                <NumberField id="nproc" label={t("planForm.nproc")} value={nproc} onChange={setNproc} />
                <NumberField id="ioLimit" label={t("planForm.ioLimit")} value={ioLimit} onChange={setIoLimit} />
                <NumberField id="iopsLimit" label={t("planForm.iopsLimit")} value={iopsLimit} onChange={setIopsLimit} />
                <NumberField id="inodesSoft" label={t("planForm.inodesSoft")} value={inodesSoft} onChange={setInodesSoft} />
                <NumberField id="inodesHard" label={t("planForm.inodesHard")} value={inodesHard} onChange={setInodesHard} />
                <NumberField id="mysqlCpuLimit" label={t("planForm.mysqlCpuLimit")} value={mysqlCpuLimit} onChange={setMysqlCpuLimit} />
                <NumberField id="mysqlIoLimit" label={t("planForm.mysqlIoLimit")} value={mysqlIoLimit} onChange={setMysqlIoLimit} />
              </div>
            </>}

            <Separator />

            <div className="space-y-3">
              <div className="flex items-center gap-2">
                <Switch id="dedicatedIp" checked={dedicatedIp} onCheckedChange={setDedicatedIp} />
                <div>
                  <Label htmlFor="dedicatedIp">{t("planForm.dedicatedIp")}</Label>
                  <p className="text-xs text-muted-foreground">{t("planForm.dedicatedIpHint")}</p>
                </div>
              </div>
              <div className="flex items-center gap-2">
                <Switch id="backupSelfRestore" checked={backupSelfRestore} onCheckedChange={setBackupSelfRestore} />
                <div>
                  <Label htmlFor="backupSelfRestore">{t("planForm.backupSelfRestore")}</Label>
                  <p className="text-xs text-muted-foreground">{t("planForm.backupSelfRestoreHint")}</p>
                </div>
              </div>
              <div className="flex items-center gap-2">
                <Switch id="default" checked={isDefault} onCheckedChange={setIsDefault} />
                <Label htmlFor="default">{t("planForm.defaultPlan")}</Label>
              </div>
            </div>
            <div className="flex justify-end gap-2 pt-2">
              <Button variant="outline" type="button" onClick={() => navigate("/plans")}>{t("common.cancel")}</Button>
              <Button type="submit" disabled={submitting || !name}>
                {submitting ? t("common.saving") : isEdit ? t("planForm.updatePlan") : t("planForm.createPlan")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>
    </div>
  );
}
