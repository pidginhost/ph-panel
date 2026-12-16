// Shared query for the mailbox's OpenPGP trust ring, so the sender badge
// and the signature check on the same message reuse one fetch.

import { useQuery } from "@tanstack/react-query";

import { call } from "@/lib/rpc";
import type { OpenpgpRingListOut } from "@/lib/types";

export function useOpenpgpRing(enabled = true) {
  return useQuery({
    enabled,
    queryKey: ["openpgp-ring"],
    queryFn: async () => {
      const res = await call<OpenpgpRingListOut>("Openpgp/ring/list");
      return res?.entries ?? [];
    },
    staleTime: 60_000,
    retry: false,
  });
}
