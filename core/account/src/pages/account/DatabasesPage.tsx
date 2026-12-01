import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { databases as dbApi, databaseUsers as dbUserApi } from "../../lib/api/account";
import type { Database, DatabaseUser } from "../../lib/api/account";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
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
import {
  Copy,
  Database as DatabaseIcon,
  Download,
  KeyRound,
  Loader2,
  Plus,
  ShieldCheck,
  Trash2,
  Upload,
  UserPlus,
  Users,
} from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { apiErrorCode } from "@phpanel/core-shared/lib/api/client";
import { NO_VALUE, formatDate } from "@phpanel/core-shared/lib/format";
import { useQuota } from "../../hooks/useQuota";

// MySQL and MariaDB are one server here, so one choice covers both.
const ENGINES = ["mariadb", "postgresql"];
// cPanel imports are stored as "mysql"; grants link them with "mariadb" items.
const engineFamily = (engine: string) => (engine === "mysql" ? "mariadb" : engine);
// Mirrors accountDatabaseDumpLimitBytes in databases_proxy.go.
const IMPORT_LIMIT_BYTES = 64 * 1024 * 1024;
const MIN_PASSWORD_LENGTH = 8;
const PRIVILEGES = ["ALL", "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "ALTER", "INDEX"];

// The address an app connects to. An IPv6 host is bracketed so the port stays readable.
function hostLabel(db: Pick<Database, "host" | "port">) {
  if (!db.host || !db.port) return db.host ?? "";
  return `${db.host.includes(":") ? `[${db.host}]` : db.host}:${db.port}`;
}

function sortedPrivileges(values: string[]) {
  const rank = new Map(PRIVILEGES.map((privilege, index) => [privilege, index]));
  return [...values].sort((a, b) => (rank.get(a) ?? 999) - (rank.get(b) ?? 999));
}

// PrefixedInput shows the account prefix as fixed text in front of the
// part of the name the tenant types. The page sends prefix + value.
function PrefixedInput({
  id,
  prefix,
  value,
  onChange,
  placeholder,
}: {
  id: string;
  prefix: string;
  value: string;
  onChange: (value: string) => void;
  placeholder: string;
}) {
  return (
    <div className="flex">
      {prefix && (
        <span className="inline-flex h-9 items-center rounded-l-md border border-r-0 border-input bg-muted px-3 font-mono text-sm text-muted-foreground">
          {prefix}
        </span>
      )}
      <Input
        id={id}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        className={prefix ? "rounded-l-none font-mono" : "font-mono"}
      />
    </div>
  );
}

export function DatabasesPage() {
  const { t, i18n } = useTranslation();
  const { atLimit, remainingLabel, refresh: refreshQuota, error: quotaError } = useQuota();
  const databasesAtLimit = atLimit("databases");
  const databaseUsersAtLimit = atLimit("database_users");
  const [list, setList] = useState<Database[]>([]);
  const [users, setUsers] = useState<DatabaseUser[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [prefix, setPrefix] = useState("");
  const [namingError, setNamingError] = useState("");
  const [showForm, setShowForm] = useState(false);
  const [showUserForm, setShowUserForm] = useState(false);
  const [name, setName] = useState("");
  const [engine, setEngine] = useState("mariadb");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [passwordConfirm, setPasswordConfirm] = useState("");
  const [autoGen, setAutoGen] = useState(true);
  const [userEngine, setUserEngine] = useState("mariadb");
  const [userUsername, setUserUsername] = useState("");
  const [userPassword, setUserPassword] = useState("");
  const [userPasswordConfirm, setUserPasswordConfirm] = useState("");
  const [userAutoGen, setUserAutoGen] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [submittingUser, setSubmittingUser] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<Database | null>(null);
  const [deleteUserTarget, setDeleteUserTarget] = useState<DatabaseUser | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [rotateTarget, setRotateTarget] = useState<Database | null>(null);
  const [rotateUserTarget, setRotateUserTarget] = useState<DatabaseUser | null>(null);
  const [rotateAutoGen, setRotateAutoGen] = useState(true);
  const [rotatePassword, setRotatePassword] = useState("");
  const [rotatePasswordConfirm, setRotatePasswordConfirm] = useState("");
  const [rotatingPassword, setRotatingPassword] = useState(false);
  const [grantTarget, setGrantTarget] = useState<DatabaseUser | null>(null);
  const [grantDraft, setGrantDraft] = useState<Record<string, string[]>>({});
  const [savingGrants, setSavingGrants] = useState(false);
  const [issuedPassword, setIssuedPassword] = useState<{ name: string; password: string; host?: string } | null>(null);
  const [pendingImport, setPendingImport] = useState<{ db: Database; file: File } | null>(null);
  const [dumpBusy, setDumpBusy] = useState<Record<string, "export" | "import">>({});
  const importInputRef = useRef<HTMLInputElement | null>(null);
  const importTargetRef = useRef<Database | null>(null);

  // A code with no shared sentence gets the page's own; a bare code is never shown.
  const errorText = (e: unknown, fallback: string) => {
    const code = apiErrorCode(e);
    if (code && i18n.exists(`databases.error.${code}`)) return t(`databases.error.${code}`);
    return e instanceof Error && e.message && e.message !== code ? e.message : fallback;
  };

  const load = async () => {
    setLoading(true);
    setLoadError("");
    try {
      const [dbRes, userRes] = await Promise.all([dbApi.list(), dbUserApi.list()]);
      setList(dbRes.data || []);
      setUsers(userRes.data || []);
    } catch (e) {
      setLoadError(errorText(e, t("databases.loadFailed")));
    } finally {
      setLoading(false);
    }
  };

  const loadNaming = async () => {
    setNamingError("");
    try {
      const res = await dbApi.naming();
      setPrefix(res.data?.prefix || "");
    } catch (e) {
      setNamingError(errorText(e, t("databases.namingFailed")));
    }
  };

  const engineLabel = (value: string) =>
    i18n.exists(`databases.engineName.${value}`) ? t(`databases.engineName.${value}`) : value;

  const passwordTooShort = (value: string) => {
    if (value.length >= MIN_PASSWORD_LENGTH) return false;
    toast.error(t("databases.passwordTooShort", { min: MIN_PASSWORD_LENGTH }));
    return true;
  };

  useEffect(() => {
    void load();
    void loadNaming();
  }, []);

  const resetForm = () => {
    setName("");
    setEngine("mariadb");
    setUsername("");
    setPassword("");
    setPasswordConfirm("");
    setAutoGen(true);
    setShowForm(false);
  };

  const resetUserForm = () => {
    setUserEngine("mariadb");
    setUserUsername("");
    setUserPassword("");
    setUserPasswordConfirm("");
    setUserAutoGen(true);
    setShowUserForm(false);
  };

  const submit = async () => {
    if (!autoGen && password !== passwordConfirm) {
      toast.error(t("databases.passwordMismatch"));
      return;
    }
    if (!autoGen && passwordTooShort(password)) return;
    setSubmitting(true);
    try {
      const res = await dbApi.create({
        name: prefix + name,
        engine,
        username: prefix + username,
        password: autoGen ? undefined : password,
      });
      if (res.data?.password) {
        setIssuedPassword({ name: res.data.database.name, password: res.data.password, host: hostLabel(res.data.database) });
      } else {
        toast.success(t("databases.created"));
      }
      resetForm();
      await load();
      refreshQuota();
    } catch (e) {
      toast.error(errorText(e, t("databases.createFailed")));
    } finally {
      setSubmitting(false);
    }
  };

  const submitUser = async () => {
    if (!userAutoGen && userPassword !== userPasswordConfirm) {
      toast.error(t("databases.passwordMismatch"));
      return;
    }
    if (!userAutoGen && passwordTooShort(userPassword)) return;
    setSubmittingUser(true);
    try {
      const res = await dbUserApi.create({
        engine: userEngine,
        username: prefix + userUsername,
        password: userAutoGen ? undefined : userPassword,
      });
      if (res.data?.password) {
        setIssuedPassword({ name: res.data.user.username, password: res.data.password });
      } else {
        toast.success(t("databases.userCreated"));
      }
      resetUserForm();
      await load();
      refreshQuota();
    } catch (e) {
      toast.error(errorText(e, t("databases.userCreateFailed")));
    } finally {
      setSubmittingUser(false);
    }
  };

  const confirmDelete = async () => {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await dbApi.delete(deleteTarget.id);
      toast.success(t("databases.deleted"));
      setDeleteTarget(null);
      await load();
      refreshQuota();
    } catch (e) {
      toast.error(errorText(e, t("databases.deleteFailed")));
    } finally {
      setDeleting(false);
    }
  };

  const confirmDeleteUser = async () => {
    if (!deleteUserTarget) return;
    setDeleting(true);
    try {
      await dbUserApi.delete(deleteUserTarget.id);
      toast.success(t("databases.userDeleted"));
      setDeleteUserTarget(null);
      await load();
      refreshQuota();
    } catch (e) {
      toast.error(errorText(e, t("databases.userDeleteFailed")));
    } finally {
      setDeleting(false);
    }
  };

  const openRotatePassword = (db: Database) => {
    setRotateTarget(db);
    setRotateUserTarget(null);
    setRotateAutoGen(true);
    setRotatePassword("");
    setRotatePasswordConfirm("");
  };

  const openRotateUserPassword = (user: DatabaseUser) => {
    setRotateTarget(null);
    setRotateUserTarget(user);
    setRotateAutoGen(true);
    setRotatePassword("");
    setRotatePasswordConfirm("");
  };

  const closeRotatePassword = () => {
    setRotateTarget(null);
    setRotateUserTarget(null);
    setRotateAutoGen(true);
    setRotatePassword("");
    setRotatePasswordConfirm("");
  };

  const confirmRotatePassword = async () => {
    if (!rotateTarget && !rotateUserTarget) return;
    if (!rotateAutoGen && !rotatePassword) {
      toast.error(t("databases.passwordRequired"));
      return;
    }
    if (!rotateAutoGen && rotatePassword !== rotatePasswordConfirm) {
      toast.error(t("databases.passwordMismatch"));
      return;
    }
    if (!rotateAutoGen && passwordTooShort(rotatePassword)) return;
    setRotatingPassword(true);
    try {
      if (rotateTarget) {
        const res = await dbApi.rotatePassword(rotateTarget.id, {
          password: rotateAutoGen ? undefined : rotatePassword,
        });
        if (res.data?.password) {
          setIssuedPassword({ name: rotateTarget.name, password: res.data.password, host: hostLabel(rotateTarget) });
        } else {
          toast.success(t("databases.passwordRotated"));
        }
      }
      if (rotateUserTarget) {
        const res = await dbUserApi.rotatePassword(rotateUserTarget.id, {
          password: rotateAutoGen ? undefined : rotatePassword,
        });
        if (res.data?.password) {
          setIssuedPassword({ name: rotateUserTarget.username, password: res.data.password });
        } else {
          toast.success(t("databases.userPasswordRotated"));
        }
      }
      closeRotatePassword();
      await load();
    } catch (e) {
      toast.error(errorText(e, t("databases.passwordRotateFailed")));
    } finally {
      setRotatingPassword(false);
    }
  };

  const openGrantEditor = (user: DatabaseUser) => {
    const draft: Record<string, string[]> = {};
    for (const grant of user.grants || []) {
      draft[grant.database_id] = sortedPrivileges(grant.privileges || []);
    }
    setGrantTarget(user);
    setGrantDraft(draft);
  };

  const toggleGrantPrivilege = (databaseID: string, privilege: string) => {
    setGrantDraft((current) => {
      const selected = new Set(current[databaseID] || []);
      if (selected.has(privilege)) {
        selected.delete(privilege);
      } else if (privilege === "ALL") {
        selected.clear();
        selected.add("ALL");
      } else {
        selected.delete("ALL");
        selected.add(privilege);
      }
      return { ...current, [databaseID]: sortedPrivileges([...selected]) };
    });
  };

  const saveGrants = async () => {
    if (!grantTarget) return;
    const grants = Object.entries(grantDraft)
      .filter(([, privileges]) => privileges.length > 0)
      .map(([databaseID, privileges]) => ({ database_id: databaseID, privileges }));
    setSavingGrants(true);
    try {
      await dbUserApi.updateGrants(grantTarget.id, grants);
      toast.success(t("databases.grantsSaved"));
      setGrantTarget(null);
      setGrantDraft({});
      await load();
    } catch (e) {
      toast.error(errorText(e, t("databases.grantsSaveFailed")));
    } finally {
      setSavingGrants(false);
    }
  };

  const copyPassword = async (value: string) => {
    try {
      await navigator.clipboard.writeText(value);
      toast.success(t("databases.passwordCopied"));
    } catch {
      toast.error(t("databases.copyFailed"));
    }
  };

  const markDumpBusy = (id: string, mode: "export" | "import" | null) => {
    setDumpBusy((current) => {
      const next = { ...current };
      if (mode) {
        next[id] = mode;
      } else {
        delete next[id];
      }
      return next;
    });
  };

  const exportDatabase = async (db: Database) => {
    markDumpBusy(db.id, "export");
    try {
      const res = await dbApi.exportDump(db.id);
      const url = URL.createObjectURL(res.blob);
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = res.filename || `${db.name}.sql`;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
      toast.success(t("databases.exported"));
    } catch (e) {
      toast.error(errorText(e, t("databases.exportFailed")));
    } finally {
      markDumpBusy(db.id, null);
    }
  };

  const openImportPicker = (db: Database) => {
    importTargetRef.current = db;
    window.setTimeout(() => importInputRef.current?.click(), 0);
  };

  // The picked file waits for a confirmation: an import cannot be undone.
  const chooseImportFile = (file: File | undefined) => {
    const db = importTargetRef.current;
    importTargetRef.current = null;
    if (!file || !db) return;
    if (file.size > IMPORT_LIMIT_BYTES) {
      toast.error(t("errors.database_import_too_large"));
      return;
    }
    setPendingImport({ db, file });
  };

  const importDatabase = async () => {
    if (!pendingImport) return;
    const { db: target, file } = pendingImport;
    markDumpBusy(target.id, "import");
    try {
      await dbApi.importDump(target.id, file);
      toast.success(t("databases.imported"));
      setPendingImport(null);
      await load();
    } catch (e) {
      toast.error(errorText(e, t("databases.importFailed")));
    } finally {
      markDumpBusy(target.id, null);
    }
  };

  const importing = !!pendingImport && dumpBusy[pendingImport.db.id] === "import";
  const grantDatabases = grantTarget
    ? list.filter((db) => engineFamily(db.engine) === engineFamily(grantTarget.engine))
    : [];

  return (
    <div className="space-y-6">
      <input
        ref={importInputRef}
        type="file"
        accept=".sql,.dump,.txt,application/sql,text/plain"
        className="hidden"
        onChange={(event) => {
          const file = event.target.files?.[0];
          event.target.value = "";
          chooseImportFile(file);
        }}
      />
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-2xl font-bold">{t("databases.title")}</h2>
        <div className="flex flex-wrap gap-2">
          <Button
            size="sm"
            variant="outline"
            onClick={() => setShowUserForm((s) => !s)}
            disabled={databaseUsersAtLimit}
            title={databaseUsersAtLimit ? remainingLabel("database_users") : undefined}
          >
            <UserPlus className="h-4 w-4 mr-1" />
            {t("databases.addUser")}
          </Button>
          <Button
            size="sm"
            onClick={() => setShowForm((s) => !s)}
            disabled={databasesAtLimit}
            title={databasesAtLimit ? remainingLabel("databases") : undefined}
          >
            <Plus className="h-4 w-4 mr-1" />
            {t("databases.addDatabase")}
          </Button>
        </div>
      </div>

      <p className="text-sm text-muted-foreground">{t("databases.intro")}</p>
      {databasesAtLimit && (
        <p className="text-sm text-muted-foreground">{t("databases.limitReached")}: {remainingLabel("databases")}</p>
      )}
      {databaseUsersAtLimit && (
        <p className="text-sm text-muted-foreground">{t("databases.userLimitReached")}: {remainingLabel("database_users")}</p>
      )}
      {quotaError && <p className="text-sm text-muted-foreground">{quotaError}</p>}

      {showForm && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("databases.addDatabase")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            {namingError && <ErrorBanner message={namingError} onRetry={() => void loadNaming()} />}
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              <div className="space-y-1">
                <Label htmlFor="db-name">{t("databases.name")}</Label>
                <PrefixedInput id="db-name" prefix={prefix} value={name} onChange={setName} placeholder="blog" />
                <p className="text-xs text-muted-foreground">{t("databases.nameHint")}</p>
              </div>
              <div className="space-y-1">
                <Label htmlFor="db-engine">{t("databases.engine")}</Label>
                <Select value={engine} onValueChange={setEngine}>
                  <SelectTrigger id="db-engine">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {ENGINES.map((item) => (
                      <SelectItem key={item} value={item}>{engineLabel(item)}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1">
                <Label htmlFor="db-owner">{t("databases.username")}</Label>
                <PrefixedInput id="db-owner" prefix={prefix} value={username} onChange={setUsername} placeholder="blog_user" />
                <p className="text-xs text-muted-foreground">{t("databases.usernameHint")}</p>
              </div>
              <div className="space-y-1">
                <Label>{t("databases.password")}</Label>
                <div className="flex items-center gap-2">
                  <input
                    type="checkbox"
                    id="db-autogen"
                    checked={autoGen}
                    onChange={(e) => setAutoGen(e.target.checked)}
                  />
                  <label htmlFor="db-autogen" className="text-xs text-muted-foreground">
                    {t("databases.autoGenerate")}
                  </label>
                </div>
                {!autoGen && (
                  <>
                    <Input
                      type="password"
                      autoComplete="new-password"
                      aria-label={t("databases.password")}
                      value={password}
                      onChange={(e) => setPassword(e.target.value)}
                      placeholder={t("databases.passwordPlaceholder")}
                    />
                    <Input
                      type="password"
                      autoComplete="new-password"
                      aria-label={t("databases.confirmPassword")}
                      value={passwordConfirm}
                      onChange={(e) => setPasswordConfirm(e.target.value)}
                      placeholder={t("databases.confirmPasswordPlaceholder")}
                    />
                  </>
                )}
              </div>
            </div>
            <div className="flex justify-end gap-2">
              <Button variant="outline" onClick={resetForm} disabled={submitting}>{t("common.cancel")}</Button>
              <Button onClick={submit} disabled={submitting || !prefix || !name || !username || (!autoGen && !password) || databasesAtLimit}>
                {submitting ? t("common.loading") : t("databases.create")}
              </Button>
            </div>
          </CardContent>
        </Card>
      )}

      {showUserForm && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("databases.addUser")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            {namingError && <ErrorBanner message={namingError} onRetry={() => void loadNaming()} />}
            <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
              <div className="space-y-1">
                <Label htmlFor="db-user-engine">{t("databases.engine")}</Label>
                <Select value={userEngine} onValueChange={setUserEngine}>
                  <SelectTrigger id="db-user-engine">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {ENGINES.map((item) => (
                      <SelectItem key={item} value={item}>{engineLabel(item)}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1">
                <Label htmlFor="db-user-username">{t("databases.username")}</Label>
                <PrefixedInput id="db-user-username" prefix={prefix} value={userUsername} onChange={setUserUsername} placeholder="reader" />
                <p className="text-xs text-muted-foreground">{t("databases.usernameHint")}</p>
              </div>
              <div className="space-y-1">
                <Label>{t("databases.password")}</Label>
                <div className="flex items-center gap-2">
                  <input
                    type="checkbox"
                    id="db-user-autogen"
                    checked={userAutoGen}
                    onChange={(e) => setUserAutoGen(e.target.checked)}
                  />
                  <label htmlFor="db-user-autogen" className="text-xs text-muted-foreground">
                    {t("databases.autoGenerate")}
                  </label>
                </div>
                {!userAutoGen && (
                  <>
                    <Input
                      type="password"
                      autoComplete="new-password"
                      aria-label={t("databases.password")}
                      value={userPassword}
                      onChange={(e) => setUserPassword(e.target.value)}
                      placeholder={t("databases.passwordPlaceholder")}
                    />
                    <Input
                      type="password"
                      autoComplete="new-password"
                      aria-label={t("databases.confirmPassword")}
                      value={userPasswordConfirm}
                      onChange={(e) => setUserPasswordConfirm(e.target.value)}
                      placeholder={t("databases.confirmPasswordPlaceholder")}
                    />
                  </>
                )}
              </div>
            </div>
            <div className="flex justify-end gap-2">
              <Button variant="outline" onClick={resetUserForm} disabled={submittingUser}>{t("common.cancel")}</Button>
              <Button onClick={submitUser} disabled={submittingUser || !prefix || !userUsername || (!userAutoGen && !userPassword) || databaseUsersAtLimit}>
                {submittingUser ? t("common.loading") : t("databases.createUser")}
              </Button>
            </div>
          </CardContent>
        </Card>
      )}

      <section className="space-y-3">
        <div className="flex items-center justify-between">
          <h3 className="text-base font-semibold">{t("databases.databasesTitle")}</h3>
          {!loadError && <span className="text-xs text-muted-foreground">{list.length}</span>}
        </div>

        {loadError && <ErrorBanner message={loadError} onRetry={() => void load()} />}
        {loadError && list.length === 0 ? null : loading && list.length === 0 ? (
          <PageLoader />
        ) : list.length === 0 ? (
          <EmptyState
            icon={DatabaseIcon}
            title={t("databases.emptyTitle")}
            description={t("databases.emptyDescription")}
            action={
              <Button onClick={() => setShowForm(true)}>
                <Plus className="h-4 w-4 mr-1" />
                {t("databases.create")}
              </Button>
            }
          />
        ) : (
          <div className="rounded border overflow-x-auto">
            <table className="w-full text-sm">
              <thead className="bg-muted/50">
                <tr className="text-left">
                  <th className="p-2 font-medium">{t("databases.col.name")}</th>
                  <th className="p-2 font-medium">{t("databases.col.engine")}</th>
                  <th className="p-2 font-medium">{t("databases.col.username")}</th>
                  <th className="p-2 font-medium">{t("databases.col.host")}</th>
                  <th className="p-2 font-medium">{t("databases.col.created")}</th>
                  <th className="p-2 font-medium text-right">{t("databases.col.actions")}</th>
                </tr>
              </thead>
              <tbody>
                {list.map((db) => (
                  <tr key={db.id} className="border-t">
                    <td className="p-2 font-mono text-sm">{db.name}</td>
                    <td className="p-2 text-xs">{engineLabel(db.engine)}</td>
                    <td className="p-2 font-mono text-xs">{db.username}</td>
                    <td className="p-2 font-mono text-xs">{hostLabel(db) || NO_VALUE}</td>
                    <td className="p-2 text-xs text-muted-foreground">
                      {formatDate(db.created_at)}
                    </td>
                    <td className="p-2 text-right">
                      <div className="flex justify-end gap-1">
                        <IconButton
                          tooltip={dumpBusy[db.id] === "export" ? t("databases.exporting") : t("databases.export")}
                          onClick={() => void exportDatabase(db)}
                          disabled={!!dumpBusy[db.id]}
                        >
                          {dumpBusy[db.id] === "export" ? (
                            <Loader2 className="h-3.5 w-3.5 animate-spin" />
                          ) : (
                            <Download className="h-3.5 w-3.5" />
                          )}
                        </IconButton>
                        <IconButton
                          tooltip={dumpBusy[db.id] === "import" ? t("databases.importing") : t("databases.import")}
                          onClick={() => openImportPicker(db)}
                          disabled={!!dumpBusy[db.id]}
                        >
                          {dumpBusy[db.id] === "import" ? (
                            <Loader2 className="h-3.5 w-3.5 animate-spin" />
                          ) : (
                            <Upload className="h-3.5 w-3.5" />
                          )}
                        </IconButton>
                        <IconButton tooltip={t("databases.rotatePassword")} onClick={() => openRotatePassword(db)}>
                          <KeyRound className="h-3.5 w-3.5" />
                        </IconButton>
                        <IconButton tooltip={t("databases.delete")} onClick={() => setDeleteTarget(db)}>
                          <Trash2 className="h-3.5 w-3.5" />
                        </IconButton>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="space-y-3">
        <div className="flex items-center justify-between">
          <div>
            <h3 className="text-base font-semibold">{t("databases.usersTitle")}</h3>
            <p className="text-xs text-muted-foreground">{t("databases.usersIntro")}</p>
          </div>
          {!loadError && <span className="text-xs text-muted-foreground">{users.length}</span>}
        </div>

        {loadError && users.length === 0 ? null : loading && users.length === 0 ? (
          <PageLoader />
        ) : users.length === 0 ? (
          <EmptyState
            icon={Users}
            title={t("databases.usersEmptyTitle")}
            description={t("databases.usersEmptyDescription")}
            action={
              <Button onClick={() => setShowUserForm(true)}>
                <UserPlus className="h-4 w-4 mr-1" />
                {t("databases.createUser")}
              </Button>
            }
          />
        ) : (
          <div className="rounded border overflow-x-auto">
            <table className="w-full text-sm">
              <thead className="bg-muted/50">
                <tr className="text-left">
                  <th className="p-2 font-medium">{t("databases.col.username")}</th>
                  <th className="p-2 font-medium">{t("databases.col.engine")}</th>
                  <th className="p-2 font-medium">{t("databases.col.grants")}</th>
                  <th className="p-2 font-medium text-right">{t("databases.col.actions")}</th>
                </tr>
              </thead>
              <tbody>
                {users.map((user) => (
                  <tr key={user.id} className="border-t">
                    <td className="p-2 font-mono text-sm">{user.username}</td>
                    <td className="p-2 text-xs">{engineLabel(user.engine)}</td>
                    <td className="p-2 text-xs">
                      {(user.grants || []).length === 0 ? (
                        <span className="text-muted-foreground">{t("databases.noGrants")}</span>
                      ) : (
                        <div className="space-y-1">
                          {(user.grants || []).map((grant) => (
                            <div key={grant.database_id}>
                              <span className="font-mono">{grant.database_name}</span>
                              <span className="text-muted-foreground">: {grant.privileges.join(", ")}</span>
                            </div>
                          ))}
                        </div>
                      )}
                    </td>
                    <td className="p-2 text-right">
                      <div className="flex justify-end gap-1">
                        <IconButton tooltip={t("databases.editGrants")} onClick={() => openGrantEditor(user)}>
                          <ShieldCheck className="h-3.5 w-3.5" />
                        </IconButton>
                        <IconButton tooltip={t("databases.rotatePassword")} onClick={() => openRotateUserPassword(user)}>
                          <KeyRound className="h-3.5 w-3.5" />
                        </IconButton>
                        <IconButton tooltip={t("databases.deleteUser")} onClick={() => setDeleteUserTarget(user)}>
                          <Trash2 className="h-3.5 w-3.5" />
                        </IconButton>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <AlertDialog open={!!grantTarget} onOpenChange={(open) => !open && !savingGrants && setGrantTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("databases.editGrantsTitle", { name: grantTarget?.username })}</AlertDialogTitle>
            <AlertDialogDescription>{t("databases.editGrantsDesc")}</AlertDialogDescription>
          </AlertDialogHeader>
          {grantDatabases.length === 0 ? (
            <div className="rounded border bg-muted/30 p-3 text-sm text-muted-foreground">
              {t("databases.noGrantTargets")}
            </div>
          ) : (
            <div className="max-h-[55vh] space-y-4 overflow-y-auto pr-1">
              {grantDatabases.map((db) => (
                <div key={db.id} className="space-y-2 rounded border p-3">
                  <div className="flex items-center justify-between gap-3">
                    <span className="font-mono text-sm">{db.name}</span>
                    <span className="text-xs text-muted-foreground">{engineLabel(db.engine)}</span>
                  </div>
                  <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
                    {PRIVILEGES.map((privilege) => (
                      <label key={privilege} className="flex items-center gap-2 rounded border px-2 py-1.5 text-xs">
                        <input
                          type="checkbox"
                          checked={(grantDraft[db.id] || []).includes(privilege)}
                          onChange={() => toggleGrantPrivilege(db.id, privilege)}
                        />
                        <span className="font-mono">{privilege}</span>
                      </label>
                    ))}
                  </div>
                </div>
              ))}
            </div>
          )}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={savingGrants}>{t("common.cancel")}</AlertDialogCancel>
            <Button onClick={saveGrants} disabled={savingGrants || !grantTarget}>
              {savingGrants ? t("common.saving") : t("databases.saveGrants")}
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!rotateTarget || !!rotateUserTarget} onOpenChange={(open) => !open && !rotatingPassword && closeRotatePassword()}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("databases.rotatePasswordTitle", { name: rotateTarget?.name || rotateUserTarget?.username })}</AlertDialogTitle>
            <AlertDialogDescription>{t("databases.rotatePasswordDesc")}</AlertDialogDescription>
          </AlertDialogHeader>
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault();
              void confirmRotatePassword();
            }}
          >
            <div className="space-y-3">
              <div className="flex items-center gap-2">
                <input
                  type="checkbox"
                  id="db-rotate-autogen"
                  checked={rotateAutoGen}
                  onChange={(e) => setRotateAutoGen(e.target.checked)}
                />
                <label htmlFor="db-rotate-autogen" className="text-sm text-muted-foreground">
                  {t("databases.autoGenerate")}
                </label>
              </div>
              {!rotateAutoGen && (
                <div className="space-y-3">
                  <div className="space-y-1.5">
                    <Label htmlFor="db-rotate-password">{t("databases.newPassword")}</Label>
                    <Input
                      id="db-rotate-password"
                      type="password"
                      autoComplete="new-password"
                      value={rotatePassword}
                      onChange={(e) => setRotatePassword(e.target.value)}
                      placeholder={t("databases.passwordPlaceholder")}
                    />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="db-rotate-password-confirm">{t("databases.confirmPassword")}</Label>
                    <Input
                      id="db-rotate-password-confirm"
                      type="password"
                      autoComplete="new-password"
                      value={rotatePasswordConfirm}
                      onChange={(e) => setRotatePasswordConfirm(e.target.value)}
                      placeholder={t("databases.confirmPasswordPlaceholder")}
                    />
                  </div>
                </div>
              )}
            </div>
            <AlertDialogFooter>
              <AlertDialogCancel type="button" disabled={rotatingPassword}>{t("common.cancel")}</AlertDialogCancel>
              <Button type="submit" disabled={rotatingPassword || (!rotateAutoGen && !rotatePassword)}>
                {rotatingPassword ? t("common.saving") : t("databases.rotatePassword")}
              </Button>
            </AlertDialogFooter>
          </form>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!pendingImport} onOpenChange={(open) => !open && !importing && setPendingImport(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle className="break-all">
              {t("databases.importTitle", { file: pendingImport?.file.name, name: pendingImport?.db.name })}
            </AlertDialogTitle>
            <AlertDialogDescription>{t("databases.importDesc")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={importing}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={importing}
              onClick={(e) => {
                // Stay open until the import ends, so a failure keeps the chosen file for another try.
                e.preventDefault();
                void importDatabase();
              }}
            >
              {importing ? t("databases.importing") : t("databases.importConfirm")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("databases.confirmDeleteTitle")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("databases.confirmDeleteDesc", { name: deleteTarget?.name })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                // Stay open until the request ends, so a failure is not lost behind a closed dialog.
                e.preventDefault();
                void confirmDelete();
              }}
            >
              {deleting ? t("databases.deleting") : t("databases.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!deleteUserTarget} onOpenChange={(open) => !open && !deleting && setDeleteUserTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("databases.confirmDeleteUserTitle")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("databases.confirmDeleteUserDesc", { name: deleteUserTarget?.username })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                e.preventDefault();
                void confirmDeleteUser();
              }}
            >
              {deleting ? t("databases.deleting") : t("databases.deleteUser")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!issuedPassword} onOpenChange={(open) => !open && setIssuedPassword(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("databases.passwordRevealTitle", { name: issuedPassword?.name })}</AlertDialogTitle>
            <AlertDialogDescription>{t("databases.passwordRevealDesc")}</AlertDialogDescription>
          </AlertDialogHeader>
          <div className="rounded border bg-muted/30 p-3 font-mono text-sm break-all">
            {issuedPassword?.password}
          </div>
          {issuedPassword?.host && (
            <p className="text-sm">
              <span className="text-muted-foreground">{t("databases.col.host")}: </span>
              <span className="font-mono break-all">{issuedPassword.host}</span>
            </p>
          )}
          <AlertDialogFooter>
            <Button variant="outline" onClick={() => issuedPassword && copyPassword(issuedPassword.password)}>
              <Copy className="h-4 w-4 mr-1" />
              {t("databases.copyPassword")}
            </Button>
            <AlertDialogAction onClick={() => setIssuedPassword(null)}>{t("databases.done")}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
