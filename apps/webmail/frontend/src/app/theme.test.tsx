import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

vi.mock("@/lib/rpc", () => {
  class RpcError extends Error {
    method: string;
    detail: string;
    status?: number;
    problemType?: string;
    constructor(
      method: string,
      detail: string,
      opts: { status?: number; problemType?: string } = {},
    ) {
      super(`${method}: ${detail}`);
      this.method = method;
      this.detail = detail;
      this.status = opts.status;
      this.problemType = opts.problemType;
    }
  }
  const calls: Array<{ name: string; args: Record<string, unknown> }> = [];
  let prefValue: "system" | "light" | "dark" = "system";
  let themeIdValue = "";
  let catalogueValue: Array<{
    id: string;
    label: string;
    light?: Record<string, string>;
    dark?: Record<string, string>;
  }> = [];
  let getError: Error | null = null;
  let setError: Error | null = null;
  const call = vi.fn(
    async (name: string, args: Record<string, unknown> = {}) => {
      calls.push({ name, args });
      if (name === "Pref/get") {
        if (getError) throw getError;
        const keys = Array.isArray(args.keys) ? (args.keys as string[]) : [];
        if (keys.includes("display.theme")) {
          return { values: { "display.theme": JSON.stringify(prefValue) } };
        }
        if (keys.includes("display.theme_id")) {
          return {
            values: { "display.theme_id": JSON.stringify(themeIdValue) },
          };
        }
        return { values: {} };
      }
      if (name === "Pref/set") {
        if (setError) {
          const err = setError;
          setError = null;
          throw err;
        }
        const values = (args.values ?? {}) as Record<string, string>;
        if (values["display.theme"]) {
          try {
            prefValue = JSON.parse(values["display.theme"]);
          } catch {
            prefValue = "system";
          }
        }
        if (values["display.theme_id"] !== undefined) {
          try {
            themeIdValue = JSON.parse(values["display.theme_id"]);
          } catch {
            themeIdValue = "";
          }
        }
        return { ok: true };
      }
      if (name === "Theme/list") {
        return { themes: catalogueValue };
      }
      return {};
    },
  );
  const __reset = () => {
    calls.length = 0;
    prefValue = "system";
    themeIdValue = "";
    catalogueValue = [];
    getError = null;
    setError = null;
  };
  const __setPref = (next: "system" | "light" | "dark") => {
    prefValue = next;
  };
  const __setThemeId = (next: string) => {
    themeIdValue = next;
  };
  const __setCatalogue = (next: typeof catalogueValue) => {
    catalogueValue = next;
  };
  const __failGetAuth = () => {
    getError = new RpcError(
      "Pref/get",
      "request has no active webmail session",
      {
        status: 401,
        problemType: "urn:phpanel:webmail:problem:unauthenticated",
      },
    );
  };
  const __failSetOnce = () => {
    setError = new RpcError("Pref/set", "write failed");
  };
  return {
    call,
    RpcError,
    __calls: calls,
    __reset,
    __setPref,
    __setThemeId,
    __setCatalogue,
    __failGetAuth,
    __failSetOnce,
  };
});

import {
  BUILTIN_THEME_ID,
  buildThemeCss,
  parseThemeId,
  parseThemeMode,
  resolveMode,
  ThemeProvider,
  useTheme,
} from "./theme";

const matchers: Array<(e: MediaQueryListEvent) => void> = [];
let prefersDark = false;
const originalBroadcastChannel = globalThis.BroadcastChannel;

interface RpcMock {
  __calls: Array<{ name: string; args: Record<string, unknown> }>;
  __reset: () => void;
  __setPref: (next: "system" | "light" | "dark") => void;
  __setThemeId: (next: string) => void;
  __setCatalogue: (
    next: Array<{
      id: string;
      label: string;
      light?: Record<string, string>;
      dark?: Record<string, string>;
    }>,
  ) => void;
  __failGetAuth: () => void;
  __failSetOnce: () => void;
}

async function rpcMock(): Promise<RpcMock> {
  return (await import("@/lib/rpc")) as unknown as RpcMock;
}

