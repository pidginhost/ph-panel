import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  useQuery,
  useQueryClient,
  type QueryClient,
} from "@tanstack/react-query";
import { call, RpcError } from "@/lib/rpc";
import type { ThemeListOut, ThemeWire } from "@/lib/types";

// Theme runtime for the webmail SPA.
//
// Two orthogonal axes:
//   - Mode (`display.theme`): system / light / dark. Mirrors onto `<html>`
//     as the `light` / `dark` class so the token blocks in
//     `styles/index.css` (`:root` light / `.dark` dark) drive every
//     `bg-background`, `text-foreground`, etc. utility. `system` follows
//     `prefers-color-scheme`.
//   - Theme manifest (`display.theme_id`, Phase 8-B): an operator-supplied
//     palette from the `Theme/list` catalogue. The chosen manifest's
//     `light` values are injected onto `:root` and its `dark` values onto
//     `:root.dark` via a single managed <style> element, overriding the
//     built-in semantic aliases at runtime. An id absent from the
//     catalogue (operator removed the file) falls back to the built-in
//     palette, so a stale per-tenant choice never breaks rendering.
//
// Cross-tab sync uses BroadcastChannel: when a tab writes a pref it posts
// a message so other tabs invalidate their cache + re-resolve. A
// `storage` event fallback covers browsers (or test environments)
// without BroadcastChannel.
//
// Pre-React bootstrap (see `index.html`) sets the initial mode class from
// a localStorage cache so the very first paint is correct; we keep that
// cache in sync from the provider so subsequent loads do not flash the
// wrong palette while `Pref/get` is in flight.

export type ThemeMode = "system" | "light" | "dark";

export const THEME_MODES: readonly ThemeMode[] = ["system", "light", "dark"];

const PREF_KEY = "display.theme";
const THEME_ID_PREF_KEY = "display.theme_id";
const STORAGE_CACHE_KEY = "webmail.theme.cache";
const BROADCAST_CHANNEL = "webmail-prefs";
const BROADCAST_EVENT_PREF_CHANGED = "pref-changed";
const UNAUTHENTICATED_PROBLEM = "urn:phpanel:webmail:problem:unauthenticated";
const STYLE_ELEMENT_ID = "wm-theme-manifest";

// BUILTIN_THEME_ID is the sentinel for "no manifest, use the built-in
// palette". It is never a valid manifest id (ids are lowercased slugs),
// so it can never collide with an operator theme.
export const BUILTIN_THEME_ID = "";

export const THEME_PREF_QUERY_KEY = ["pref", PREF_KEY] as const;
export const THEME_ID_PREF_QUERY_KEY = ["pref", THEME_ID_PREF_KEY] as const;
export const THEME_CATALOGUE_QUERY_KEY = ["theme", "catalogue"] as const;

export function invalidateThemeQueries(queryClient: QueryClient): void {
  void queryClient.invalidateQueries({ queryKey: THEME_PREF_QUERY_KEY });
  void queryClient.invalidateQueries({ queryKey: THEME_ID_PREF_QUERY_KEY });
  void queryClient.invalidateQueries({ queryKey: THEME_CATALOGUE_QUERY_KEY });
}

export function clearThemeManifestQueries(queryClient: QueryClient): void {
  queryClient.setQueryData<string>(THEME_ID_PREF_QUERY_KEY, BUILTIN_THEME_ID);
  queryClient.setQueryData<ThemeWire[]>(THEME_CATALOGUE_QUERY_KEY, []);
}

interface PrefGetResponse {
  values?: Record<string, unknown>;
}

interface ThemeContextValue {
  mode: ThemeMode;
  resolvedMode: "light" | "dark";
  setMode: (mode: ThemeMode) => Promise<void>;
  themeId: string;
  setThemeId: (id: string) => Promise<void>;
  themes: ThemeWire[];
  ready: boolean;
}

const ThemeContext = createContext<ThemeContextValue | undefined>(undefined);

export function parseThemeMode(raw: unknown): ThemeMode | null {
  if (typeof raw !== "string") return null;
  let candidate: unknown;
  try {
    candidate = JSON.parse(raw);
  } catch {
    candidate = raw;
  }
  if (typeof candidate !== "string") return null;
  return (THEME_MODES as readonly string[]).includes(candidate)
    ? (candidate as ThemeMode)
    : null;
}

// parseThemeId unwraps the JSON-encoded `display.theme_id` pref. An
// unset / malformed value resolves to the built-in sentinel.
export function parseThemeId(raw: unknown): string {
  if (typeof raw !== "string") return BUILTIN_THEME_ID;
  let candidate: unknown;
  try {
    candidate = JSON.parse(raw);
  } catch {
    candidate = raw;
  }
  return typeof candidate === "string" ? candidate : BUILTIN_THEME_ID;
}

