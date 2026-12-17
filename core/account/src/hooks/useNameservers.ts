import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useEffect, useState } from "react";
import { nameservers } from "../lib/api/account";
import type { NameserversResponse } from "../lib/api/account";

// A failing poll backs off from 5 s to 60 s so a broken endpoint is not hit every 5 s.
export function pollDelay(failures: number): number {
  return Math.min(5000 * 2 ** failures, 60000);
}

// poll: false is for a caller that shows the nameserver names but no per-domain check status.
export function useNameservers({ poll = true }: { poll?: boolean } = {}) {
  const kind = useAccountKind();
  const [data, setData] = useState<NameserversResponse | null>(null);

  useEffect(() => {
    if (kind === "static") return;
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    let failures = 0;
    async function load() {
      try {
        const response = await nameservers.list();
        if (!active) return;
        const next = response.data ?? null;
        setData(next);
        failures = 0;
        if (!poll || !next?.configured || !next.domains.some((d) => d.stale)) return;
      } catch {
        // Keep the last result visible while a temporary read failure retries.
        failures += 1;
      }
      if (active) timer = setTimeout(() => void load(), pollDelay(failures));
    }
    void load();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [poll, kind]);

  return data;
}