function installBroadcastChannel(value: unknown) {
  Object.defineProperty(globalThis, "BroadcastChannel", {
    writable: true,
    configurable: true,
    value,
  });
  Object.defineProperty(window, "BroadcastChannel", {
    writable: true,
    configurable: true,
    value,
  });
}

function installLocalStorage() {
  const store = new Map<string, string>();
  Object.defineProperty(window, "localStorage", {
    writable: true,
    configurable: true,
    value: {
      getItem: (k: string) => (store.has(k) ? store.get(k)! : null),
      setItem: (k: string, v: string) => store.set(k, String(v)),
      removeItem: (k: string) => store.delete(k),
      clear: () => store.clear(),
      key: (i: number) => Array.from(store.keys())[i] ?? null,
      get length() {
        return store.size;
      },
    },
  });
}

function installMatchMedia() {
  Object.defineProperty(window, "matchMedia", {
    writable: true,
    configurable: true,
    value: (query: string) => ({
      matches: query.includes("dark") ? prefersDark : false,
      media: query,
      onchange: null,
      addEventListener: (_: string, fn: (e: MediaQueryListEvent) => void) => {
        matchers.push(fn);
      },
      removeEventListener: (
        _: string,
        fn: (e: MediaQueryListEvent) => void,
      ) => {
        const idx = matchers.indexOf(fn);
        if (idx >= 0) matchers.splice(idx, 1);
      },
      dispatchEvent: () => true,
      addListener: () => {},
      removeListener: () => {},
    }),
  });
}

function fireSystemTheme(dark: boolean) {
  prefersDark = dark;
  const ev = { matches: dark } as MediaQueryListEvent;
  for (const fn of matchers.slice()) {
    fn(ev);
  }
}

function Probe() {
  const t = useTheme();
  return (
    <div>
      <span data-testid="mode">{t.mode}</span>
      <span data-testid="resolved">{t.resolvedMode}</span>
      <span data-testid="theme-id">{t.themeId}</span>
      <span data-testid="ready">{String(t.ready)}</span>
      <button onClick={() => void t.setMode("dark").catch(() => undefined)}>
        set-dark
      </button>
      <button onClick={() => void t.setMode("light").catch(() => undefined)}>
        set-light
      </button>
      <button onClick={() => void t.setMode("system").catch(() => undefined)}>
        set-system
      </button>
    </div>
  );
}

function renderWithProvider() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <ThemeProvider>
        <Probe />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

beforeEach(async () => {
  installLocalStorage();
  installMatchMedia();
  installBroadcastChannel(undefined);
  prefersDark = false;
  matchers.length = 0;
  document.documentElement.classList.remove("light", "dark");
  document.documentElement.style.colorScheme = "";
  document.getElementById("wm-theme-manifest")?.remove();
  const rpc = await rpcMock();
  rpc.__reset();
});

afterEach(() => {
  matchers.length = 0;
  installBroadcastChannel(originalBroadcastChannel);
});

describe("parseThemeMode", () => {
  it("accepts JSON-encoded values", () => {
    expect(parseThemeMode(JSON.stringify("dark"))).toBe("dark");
    expect(parseThemeMode(JSON.stringify("light"))).toBe("light");
    expect(parseThemeMode(JSON.stringify("system"))).toBe("system");
  });
  it("accepts raw values", () => {
    expect(parseThemeMode("dark")).toBe("dark");
    expect(parseThemeMode("system")).toBe("system");
  });
  it("rejects unknown values", () => {
    expect(parseThemeMode("hot-pink")).toBeNull();
    expect(parseThemeMode(JSON.stringify("hot-pink"))).toBeNull();
    expect(parseThemeMode(123)).toBeNull();
    expect(parseThemeMode(undefined)).toBeNull();
  });
});

describe("parseThemeId", () => {
  it("accepts JSON-encoded and raw ids", () => {
    expect(parseThemeId(JSON.stringify("operator"))).toBe("operator");
    expect(parseThemeId("operator")).toBe("operator");
  });

  it("falls back to the built-in sentinel for malformed ids", () => {
    expect(parseThemeId(123)).toBe(BUILTIN_THEME_ID);
    expect(parseThemeId(JSON.stringify({ id: "operator" }))).toBe(
      BUILTIN_THEME_ID,
    );
  });
});