export function readCachedThemeMode(): ThemeMode {
  if (typeof window === "undefined") return "system";
  try {
    const raw = window.localStorage.getItem(STORAGE_CACHE_KEY);
    if (raw && (THEME_MODES as readonly string[]).includes(raw)) {
      return raw as ThemeMode;
    }
  } catch {
    // localStorage may throw in sandboxed iframes / private browsing
  }
  return "system";
}

function writeCachedThemeMode(mode: ThemeMode): void {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(STORAGE_CACHE_KEY, mode);
  } catch {
    // ignore
  }
}

function detectSystemMode(): "light" | "dark" {
  if (typeof window === "undefined" || !window.matchMedia) return "light";
  return window.matchMedia("(prefers-color-scheme: dark)").matches
    ? "dark"
    : "light";
}

export function resolveMode(
  mode: ThemeMode,
  systemMode: "light" | "dark",
): "light" | "dark" {
  return mode === "system" ? systemMode : mode;
}

function applyThemeClass(resolved: "light" | "dark"): void {
  if (typeof document === "undefined") return;
  const root = document.documentElement;
  root.classList.remove("light", "dark");
  root.classList.add(resolved);
  root.style.colorScheme = resolved;
}

// buildThemeCss renders a manifest into a CSS string targeting `:root`
// (light values) and `:root.dark` (dark values). Names + values were
// allowlist-validated server-side at load (see internal/theme), so they
// can be emitted verbatim into a single declaration block per side.
export function buildThemeCss(manifest: ThemeWire | null): string {
  if (!manifest) return "";
  const blocks: string[] = [];
  const lightBody = renderVars(manifest.light);
  const darkBody = renderVars(manifest.dark);
  if (lightBody) blocks.push(`:root {\n${lightBody}\n}`);
  if (darkBody) blocks.push(`:root.dark,\n.dark {\n${darkBody}\n}`);
  return blocks.join("\n");
}

function renderVars(vars: Record<string, string> | undefined): string {
  if (!vars) return "";
  return Object.entries(vars)
    .map(([name, value]) => `  ${name}: ${value};`)
    .join("\n");
}

function applyThemeManifest(manifest: ThemeWire | null): void {
  if (typeof document === "undefined") return;
  const css = buildThemeCss(manifest);
  let el = document.getElementById(STYLE_ELEMENT_ID) as HTMLStyleElement | null;
  if (!css) {
    if (el) el.remove();
    return;
  }
  if (!el) {
    el = document.createElement("style");
    el.id = STYLE_ELEMENT_ID;
    document.head.appendChild(el);
  }
  el.textContent = css;
}

function isUnauthenticated(err: unknown): boolean {
  return (
    err instanceof RpcError &&
    (err.method === "auth" ||
      err.status === 401 ||
      err.problemType === UNAUTHENTICATED_PROBLEM)
  );
}

async function fetchThemePref(): Promise<ThemeMode> {
  try {
    const res = await call<PrefGetResponse>("Pref/get", { keys: [PREF_KEY] });
    const raw = res?.values?.[PREF_KEY];
    return parseThemeMode(raw) ?? "system";
  } catch (err) {
    // Pre-login the SPA renders /login without a session; surfacing the auth
    // error would clutter the console without affecting the rendered theme.
    if (isUnauthenticated(err)) return "system";
    throw err;
  }
}

async function fetchThemeIdPref(): Promise<string> {
  try {
    const res = await call<PrefGetResponse>("Pref/get", {
      keys: [THEME_ID_PREF_KEY],
    });
    return parseThemeId(res?.values?.[THEME_ID_PREF_KEY]);
  } catch (err) {
    if (isUnauthenticated(err)) return BUILTIN_THEME_ID;
    throw err;
  }
}

async function fetchThemeCatalogue(): Promise<ThemeWire[]> {
  try {
    const res = await call<ThemeListOut>("Theme/list", {});
    return res?.themes ?? [];
  } catch (err) {
    if (isUnauthenticated(err)) return [];
    throw err;
  }
}

interface ThemeProviderProps {
  children: ReactNode;
}

