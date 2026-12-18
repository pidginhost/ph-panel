import { apiGet, apiPost, apiPut, apiDelete } from "@phpanel/core-shared/lib/api/client";
import { createCpanelMigrationsApi } from "@phpanel/core-shared/lib/api/cpanel-migrations";
import type { Account, AuditLog, Plan, Domain, EmailAccount } from "@phpanel/core-shared/lib/types";

// cPanel account imports. Same factory as the owner panel; the reseller
// mount forces the job's owner to the caller, so no owner field is sent.
export const cpanelMigrations = createCpanelMigrationsApi("/api/reseller");

// A row of the reseller account list: the account plus its login.
export type ResellerAccount = Account & { username?: string; email?: string };

export const accounts = {
  list: (page = 1) => apiGet<ResellerAccount[]>(`/api/reseller/accounts?page=${page}&per_page=100`),
  get: (id: string) => apiGet<Account>(`/api/reseller/accounts/${id}`),
  create: (data: { username: string; email: string; first_name?: string; last_name?: string; password: string; plan_id?: string; main_domain: string; display_name?: string }) =>
    apiPost<Account>("/api/reseller/accounts", data),
  update: (id: string, data: Partial<Account>) => apiPut<Account>(`/api/reseller/accounts/${id}`, data),
  suspend: (id: string) => apiPost<void>(`/api/reseller/accounts/${id}/suspend`, {}),
  activate: (id: string) => apiPost<void>(`/api/reseller/accounts/${id}/activate`, {}),
  changePlan: (id: string, planId: string) => apiPut<void>(`/api/reseller/accounts/${id}/plan`, { plan_id: planId }),
  impersonate: (id: string) => apiPost<{ handoff_code: string; account_url: string }>(`/api/reseller/accounts/${id}/impersonate`, {}),
};

export const resellerDomains = {
  list: (page = 1) => apiGet<Domain[]>(`/api/reseller/domains?page=${page}&per_page=100`),
};

export const resellerEmails = {
  list: (page = 1) => apiGet<EmailAccount[]>(`/api/reseller/emails?page=${page}&per_page=100`),
};

export const plans = {
  list: (page = 1) => apiGet<Plan[]>(`/api/reseller/plans?page=${page}&per_page=100`),
  get: (id: string) => apiGet<Plan & { account_count: number }>(`/api/reseller/plans/${id}`),
  create: (data: Partial<Plan>) => apiPost<Plan>("/api/reseller/plans", data),
  update: (id: string, data: Partial<Plan>) => apiPut<Plan>(`/api/reseller/plans/${id}`, data),
  delete: (id: string) => apiDelete(`/api/reseller/plans/${id}`),
};

export const auditLogs = {
  list: (params?: { page?: number; action?: string; resource_type?: string; since?: string; until?: string }) => {
    const sp = new URLSearchParams();
    if (params?.page) sp.set("page", String(params.page));
    if (params?.action) sp.set("action", params.action);
    if (params?.resource_type) sp.set("resource_type", params.resource_type);
    if (params?.since) sp.set("since", params.since);
    if (params?.until) sp.set("until", params.until);
    return apiGet<AuditLog[]>(`/api/reseller/audit-logs?${sp.toString()}`);
  },
};
