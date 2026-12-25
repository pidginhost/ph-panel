// Logout screen. Drops the mailbox data held in this tab, fires
// `Session/logout` and moves on to /login. When the server did not end the
// session, the cookie still opens the mailbox, so the screen says that
// instead of showing a login form.
//
// React Router hooks (`useNavigate`) ship from the `react-router`
// package.

import { useCallback, useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "react-router";
import { call, RpcError } from "@/lib/rpc";
import { clearAccountState } from "./clearAccountState";

const UNAUTHENTICATED_PROBLEM = "urn:phpanel:webmail:problem:unauthenticated";

export default function Logout() {
  const nav = useNavigate();
  const queryClient = useQueryClient();
  const started = useRef(false);
  const [failed, setFailed] = useState(false);

  const signOut = useCallback(async () => {
    setFailed(false);
    clearAccountState(queryClient);
    try {
      await call("Session/logout");
    } catch (err) {
      const expired =
        err instanceof RpcError &&
        (err.status === 401 || err.problemType === UNAUTHENTICATED_PROBLEM);
      if (!expired) {
        setFailed(true);
        return;
      }
    }
    nav("/login", { replace: true });
  }, [nav, queryClient]);

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    void signOut();
  }, [signOut]);

  if (!failed) return <main className="p-6">Signing out…</main>;
  return (
    <main className="space-y-4 p-6">
      <p role="alert">
        Could not sign out. This browser may still have access to the mailbox.
      </p>
      <button
        type="button"
        onClick={() => void signOut()}
        className="rounded-md border border-border bg-card px-4 py-2 text-sm hover:bg-muted"
      >
        Try again
      </button>
    </main>
  );
}
