// Logout screen. Fires `Session/logout` once on mount, clears the cached
// owner email in the auth store, and redirects back to /login regardless of
// the RPC outcome — if the session is already invalid we still want the
// user to land on the login form, not an indefinite spinner.
//
// React Router hooks (`useNavigate`) ship from the `react-router`
// package.

import { useEffect } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "react-router";
import { clearDisplayDensityQuery } from "@/app/displayDensity";
import { clearThemeManifestQueries } from "@/app/theme";
import { clearCollapsedFoldersQuery } from "@/features/inbox/collapsedFolders";
import { call } from "@/lib/rpc";
import { useAuth } from "./authStore";

export default function Logout() {
  const nav = useNavigate();
  const queryClient = useQueryClient();
  const setOwnerEmail = useAuth((s) => s.setOwnerEmail);

  useEffect(() => {
    let cancelled = false;
    call("Session/logout")
      .catch(() => {
        // Server-side teardown errors are non-actionable here; the user is
        // logging out either way. lib/rpc has already surfaced auth errors
        // via RpcError; we deliberately swallow to keep redirect deterministic.
      })
      .finally(() => {
        if (cancelled) return;
        setOwnerEmail(null);
        clearCollapsedFoldersQuery(queryClient);
        clearThemeManifestQueries(queryClient);
        clearDisplayDensityQuery(queryClient);
        nav("/login", { replace: true });
      });
    return () => {
      cancelled = true;
    };
  }, [nav, queryClient, setOwnerEmail]);

  return <main className="p-6">Signing out…</main>;
}