export function ThemeProvider({ children }: ThemeProviderProps) {
  const queryClient = useQueryClient();
  const [systemMode, setSystemMode] = useState<"light" | "dark">(
    detectSystemMode,
  );

  const modeQuery = useQuery<ThemeMode>({
    queryKey: THEME_PREF_QUERY_KEY,
    queryFn: fetchThemePref,
    // The local cache is a first-paint hint only; always verify it with
    // Pref/get once the provider is mounted.
    initialData: readCachedThemeMode,
    initialDataUpdatedAt: 0,
    staleTime: 0,
  });
  const themeIdQuery = useQuery<string>({
    queryKey: THEME_ID_PREF_QUERY_KEY,
    queryFn: fetchThemeIdPref,
    staleTime: 0,
  });
  const catalogueQuery = useQuery<ThemeWire[]>({
    queryKey: THEME_CATALOGUE_QUERY_KEY,
    queryFn: fetchThemeCatalogue,
  });

  const mode: ThemeMode = modeQuery.data ?? "system";
  const storedThemeId = themeIdQuery.data ?? BUILTIN_THEME_ID;
  const themes = useMemo(
    () => catalogueQuery.data ?? [],
    [catalogueQuery.data],
  );
  const ready = !modeQuery.isLoading;
  const resolved = resolveMode(mode, systemMode);

  // The active manifest is the catalogue entry matching the chosen id.
  // A missing id (operator removed the theme) resolves to null -> the
  // injected style is cleared and the built-in palette shows.
  const activeManifest = useMemo(
    () => themes.find((t) => t.id === storedThemeId) ?? null,
    [themes, storedThemeId],
  );
  const themeId = activeManifest?.id ?? BUILTIN_THEME_ID;

  useEffect(() => {
    applyThemeClass(resolved);
  }, [resolved]);

  useEffect(() => {
    applyThemeManifest(activeManifest);
  }, [activeManifest]);

  useEffect(() => {
    writeCachedThemeMode(mode);
  }, [mode]);

  useEffect(() => {
    if (typeof window === "undefined" || !window.matchMedia) return undefined;
    const mq = window.matchMedia("(prefers-color-scheme: dark)");
    const handler = (e: MediaQueryListEvent) =>
      setSystemMode(e.matches ? "dark" : "light");
    if (typeof mq.addEventListener === "function") {
      mq.addEventListener("change", handler);
      return () => mq.removeEventListener("change", handler);
    }
    if (typeof mq.addListener === "function") {
      mq.addListener(handler);
      return () => mq.removeListener(handler);
    }
    return undefined;
  }, []);

  const channelRef = useRef<BroadcastChannel | null>(null);
  useEffect(() => {
    if (typeof window === "undefined") return undefined;
    let channel: BroadcastChannel | null = null;
    const BroadcastChannelCtor = window.BroadcastChannel;
    if (typeof BroadcastChannelCtor === "function") {
      try {
        channel = new BroadcastChannelCtor(BROADCAST_CHANNEL);
        channelRef.current = channel;
        channel.onmessage = (event) => {
          const data = event.data as
            | { type?: string; key?: string }
            | undefined;
          if (data?.type !== BROADCAST_EVENT_PREF_CHANGED) return;
          if (data.key === PREF_KEY) {
            void queryClient.invalidateQueries({
              queryKey: THEME_PREF_QUERY_KEY,
            });
          } else if (data.key === THEME_ID_PREF_KEY) {
            void queryClient.invalidateQueries({
              queryKey: THEME_ID_PREF_QUERY_KEY,
            });
          }
        };
      } catch {
        channel = null;
      }
    }
    const storageHandler = (event: StorageEvent) => {
      if (event.key !== STORAGE_CACHE_KEY || event.newValue === null) return;
      if ((THEME_MODES as readonly string[]).includes(event.newValue)) {
        queryClient.setQueryData<ThemeMode>(
          THEME_PREF_QUERY_KEY,
          event.newValue as ThemeMode,
        );
      }
    };
    window.addEventListener("storage", storageHandler);
    return () => {
      window.removeEventListener("storage", storageHandler);
      if (channel) {
        channel.close();
        channelRef.current = null;
      }
    };
  }, [queryClient]);

  const setMode = useCallback(
    async (next: ThemeMode) => {
      queryClient.setQueryData<ThemeMode>(THEME_PREF_QUERY_KEY, next);
      writeCachedThemeMode(next);
      try {
        await call("Pref/set", {
          values: { [PREF_KEY]: JSON.stringify(next) },
        });
      } catch (err) {
        // Refetch so the UI matches the server on persistence failure.
        void queryClient.invalidateQueries({ queryKey: THEME_PREF_QUERY_KEY });
        throw err;
      }
      channelRef.current?.postMessage({
        type: BROADCAST_EVENT_PREF_CHANGED,
        key: PREF_KEY,
      });
    },
    [queryClient],
  );

  const setThemeId = useCallback(
    async (next: string) => {
      queryClient.setQueryData<string>(THEME_ID_PREF_QUERY_KEY, next);
      try {
        await call("Pref/set", {
          values: { [THEME_ID_PREF_KEY]: JSON.stringify(next) },
        });
      } catch (err) {
        void queryClient.invalidateQueries({
          queryKey: THEME_ID_PREF_QUERY_KEY,
        });
        throw err;
      }
      channelRef.current?.postMessage({
        type: BROADCAST_EVENT_PREF_CHANGED,
        key: THEME_ID_PREF_KEY,
      });
    },
    [queryClient],
  );

  const value = useMemo<ThemeContextValue>(
    () => ({
      mode,
      resolvedMode: resolved,
      setMode,
      themeId,
      setThemeId,
      themes,
      ready,
    }),
    [mode, resolved, setMode, themeId, setThemeId, themes, ready],
  );

  return (
    <ThemeContext.Provider value={value}>{children}</ThemeContext.Provider>
  );
}

export function useTheme(): ThemeContextValue {
  const ctx = useContext(ThemeContext);
  if (!ctx) throw new Error("useTheme must be used within <ThemeProvider>");
  return ctx;
}
