// Mail-filter data hooks.
//
// Filters are a replace-not-merge model: Filter/set always carries the
// full desired set, which the panel validates, stores, and reprovisions
// into the managed Sieve script. useFilters reads the current set;
// useReplaceFilters writes the whole set back and seeds the cache with
// the canonical (id-assigned, normalised) list returned by Filter/set.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import type { MailFilter, FilterGetOut, FilterSetOut } from "@/lib/types";

export const FILTERS_QUERY_KEY = ["filters"] as const;

export function useFilters() {
  return useQuery({
    queryKey: FILTERS_QUERY_KEY,
    queryFn: async () => {
      const res = await call<FilterGetOut>("Filter/get");
      return res?.filters ?? [];
    },
  });
}

export function useReplaceFilters() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (filters: MailFilter[]) => {
      const res = await call<FilterSetOut>("Filter/set", { filters });
      return res?.filters ?? [];
    },
    onSuccess: (filters) => qc.setQueryData(FILTERS_QUERY_KEY, filters),
  });
}
