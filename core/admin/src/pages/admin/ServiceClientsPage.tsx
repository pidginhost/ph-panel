import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { apiGet, apiPost, apiPatch, apiDelete, fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import type { Node, Plan, User } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { nodes, plans, resellers } from "../../lib/api/admin";

const path = "/api/admin/service-clients";
type Client = {
  id: string;
  name: string;
  paused: boolean;
  reseller_id?: string;
  owner_id?: string;
  additional_plan_ids?: string[];
  node_id?: string;
  plan_id: string;
  removals_per_hour: number;
  site_removals_per_hour: number;
  credentials: { id: string; last_four: string; allowed_cidrs: string[]; revoked_at?: string; expires_at?: string }[];
};

export function ServiceClientsPage() {
  const { t } = useTranslation();
  const [clients, setClients] = useState<Client[]>([]);
  const [users, setUsers] = useState<User[]>([]);
  const [packages, setPackages] = useState<Plan[]>([]);
  const owner = useAuthStore(s => s.user);
  const [direct, setDirect] = useState(true);
  const [fleet, setFleet] = useState<Node[]>([]);
  const [reseller, setReseller] = useState("");
  const [busy, setBusy] = useState(false);
  const [secret, setSecret] = useState<{id: string; value: string}>();
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    Promise.all([apiGet<Client[]>(path), fetchAllPages(resellers.list,signal), fetchAllPages(plans.list,signal), fetchAllPages(nodes.list,signal)])
      .then(([result, people, list, servers]) => {
        if (signal.aborted) return;
        setFleet(servers.filter(n => n.status === "active" && n.node_type === "static" && !n.revoked_at));
        setClients(result.data ?? []);
        setUsers(people.filter(u => u.status === "active"));
        setPackages(list.filter(p => p.kind === "static"));
      })
      .catch(() => { if (!signal.aborted) setFailed(true); });
    return () => controller.abort();
  }, []);

  async function change(action: () => Promise<unknown>) {
    setFailed(false);
    setBusy(true);
    try {
      await action();
      setClients((await apiGet<Client[]>(path)).data ?? []);
    } catch { setFailed(true); }
    finally { setBusy(false); }
  }

  return <div className="max-w-4xl space-y-6">
    <header className="space-y-2">
      <h1 className="text-2xl font-semibold">{t("nav.serviceClients")}</h1>
      <p className="text-sm text-muted-foreground">{t("billing.intro")}</p>
    </header>
    {failed && <p role="alert" className="text-destructive">{t("billing.error")}</p>}
    <Card>
      <CardHeader><CardTitle>{t("billing.new")}</CardTitle></CardHeader>
      <CardContent>
        <form className="flex flex-wrap items-end gap-3 text-sm" onSubmit={event => {
          event.preventDefault();
          const form = event.currentTarget;
          const values = Object.fromEntries(new FormData(form));
          void change(async () => { await apiPost(path, values); form.reset(); setReseller(""); });
        }}>
          <label>{t("billing.name")}<Input name="name" required maxLength={100} /></label>
          <label>{t("billing.provider")}
            <select className="block h-9 rounded-md border bg-background px-2" value={direct ? "direct" : "reseller"} onChange={event => {
              setDirect(event.target.value === "direct");
              setReseller("");
            }}>
              <option value="direct">{t("billing.direct")}</option>
              <option value="reseller">{t("billing.reseller")}</option>
            </select>
          </label>
          {direct ? <label key="node">{t("billing.node")}
            <select className="block h-9 rounded-md border bg-background px-2" name="node_id" required>
              <option value="">—</option>
              {fleet.map(n => <option key={n.id} value={n.id}>{n.name}</option>)}
            </select>
          </label> : <label key="reseller">{t("billing.reseller")}
            <select className="block h-9 rounded-md border bg-background px-2" required name="reseller_id" value={reseller} onChange={event => setReseller(event.target.value)}>
              <option value="">—</option>
              {users.map(u => <option key={u.id} value={u.id}>{u.username}</option>)}
            </select>
          </label>}
          <label>{t(direct ? "billing.ownPlan" : "billing.plan")}
            <select key={direct ? "owner" : reseller} required name="plan_id" className="block h-9 w-full rounded-md border bg-background px-2">
              <option value="">—</option>
              {packages.filter(p => p.created_by && p.created_by === (direct ? owner?.id : reseller)).map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
            </select>
          </label>
          <Button type="submit" disabled={busy}>{t("billing.create")}</Button>
        </form>
      </CardContent>
    </Card>
    {clients.map(c => {
      const url = path + "/" + c.id;
      const keys = url + "/credentials";
      return <Card key={c.id}>
        <CardHeader className="flex items-center justify-between gap-3">
          <div className="space-y-1">
            <CardTitle>{c.name}</CardTitle>
            <p className="text-sm text-muted-foreground">{c.node_id ? t("billing.direct") + " · " + (fleet.find(n => n.id === c.node_id)?.name ?? c.node_id) : (users.find(u => u.id === c.reseller_id)?.username ?? c.reseller_id)} · {packages.find(p => p.id === c.plan_id)?.name ?? c.plan_id}</p>
          </div>
          <Button variant="outline" disabled={busy} onClick={() => {
            if (c.paused || window.confirm(t("billing.confirmPause"))) void change(() => apiPatch(url, { paused: !c.paused }));
          }}>{t(c.paused ? "billing.resume" : "billing.pause")}</Button>
        </CardHeader>
        <CardContent className="space-y-5 text-sm">
          {c.owner_id && c.owner_id === owner?.id && <form key={c.additional_plan_ids?.join(",")} onSubmit={event => {
            event.preventDefault();
            const ids = new FormData(event.currentTarget).getAll("plan");
            void change(() => apiPatch(url, { additional_plan_ids: ids }));
          }}>
            <fieldset disabled={busy} className="space-y-2">
              <legend className="font-medium">{t("billing.extraPlans")}</legend>
              <p className="text-muted-foreground">{t("billing.planGrant")}</p>
              {packages.filter(p => p.created_by === c.owner_id && p.id !== c.plan_id).map(p => (
                <label key={p.id} className="flex items-center gap-2">
                  <input type="checkbox" name="plan" value={p.id} defaultChecked={c.additional_plan_ids?.includes(p.id)} />
                  {p.name}
                </label>
              ))}
              <Button size="sm" type="submit">{t("billing.savePlans")}</Button>
            </fieldset>
          </form>}
          {c.credentials.map(k => <div key={k.id} className="flex flex-wrap items-center gap-3 border-b pb-3">
            <code>••••{k.last_four}</code>
            <span className="grow">{k.allowed_cidrs.join(", ")}</span>
            {k.expires_at && <time>{new Date(k.expires_at).toLocaleString()}</time>}
            {k.revoked_at ? t("billing.revoked") :
              <Button variant="outline" size="sm" disabled={busy} onClick={() => {
                if (window.confirm(t("billing.confirm"))) void change(async () => {
                  await apiDelete(keys + "/" + k.id); setSecret(undefined);
                });
              }}>{t("billing.revoke")}</Button>}
          </div>)}
          {secret?.id === c.id && <div role="status" className="space-y-2 rounded-md border p-3">
            <p>{t("billing.secret")}</p>
            <code className="block select-all break-all">{secret.value}</code>
            <Button onClick={() => setSecret(undefined)} size="sm">{t("billing.hide")}</Button>
          </div>}
          <form className="flex flex-wrap items-end gap-3" onSubmit={event => {
            event.preventDefault();
            const data = new FormData(event.currentTarget);
            const expires = String(data.get("expires"));
            void change(async () => {
              const result = await apiPost<{ secret: string }>(keys, {
                allowed_cidrs: String(data.get("allow")).split(",").map(x => x.trim()),
                expires_at: expires ? new Date(expires).toISOString() : null,
              });
              if (result.data) setSecret({ id: c.id, value: result.data.secret });
            });
          }}>
            <label className="grow">{t("billing.allow")}<Input name="allow" required placeholder="192.0.2.1/32" /></label>
            <label>{t("billing.expires")}<Input type="datetime-local" name="expires" /></label>
            <Button disabled={busy || !!secret} type="submit">{t("billing.issue")}</Button>
          </form>
          <form className="flex flex-wrap items-end gap-3 border-t pt-4" onSubmit={event => {
            event.preventDefault();
            const data = new FormData(event.currentTarget);
            void change(() => apiPatch(url,{ removals_per_hour: Number(data.get("accounts")), site_removals_per_hour: Number(data.get("sites")) }));
          }}>
            <span className="grow self-center font-medium">{t("billing.limit")}</span>
            <label>{t("billing.accounts")}<Input className="w-24" type="number" min={1} required name="accounts" defaultValue={c.removals_per_hour}/></label>
            <label>{t("billing.sites")}<Input className="w-24" type="number" min={1} required name="sites" defaultValue={c.site_removals_per_hour}/></label>
            <Button variant="outline" disabled={busy} type="submit">{t("billing.save")}</Button>
          </form>
        </CardContent>
      </Card>;
    })}
  </div>;
}
