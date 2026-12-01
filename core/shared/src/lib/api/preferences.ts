import { apiGet, apiPut } from "./client";

// /api/auth/me serves every signed-in role; /api/account/* refuses owners
// and resellers.
export const preferences = {
  get: (app: string) => apiGet<Record<string, unknown>>(`/api/auth/me/preferences/${app}`),
  set: (app: string, data: Record<string, unknown>) => apiPut(`/api/auth/me/preferences/${app}`, data),
};
