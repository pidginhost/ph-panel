// Display settings panel.
//
// Density reads/writes `display.density` directly via Pref/get + Pref/set and
// mirrors onto `document.body.dataset` so CSS can drive the visual change.
// Theme goes through the ThemeProvider (`src/app/theme.tsx`) so the
// `<html>` `light` / `dark` class flips immediately, the cache primes the
// next reload's first paint, and other tabs pick up the change via the
// `webmail-prefs` BroadcastChannel.

import { useEffect, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import {
  useTheme,
  THEME_MODES,
  BUILTIN_THEME_ID,
  type ThemeMode,
} from "@/app/theme";
import {
  applyDisplayDensity,
  DISPLAY_DENSITY_QUERY_KEY,
  parseDisplayDensity,
  type DisplayDensity,
} from "@/app/displayDensity";

interface PrefGetResponse {
  values?: Record<string, unknown>;
}

export function Display() {
  const theme = useTheme();
  const queryClient = useQueryClient();
  const [density, setDensity] = useState<DisplayDensity>("comfortable");
  const [loaded, setLoaded] = useState(false);
  const [themeError, setThemeError] = useState<string | null>(null);
  const [themeIdError, setThemeIdError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    call<PrefGetResponse>("Pref/get", { keys: ["display.density"] })
      .then((res) => {
        if (cancelled) return;
        const values = res?.values ?? {};
        setDensity(parseDisplayDensity(values["display.density"]));
        setLoaded(true);
      })
      .catch(() => {
        if (!cancelled) setLoaded(true);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    applyDisplayDensity(density);
  }, [density]);

  function saveDensity(next: DisplayDensity) {
    setDensity(next);
    queryClient.setQueryData<DisplayDensity>(DISPLAY_DENSITY_QUERY_KEY, next);
    void call("Pref/set", {
      values: { "display.density": JSON.stringify(next) },
    });
  }

  function saveTheme(next: ThemeMode) {
    setThemeError(null);
    void theme.setMode(next).catch((err: unknown) => {
      setThemeError(errorMessage(err, "Could not save theme"));
    });
  }

  function saveThemeId(next: string) {
    setThemeIdError(null);
    void theme.setThemeId(next).catch((err: unknown) => {
      setThemeIdError(errorMessage(err, "Could not save theme palette"));
    });
  }

  const themeReady = theme.ready;
  const themeMode = theme.mode;
  const themes = theme.themes;

  return (
    <section className="space-y-4">
      <h2 className="text-lg font-semibold">Display</h2>
      <fieldset className="space-y-3" disabled={!loaded}>
        <label className="block">
          <span className="text-sm">Density</span>
          <select
            value={density}
            onChange={(e) => saveDensity(e.target.value as DisplayDensity)}
            className="mt-1 block rounded border border-input bg-background px-2 py-1 text-foreground"
          >
            <option value="compact">Compact</option>
            <option value="comfortable">Comfortable</option>
            <option value="spacious">Spacious</option>
          </select>
        </label>
      </fieldset>
      <fieldset className="space-y-3" disabled={!themeReady}>
        <label className="block">
          <span className="text-sm">Theme</span>
          <select
            value={themeMode}
            onChange={(e) => saveTheme(e.target.value as ThemeMode)}
            className="mt-1 block rounded border border-input bg-background px-2 py-1 text-foreground"
          >
            <option value="system">Follow system</option>
            <option value="light">Light</option>
            <option value="dark">Dark</option>
          </select>
          <span className="mt-1 block text-xs text-muted-foreground">
            Current: {theme.resolvedMode}
            {themeMode === "system" ? " (from OS)" : ""}
          </span>
          {themeError && (
            <span
              role="alert"
              className="mt-1 block text-xs text-red-700 dark:text-red-400"
            >
              {themeError}
            </span>
          )}
        </label>
      </fieldset>
      {themes.length > 0 && (
        <fieldset className="space-y-3">
          <label className="block">
            <span className="text-sm">Palette</span>
            <select
              value={theme.themeId}
              onChange={(e) => saveThemeId(e.target.value)}
              className="mt-1 block rounded border border-input bg-background px-2 py-1 text-foreground"
            >
              <option value={BUILTIN_THEME_ID}>Built-in</option>
              {themes.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.label}
                </option>
              ))}
            </select>
            <span className="mt-1 block text-xs text-muted-foreground">
              Operator-provided colour palettes. Built-in keeps the default.
            </span>
            {themeIdError && (
              <span
                role="alert"
                className="mt-1 block text-xs text-red-700 dark:text-red-400"
              >
                {themeIdError}
              </span>
            )}
          </label>
        </fieldset>
      )}
      <p className="sr-only">
        Available theme modes: {THEME_MODES.join(", ")}.
      </p>
    </section>
  );
}

function errorMessage(err: unknown, fallback: string): string {
  return err instanceof Error && err.message ? err.message : fallback;
}
