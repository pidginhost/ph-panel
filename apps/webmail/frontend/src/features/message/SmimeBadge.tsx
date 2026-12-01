// SmimeBadge renders the per-message S/MIME signature outcome.
//
// Phase 7-C4. Reads the signature_record row for (mailbox, uidvalidity,
// uid) via Signature/get. The badge shows one of six fixed status
// values when a record exists; absent records hide the badge entirely
// so unsigned messages do not produce a misleading "unsigned"
// indicator (verify-on-read runtime wiring is part of 7-F3 and may not
// have stamped a row yet).

import { useQuery } from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import type { SignatureGetOut, SignatureRecordWire } from "@/lib/types";

interface Props {
  mailbox: string;
  uidvalidity: number;
  uid: number;
}

interface BadgeShape {
  label: string;
  tone: "ok" | "warn" | "bad" | "neutral";
  title: string;
}

function badgeFor(rec: SignatureRecordWire): BadgeShape {
  switch (rec.status) {
    case "valid":
      return {
        label: "Signed",
        tone: "ok",
        title:
          "S/MIME signature verified" +
          (rec.signer_email ? ` (signed by ${rec.signer_email})` : ""),
      };
    case "invalid":
      return {
        label: "Invalid signature",
        tone: "bad",
        title: "S/MIME signature failed verification: " + rec.reason_code,
      };
    case "unknown_issuer":
      return {
        label: "Untrusted signer",
        tone: "warn",
        title: "Signer certificate chains to an unknown issuer",
      };
    case "expired":
      return {
        label: "Expired cert",
        tone: "warn",
        title: "Signer certificate has expired",
      };
    case "revoked":
      return {
        label: "Revoked cert",
        tone: "bad",
        title: "Signer certificate has been revoked",
      };
    case "unsupported":
      return {
        label: "Unsigned",
        tone: "neutral",
        title: "Message body is not S/MIME signed",
      };
    default:
      return {
        label: rec.status || "unknown",
        tone: "neutral",
        title: rec.reason_code || "",
      };
  }
}

export function SmimeBadge({ mailbox, uidvalidity, uid }: Props) {
  const enabled =
    typeof mailbox === "string" &&
    mailbox !== "" &&
    Number.isFinite(uidvalidity) &&
    uidvalidity > 0 &&
    Number.isFinite(uid) &&
    uid > 0;

  const q = useQuery({
    enabled,
    queryKey: ["signature", mailbox, uidvalidity, uid],
    queryFn: async () =>
      call<SignatureGetOut>("Signature/get", {
        mailbox,
        uidvalidity,
        uid,
      }),
    staleTime: 30_000,
    retry: false,
  });

  if (!enabled || q.isLoading || q.error) return null;
  if (!q.data?.found || !q.data.record) return null;

  const badge = badgeFor(q.data.record);
  const cls =
    badge.tone === "ok"
      ? "bg-emerald-100 text-emerald-900 dark:bg-emerald-900/40 dark:text-emerald-200"
      : badge.tone === "warn"
        ? "bg-amber-100 text-amber-900 dark:bg-amber-900/40 dark:text-amber-200"
        : badge.tone === "bad"
          ? "bg-red-100 text-red-900 dark:bg-red-900/40 dark:text-red-200"
          : "bg-muted text-muted-foreground";
  return (
    <span
      className={`inline-block rounded px-2 py-0.5 text-xs ${cls}`}
      title={badge.title}
    >
      {badge.label}
    </span>
  );
}
