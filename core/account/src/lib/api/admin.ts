import { apiGet, apiPost, apiPut, apiDelete } from "@phpanel/core-shared/lib/api/client";
import type { Plan, User, Account, AuditLog, Node, NodeService } from "@phpanel/core-shared/lib/types";

export const plans = {
  list: (page = 1) => apiGet<Plan[]>(`/api/admin/plans?page=${page}`),
  get: (id: string) => apiGet<Plan & { account_count: number }>(`/api/admin/plans/${id}`),
  create: (data: Partial<Plan>) => apiPost<Plan>("/api/admin/plans", data),
  update: (id: string, data: Partial<Plan>) => apiPut<Plan>(`/api/admin/plans/${id}`, data),
  delete: (id: string) => apiDelete(`/api/admin/plans/${id}`),
};

export const resellers = {
  list: (page = 1) => apiGet<User[]>(`/api/admin/resellers?page=${page}`),
  get: (id: string) => apiGet<User>(`/api/admin/resellers/${id}`),
  create: (data: { username: string; email: string; password: string; display_name: string }) =>
    apiPost<User>("/api/admin/resellers", data),
  update: (id: string, data: Partial<User>) => apiPut<User>(`/api/admin/resellers/${id}`, data),
  delete: (id: string) => apiDelete(`/api/admin/resellers/${id}`),
};

export const accounts = {
  listAll: (page = 1) => apiGet<Account[]>(`/api/admin/accounts?page=${page}`),
};

export const nodes = {
  list: (page = 1) => apiGet<(Node & { account_count: number })[]>(`/api/admin/nodes?page=${page}`),
  get: (id: string) => apiGet<{ node: Node; services: NodeService[]; account_count: number }>(`/api/admin/nodes/${id}`),
  create: (data: Partial<Node>) => apiPost<Node>("/api/admin/nodes", data),
  update: (id: string, data: Partial<Node>) => apiPut<Node>(`/api/admin/nodes/${id}`, data),
  delete: (id: string) => apiDelete(`/api/admin/nodes/${id}`),
  createService: (nodeId: string, data: Partial<NodeService>) =>
    apiPost<NodeService>(`/api/admin/nodes/${nodeId}/services`, data),
  updateService: (nodeId: string, serviceId: string, data: Partial<NodeService>) =>
    apiPut<NodeService>(`/api/admin/nodes/${nodeId}/services/${serviceId}`, data),
  deleteService: (nodeId: string, serviceId: string) =>
    apiDelete(`/api/admin/nodes/${nodeId}/services/${serviceId}`),
};

export const users = {
  list: (params?: { page?: number; role?: string }) => {
    const sp = new URLSearchParams();
    if (params?.page) sp.set("page", String(params.page));
    if (params?.role) sp.set("role", params.role);
    return apiGet<User[]>(`/api/admin/users?${sp.toString()}`);
  },
  impersonate: (id: string) => apiPost<{ handoff_code: string; account_url: string }>(`/api/admin/impersonate/${id}`, {}),
};

export const stats = {
  get: () => apiGet<{ total_accounts: number; total_resellers: number; total_disk_used_mb: number; total_bandwidth_used_mb: number }>("/api/admin/stats"),
};

export const auditLogs = {
  list: (params?: { page?: number; action?: string; resource_type?: string; user_id?: string; since?: string; until?: string }) => {
    const sp = new URLSearchParams();
    if (params?.page) sp.set("page", String(params.page));
    if (params?.action) sp.set("action", params.action);
    if (params?.resource_type) sp.set("resource_type", params.resource_type);
    if (params?.user_id) sp.set("user_id", params.user_id);
    if (params?.since) sp.set("since", params.since);
    if (params?.until) sp.set("until", params.until);
    return apiGet<AuditLog[]>(`/api/admin/audit-logs?${sp.toString()}`);
  },
};
