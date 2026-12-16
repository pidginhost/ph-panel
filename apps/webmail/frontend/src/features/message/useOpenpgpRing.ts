// Shared query for the mailbox's OpenPGP trust ring, so the sender badge
// and the signature check on the same message reuse one fetch.

import { useQuery } from "@tanstack/react-query";

import { useAuth } from "@/features/auth/authStore";
import { call } from "@/lib/rpc";
import type { OpenpgpRingListOut } from "@/lib/types";

export function useOpenpgpRing(enabled = true) {
  const ownerEmail = useAuth((state) => state.ownerEmail);
  return useQuery({
    enabled,
    queryKey: ["openpgp-ring", ownerEmail],
    queryFn: async () => {
      const res = await call<OpenpgpRingListOut>("Openpgp/ring/list");
      return res?.entries ?? [];
    },
    // The query client survives logout. Recheck trust when reopening mail.
    staleTime: 0,
    retry: false,
  });
}
