import { apiGet, apiPost, apiPut } from "@phpanel/core-shared/lib/api/client";
import type { Account, Plan } from "@phpanel/core-shared/lib/types";

export const accounts = {
  list: (page = 1) => apiGet<Account[]>(`/api/reseller/accounts?page=${page}`),
  get: (id: string) => apiGet<Account>(`/api/reseller/accounts/${id}`),
  create: (data: { username: string; email: string; password: string; plan_id?: string; main_domain: string; display_name?: string }) =>
    apiPost<Account>("/api/reseller/accounts", data),
  update: (id: string, data: Partial<Account>) => apiPut<Account>(`/api/reseller/accounts/${id}`, data),
  suspend: (id: string) => apiPost<void>(`/api/reseller/accounts/${id}/suspend`, {}),
  activate: (id: string) => apiPost<void>(`/api/reseller/accounts/${id}/activate`, {}),
  changePlan: (id: string, planId: string) => apiPut<void>(`/api/reseller/accounts/${id}/plan`, { plan_id: planId }),
  impersonate: (id: string) => apiPost<{ handoff_code: string; account_url: string }>(`/api/reseller/accounts/${id}/impersonate`, {}),
};

export const plans = {
  list: (page = 1) => apiGet<Plan[]>(`/api/reseller/plans?page=${page}`),
};