describe("resolveMode", () => {
  it("returns the explicit mode when not system", () => {
    expect(resolveMode("light", "dark")).toBe("light");
    expect(resolveMode("dark", "light")).toBe("dark");
  });
  it("falls back to the system mode for system", () => {
    expect(resolveMode("system", "dark")).toBe("dark");
    expect(resolveMode("system", "light")).toBe("light");
  });
});

describe("buildThemeCss", () => {
  it("renders only catalogue manifest vars", () => {
    expect(
      buildThemeCss({
        id: "operator",
        label: "Operator",
        light: { "--color-primary": "#123456" },
        dark: { "--color-background": "#000000" },
      }),
    ).toBe(
      [
        ":root {\n  --color-primary: #123456;\n}",
        ":root.dark,\n.dark {\n  --color-background: #000000;\n}",
      ].join("\n"),
    );
  });

  it("returns empty CSS for the built-in palette", () => {
    expect(buildThemeCss(null)).toBe("");
  });
});

describe("ThemeProvider", () => {
  it("applies the dark class when the pref is dark", async () => {
    const rpc = await rpcMock();
    rpc.__setPref("dark");
    renderWithProvider();
    await waitFor(() =>
      expect(document.documentElement.classList.contains("dark")).toBe(true),
    );
    expect(document.documentElement.style.colorScheme).toBe("dark");
  });

  it("uses localStorage only as a paint hint and overwrites it from Pref/get", async () => {
    const rpc = await rpcMock();
    rpc.__setPref("light");
    window.localStorage.setItem("webmail.theme.cache", "dark");
    renderWithProvider();
    await waitFor(() =>
      expect(rpc.__calls.some((c) => c.name === "Pref/get")).toBe(true),
    );
    await waitFor(() =>
      expect(document.documentElement.classList.contains("light")).toBe(true),
    );
    expect(window.localStorage.getItem("webmail.theme.cache")).toBe("light");
  });

  it("falls back to system mode when Pref/get is unauthenticated", async () => {
    const rpc = await rpcMock();
    rpc.__failGetAuth();
    window.localStorage.setItem("webmail.theme.cache", "dark");
    renderWithProvider();
    await waitFor(() =>
      expect(screen.getByTestId("mode").textContent).toBe("system"),
    );
    expect(document.documentElement.classList.contains("light")).toBe(true);
    expect(window.localStorage.getItem("webmail.theme.cache")).toBe("system");
  });

  it("follows prefers-color-scheme when the pref is system", async () => {
    prefersDark = true;
    renderWithProvider();
    await waitFor(() =>
      expect(screen.getByTestId("resolved").textContent).toBe("dark"),
    );
    expect(document.documentElement.classList.contains("dark")).toBe(true);
  });

  it("flips when prefers-color-scheme changes while in system mode", async () => {
    prefersDark = false;
    renderWithProvider();
    await waitFor(() =>
      expect(screen.getByTestId("resolved").textContent).toBe("light"),
    );
    act(() => fireSystemTheme(true));
    await waitFor(() =>
      expect(document.documentElement.classList.contains("dark")).toBe(true),
    );
  });

  it("writes Pref/set and primes the cache on setMode", async () => {
    renderWithProvider();
    const rpc = await rpcMock();
    await waitFor(() =>
      expect(rpc.__calls.some((c) => c.name === "Pref/get")).toBe(true),
    );
    const calls = rpc.__calls;
    calls.length = 0;
    await act(async () => {
      screen.getByText("set-dark").click();
    });
    await waitFor(() =>
      expect(window.localStorage.getItem("webmail.theme.cache")).toBe("dark"),
    );
    const set = calls.find((c) => c.name === "Pref/set");
    expect(set).toBeDefined();
    expect(
      (set!.args as { values: Record<string, string> }).values["display.theme"],
    ).toBe(JSON.stringify("dark"));
  });

  it("refetches the server value into memory and localStorage when Pref/set fails", async () => {
    const rpc = await rpcMock();
    rpc.__setPref("light");
    renderWithProvider();
    await waitFor(() =>
      expect(rpc.__calls.some((c) => c.name === "Pref/get")).toBe(true),
    );
    rpc.__calls.length = 0;
    rpc.__failSetOnce();
    await act(async () => {
      screen.getByText("set-dark").click();
    });
    await waitFor(() =>
      expect(rpc.__calls.some((c) => c.name === "Pref/get")).toBe(true),
    );
    await waitFor(() =>
      expect(screen.getByTestId("mode").textContent).toBe("light"),
    );
    expect(document.documentElement.classList.contains("light")).toBe(true);
    expect(window.localStorage.getItem("webmail.theme.cache")).toBe("light");
  });

  it("reacts to cross-tab storage events", async () => {
    const rpc = await rpcMock();
    rpc.__setPref("light");
    renderWithProvider();
    await waitFor(() =>
      expect(screen.getByTestId("mode").textContent).toBe("light"),
    );
    act(() => {
      window.dispatchEvent(
        new StorageEvent("storage", {
          key: "webmail.theme.cache",
          newValue: "dark",
        }),
      );
    });
    await waitFor(() =>
      expect(document.documentElement.classList.contains("dark")).toBe(true),
    );
  });

  it("invalidates Pref/get when a BroadcastChannel pref-change arrives", async () => {
    const rpc = await rpcMock();
    rpc.__setPref("light");
    const channels: Array<{
      name: string;
      onmessage: ((event: MessageEvent) => void) | null;
      close: () => void;
      closed: boolean;
    }> = [];
    class FakeBroadcastChannel {
      name: string;
      onmessage: ((event: MessageEvent) => void) | null = null;
      closed = false;
      constructor(name: string) {
        this.name = name;
        channels.push(this);
      }
      postMessage() {}
      close() {
        this.closed = true;
      }
    }
    installBroadcastChannel(FakeBroadcastChannel);
    const view = renderWithProvider();
    await waitFor(() =>
      expect(screen.getByTestId("mode").textContent).toBe("light"),
    );
    rpc.__calls.length = 0;
    rpc.__setPref("dark");
    act(() => {
      channels[0]?.onmessage?.({
        data: { type: "pref-changed", key: "display.theme" },
      } as MessageEvent);
    });
    await waitFor(() =>
      expect(rpc.__calls.some((c) => c.name === "Pref/get")).toBe(true),
    );
    await waitFor(() =>
      expect(document.documentElement.classList.contains("dark")).toBe(true),
    );
    view.unmount();
    expect(channels[0]?.closed).toBe(true);
  });

  it("applies the selected catalogue manifest", async () => {
    const rpc = await rpcMock();
    rpc.__setThemeId("operator");
    rpc.__setCatalogue([
      {
        id: "operator",
        label: "Operator",
        light: { "--color-primary": "#123456" },
        dark: { "--color-background": "#000000" },
      },
    ]);

    renderWithProvider();

    await waitFor(() =>
      expect(screen.getByTestId("theme-id").textContent).toBe("operator"),
    );
    const style = document.getElementById("wm-theme-manifest");
    expect(style?.textContent).toContain("--color-primary: #123456;");
    expect(style?.textContent).toContain("--color-background: #000000;");
  });

  it("clears injected CSS when the stored theme id is absent", async () => {
    const stale = document.createElement("style");
    stale.id = "wm-theme-manifest";
    stale.textContent = ":root { --color-primary: red; }";
    document.head.appendChild(stale);
    const rpc = await rpcMock();
    rpc.__setThemeId("removed");
    rpc.__setCatalogue([
      {
        id: "other",
        label: "Other",
        light: { "--color-primary": "#123456" },
      },
    ]);

    renderWithProvider();

    await waitFor(() =>
      expect(screen.getByTestId("theme-id").textContent).toBe(BUILTIN_THEME_ID),
    );
    expect(document.getElementById("wm-theme-manifest")).toBeNull();
  });
});
