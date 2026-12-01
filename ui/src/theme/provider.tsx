import {
  createContext,
  useContext,
  useEffect,
  useState,
  type ReactNode,
} from "react";
import type { ThemeTokens } from "./tokens";

export type ThemeMode = "light" | "dark" | "system";

const defaultStorageKey = "phpanel-theme-mode";

/** The theme this browser remembers, if it holds a valid one and allows storage. */
export function getStoredThemeMode(storageKey = defaultStorageKey): ThemeMode | undefined {
  if (typeof window === "undefined") return undefined;
  // Storage access throws when the browser blocks site data.
  try {
    const stored = localStorage.getItem(storageKey);
    if (stored === "light" || stored === "dark" || stored === "system") return stored;
  } catch {
    // Fall through: nothing remembered.
  }
  return undefined;
}

// The provider is the only code that applies a theme: the class on <html>,
// the system listener and the remembered value. Everything else asks for a
// mode through setThemeMode.
let requestedMode: ThemeMode | undefined;
const modeListeners = new Set<(mode: ThemeMode) => void>();

/** setThemeMode changes the theme from anywhere, including outside React. */
export function setThemeMode(mode: ThemeMode) {
  requestedMode = mode;
  modeListeners.forEach((apply) => apply(mode));
}

interface ThemeContextValue {
  mode: ThemeMode;
  setMode: (mode: ThemeMode) => void;
  resolvedMode: "light" | "dark";
}

const ThemeContext = createContext<ThemeContextValue | undefined>(undefined);

interface ThemeProviderProps {
  children: ReactNode;
  defaultMode?: ThemeMode;
  tokens?: Partial<ThemeTokens>;
  storageKey?: string;
}

export function ThemeProvider({
  children,
  defaultMode = "system",
  tokens,
  storageKey = defaultStorageKey,
}: ThemeProviderProps) {
  const [mode, setMode] = useState<ThemeMode>(
    () => requestedMode ?? getStoredThemeMode(storageKey) ?? defaultMode,
  );

  useEffect(() => {
    modeListeners.add(setMode);
    // A request made between the first render and this effect was not heard.
    if (requestedMode) setMode(requestedMode);
    return () => {
      modeListeners.delete(setMode);
    };
  }, []);

  const resolvedMode = useResolvedMode(mode);

  useEffect(() => {
    const root = document.documentElement;
    root.classList.remove("light", "dark");
    root.classList.add(resolvedMode);
  }, [resolvedMode]);

  useEffect(() => {
    if (!tokens) return;
    const root = document.documentElement;
    for (const [key, value] of Object.entries(tokens)) {
      if (value !== undefined) {
        root.style.setProperty(`--${key}`, value);
      }
    }
  }, [tokens]);

  useEffect(() => {
    try {
      localStorage.setItem(storageKey, mode);
    } catch {
      // The choice still applies, it is only not remembered.
    }
  }, [mode, storageKey]);

  return (
    <ThemeContext.Provider value={{ mode, setMode: setThemeMode, resolvedMode }}>
      {children}
    </ThemeContext.Provider>
  );
}

export function useTheme() {
  const context = useContext(ThemeContext);
  if (!context) throw new Error("useTheme must be used within ThemeProvider");
  return context;
}

function useResolvedMode(mode: ThemeMode): "light" | "dark" {
  const [systemMode, setSystemMode] = useState<"light" | "dark">(() => {
    if (typeof window === "undefined") return "light";
    return window.matchMedia("(prefers-color-scheme: dark)").matches
      ? "dark"
      : "light";
  });

  useEffect(() => {
    if (mode !== "system") return;
    const mq = window.matchMedia("(prefers-color-scheme: dark)");
    // The system may have changed while an explicit theme was in use.
    setSystemMode(mq.matches ? "dark" : "light");
    const handler = (e: MediaQueryListEvent) =>
      setSystemMode(e.matches ? "dark" : "light");
    mq.addEventListener("change", handler);
    return () => mq.removeEventListener("change", handler);
  }, [mode]);

  return mode === "system" ? systemMode : mode;
}
