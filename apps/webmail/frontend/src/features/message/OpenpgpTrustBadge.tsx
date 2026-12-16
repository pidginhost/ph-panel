// Per-sender OpenPGP key badge.
//
// Phase 7-D3. Renders alongside the message header when the sender's
// single From address matches a ring entry. It only says a key for that
// address is on file: From is not authenticated, so a spoofed message
// matches as well as a real one. Message authenticity comes from the
// signature check in PgpBody.

import { singleFromAddress } from "@/lib/openpgpCrypto";
import type { OpenpgpRingEntryWirePayload } from "@/lib/types";

import { useOpenpgpRing } from "./useOpenpgpRing";

interface Props {
  senderEmail: string;
}

export function OpenpgpTrustBadge({ senderEmail }: Props) {
  const enabled = senderEmail.trim() !== "";
  const q = useOpenpgpRing(enabled);

  if (!enabled || q.isLoading || q.error || !q.data) return null;
  const addr = singleFromAddress(senderEmail);
  if (!addr) return null;
  const match = q.data.find(
    (e: OpenpgpRingEntryWirePayload) =>
      e.recipient_email.toLowerCase() === addr,
  );
  if (!match) return null;

  let label = "PGP key on file";
  let tone: "neutral" | "warn" | "bad" = "neutral";
  if (match.revoked_at || match.trust_state === "revoked") {
    label = "PGP key revoked";
    tone = "bad";
  } else if (match.trust_state === "untrusted") {
    label = "PGP key untrusted";
    tone = "warn";
  }
  const cls =
    tone === "neutral"
      ? "bg-muted text-muted-foreground"
      : tone === "warn"
        ? "bg-amber-100 text-amber-900 dark:bg-amber-900/40 dark:text-amber-200"
        : "bg-red-100 text-red-900 dark:bg-red-900/40 dark:text-red-200";
  return (
    <span
      className={`inline-block rounded px-2 py-0.5 text-xs ${cls}`}
      title={`A PGP key for this address is in your keyring (fp ${match.fingerprint_hex}). This does not verify this message.`}
    >
      {label}
    </span>
  );
}
