import { useEffect, type ReactNode } from "react";
import {
  useQuery,
  type QueryClient,
} from "@tanstack/react-query";
import { call, RpcError } from "@/lib/rpc";

export type DisplayDensity = "compact" | "comfortable" | "spacious";

export const DISPLAY_DENSITIES: readonly DisplayDensity[] = [
  "compact",
  "comfortable",
  "spacious",
];

const PREF_KEY = "display.density";
const UNAUTHENTICATED_PROBLEM = "urn:phpanel:webmail:problem:unauthenticated";

export const DISPLAY_DENSITY_QUERY_KEY = ["pref", PREF_KEY] as const;

interface PrefGetResponse {
  values?: Record<string, unknown>;
}

export function parseDisplayDensity(raw: unknown): DisplayDensity {
  if (typeof raw !== "string") return "comfortable";
  let candidate: unknown;
  try {
    candidate = JSON.parse(raw);
  } catch {
    candidate = raw;
  }
  if (
    typeof candidate === "string" &&
    (DISPLAY_DENSITIES as readonly string[]).includes(candidate)
  ) {
    return candidate as DisplayDensity;
  }
  if ((DISPLAY_DENSITIES as readonly string[]).includes(raw)) {
    return raw as DisplayDensity;
  }
  return "comfortable";
}

export function applyDisplayDensity(density: DisplayDensity): void {
  if (typeof document === "undefined") return;
  document.body.dataset.density = density;
}

export function invalidateDisplayDensityQuery(queryClient: QueryClient): void {
  void queryClient.invalidateQueries({ queryKey: DISPLAY_DENSITY_QUERY_KEY });
}

export function clearDisplayDensityQuery(queryClient: QueryClient): void {
  queryClient.setQueryData<DisplayDensity>(
    DISPLAY_DENSITY_QUERY_KEY,
    "comfortable",
  );
  applyDisplayDensity("comfortable");
}

function isUnauthenticated(err: unknown): boolean {
  return (
    err instanceof RpcError &&
    (err.method === "auth" ||
      err.status === 401 ||
      err.problemType === UNAUTHENTICATED_PROBLEM)
  );
}

async function fetchDisplayDensity(): Promise<DisplayDensity> {
  try {
    const res = await call<PrefGetResponse>("Pref/get", { keys: [PREF_KEY] });
    return parseDisplayDensity(res?.values?.[PREF_KEY]);
  } catch (err) {
    if (isUnauthenticated(err)) return "comfortable";
    throw err;
  }
}

export function DisplayDensityProvider({
  children,
}: {
  children: ReactNode;
}) {
  const { data: density = "comfortable" } = useQuery<DisplayDensity>({
    queryKey: DISPLAY_DENSITY_QUERY_KEY,
    queryFn: fetchDisplayDensity,
  });

  useEffect(() => {
    applyDisplayDensity(density);
  }, [density]);

  return <>{children}</>;
}
