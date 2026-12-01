// First-run identity bootstrap.
//
// Email/send (and therefore compose + inline quick-reply) requires an
// identity_id; the server rejects uuid.Nil. A freshly provisioned
// mailbox has no identity row yet, which left replies + sends blocked
// with "Configure a sender identity". Until the Phase 8-G setup wizard
// owns onboarding, this hook seeds a sensible default the first time an
// authenticated session loads with an empty identity list:
//
//   from_email   = the session owner address (the only AllowedFrom value
//                  the server accepts for a Phase-1 mailbox)
//   display_name = the local-part of that address
//   is_default   = true
//
// It is idempotent in practice: it only creates when Identity/get comes
// back empty, and it runs at most once per mount via a ref latch. A
// cross-tab double-create is possible but harmless (one row wins the
// default); the Settings -> Identities panel remains the manual path.

import { useEffect, useRef } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import type { IdentityGetOut, IdentitySetOut, SessionMeOut } from "@/lib/types";
import { useAuth } from "./authStore";

export function useBootstrapIdentity(): void {
  const queryClient = useQueryClient();
  const ownerEmail = useAuth((s) => s.ownerEmail);
  const setOwnerEmail = useAuth((s) => s.setOwnerEmail);
  const attempted = useRef(false);

  // After a full reload the auth store starts empty (it is a UI hint, not
  // persisted). Rehydrate the owner address from Session/me so the
  // bootstrap below -- and the chrome's "signed in as" label -- have it.
  useEffect(() => {
    if (ownerEmail) return;
    let cancelled = false;
    call<SessionMeOut>("Session/me", {})
      .then((res) => {
        const email = res?.email;
        if (!cancelled && email) setOwnerEmail(email);
      })
      .catch(() => {
        // Unauthenticated / transient; the route loader handles redirects.
      });
    return () => {
      cancelled = true;
    };
  }, [ownerEmail, setOwnerEmail]);

  useEffect(() => {
    if (!ownerEmail || attempted.current) return;
    attempted.current = true;
    void (async () => {
      try {
        const body = await call<IdentityGetOut>("Identity/get", {});
        const list = body?.list ?? [];
        if (list.length > 0) return;
        const localPart = ownerEmail.split("@")[0] ?? ownerEmail;
        const result = await call<IdentitySetOut>("Identity/set", {
          create: {
            default: {
              display_name: localPart,
              from_email: ownerEmail,
              reply_to: "",
              signature_html: "",
              signature_text: "",
              is_default: true,
            },
          },
        });
        if (!result.created?.default) {
          throw new Error("default identity bootstrap failed");
        }
        void queryClient.invalidateQueries({ queryKey: ["identities"] });
      } catch {
        // Non-fatal: the user can still create an identity in Settings.
        // Allow a later mount to retry by clearing the latch.
        attempted.current = false;
      }
    })();
  }, [ownerEmail, queryClient]);
}
