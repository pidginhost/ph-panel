// Per-sender OpenPGP trust badge.
//
// Phase 7-D3. Renders alongside the message header when the sender's
// email matches a ring entry the user has marked trusted/untrusted/
// revoked. The badge is informational; key lookups happen via
// Openpgp/ring/list which the SPA caches per session.

import { useQuery } from "@tanstack/react-query";

import { call } from "@/lib/rpc";
import type {
  OpenpgpRingEntryWirePayload,
  OpenpgpRingListOut,
} from "@/lib/types";

interface Props {
  senderEmail: string;
}

function senderAddress(raw: string): string {
  const lt = raw.lastIndexOf("<");
  const gt = raw.lastIndexOf(">");
  if (lt >= 0 && gt > lt) {
    return raw.slice(lt + 1, gt).trim().toLowerCase();
  }
  return raw.trim().toLowerCase();
}

export function OpenpgpTrustBadge({ senderEmail }: Props) {
  const enabled = senderEmail.trim() !== "";
  const q = useQuery({
    enabled,
    queryKey: ["openpgp-ring"],
    queryFn: async () => {
      const res = await call<OpenpgpRingListOut>("Openpgp/ring/list");
      return res?.entries ?? [];
    },
    staleTime: 60_000,
    retry: false,
  });

  if (!enabled || q.isLoading || q.error || !q.data) return null;
  const addr = senderAddress(senderEmail);
  const match = q.data.find(
    (e: OpenpgpRingEntryWirePayload) =>
      e.recipient_email.toLowerCase() === addr,
  );
  if (!match) return null;

  let label = "PGP key on file";
  let tone: "ok" | "warn" | "bad" = "ok";
  if (match.revoked_at) {
    label = "PGP key revoked";
    tone = "bad";
  } else if (match.trust_state === "trusted") {
    label = "PGP trusted";
    tone = "ok";
  } else if (match.trust_state === "untrusted") {
    label = "PGP untrusted";
    tone = "warn";
  } else if (match.trust_state === "revoked") {
    label = "PGP revoked";
    tone = "bad";
  }
  const cls =
    tone === "ok"
      ? "bg-emerald-100 text-emerald-900 dark:bg-emerald-900/40 dark:text-emerald-200"
      : tone === "warn"
        ? "bg-amber-100 text-amber-900 dark:bg-amber-900/40 dark:text-amber-200"
        : "bg-red-100 text-red-900 dark:bg-red-900/40 dark:text-red-200";
  return (
    <span
      className={`inline-block rounded px-2 py-0.5 text-xs ${cls}`}
      title={`fp ${match.fingerprint_hex}`}
    >
      {label}
    </span>
  );
}
