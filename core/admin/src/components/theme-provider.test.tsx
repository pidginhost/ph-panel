/**
 * ThemeProvider tests.
 *
 * The provider wraps the whole app, so anything it throws while mounting is a
 * blank page. A browser that blocks site data throws on every storage access.
 */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen } from "@testing-library/react";
import { ThemeProvider, useTheme } from "@phpanel/ui/theme";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";
import { preferences } from "@phpanel/core-shared/lib/api/preferences";

vi.mock("@phpanel/core-shared/lib/api/preferences", () => ({
  preferences: { get: vi.fn().mockResolvedValue({ data: {} }), set: vi.fn().mockResolvedValue({}) },
}));

function Mode() {
  return <output>{useTheme().mode}</output>;
}

const realStorage = Object.getOwnPropertyDescriptor(globalThis, "localStorage");

function stubStorage(get: () => Partial<Storage>) {
  Object.defineProperty(globalThis, "localStorage", { configurable: true, get });
}

beforeEach(() => {
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
});

afterEach(() => {
  vi.unstubAllGlobals();
  if (realStorage) Object.defineProperty(globalThis, "localStorage", realStorage);
});

describe("ThemeProvider", () => {
  it("renders with the default theme when the browser blocks storage", () => {
    stubStorage(() => {
      throw new DOMException("The operation is insecure.", "SecurityError");
    });

    render(<ThemeProvider><Mode /></ThemeProvider>);

    expect(screen.getByRole("status")).toHaveTextContent("system");
  });

  it("ignores a stored value that is not a theme", () => {
    stubStorage(() => ({ getItem: () => "purple", setItem: () => {} }));

    render(<ThemeProvider><Mode /></ThemeProvider>);

    expect(screen.getByRole("status")).toHaveTextContent("system");
  });

  it("restores the stored theme", () => {
    stubStorage(() => ({ getItem: () => "dark", setItem: () => {} }));

    render(<ThemeProvider><Mode /></ThemeProvider>);

    expect(screen.getByRole("status")).toHaveTextContent("dark");
  });

  describe("with the Settings choice", () => {
    let systemDark = false;
    let systemListeners: Array<(event: { matches: boolean }) => void> = [];

    function systemTurns(dark: boolean) {
      systemDark = dark;
      act(() => systemListeners.forEach((listener) => listener({ matches: dark })));
    }

    beforeEach(() => {
      systemDark = false;
      systemListeners = [];
      vi.stubGlobal("matchMedia", () => ({
        get matches() {
          return systemDark;
        },
        addEventListener: (_: string, listener: (event: { matches: boolean }) => void) => {
          systemListeners.push(listener);
        },
        removeEventListener: (_: string, listener: (event: { matches: boolean }) => void) => {
          systemListeners = systemListeners.filter((l) => l !== listener);
        },
      }));
      localStorage.clear();
    });

    it("applies it through the one provider, which also remembers it", () => {
      render(<ThemeProvider><Mode /></ThemeProvider>);
      expect(document.documentElement).toHaveClass("light");

      act(() => usePreferencesStore.getState().setTheme("dark"));

      expect(screen.getByRole("status")).toHaveTextContent("dark");
      expect(document.documentElement).toHaveClass("dark");
      expect(document.documentElement).not.toHaveClass("light");
      expect(localStorage.getItem("phpanel-theme-mode")).toBe("dark");
      expect(usePreferencesStore.getState().theme).toBe("dark");
    });

    it("keeps an explicit choice when the system theme changes", () => {
      render(<ThemeProvider><Mode /></ThemeProvider>);
      act(() => usePreferencesStore.getState().setTheme("light"));

      systemTurns(true);

      expect(document.documentElement).toHaveClass("light");
    });

    it("follows the system right away after System is chosen", () => {
      localStorage.setItem("phpanel-theme-mode", "light");
      render(<ThemeProvider><Mode /></ThemeProvider>);
      systemDark = true;

      act(() => usePreferencesStore.getState().setTheme("system"));
      expect(document.documentElement).toHaveClass("dark");

      systemTurns(false);
      expect(document.documentElement).toHaveClass("light");
    });

    it("applies the theme saved on the server when preferences load", async () => {
      localStorage.setItem("phpanel-theme-mode", "light");
      render(<ThemeProvider><Mode /></ThemeProvider>);
      act(() => usePreferencesStore.getState().setTheme("light"));
      vi.mocked(preferences.get).mockResolvedValueOnce({ data: { theme: JSON.stringify("dark") } });

      await act(() => usePreferencesStore.getState().load());

      expect(screen.getByRole("status")).toHaveTextContent("dark");
      expect(document.documentElement).toHaveClass("dark");
      expect(localStorage.getItem("phpanel-theme-mode")).toBe("dark");
    });

    it("starts from a choice made before the provider mounted", () => {
      usePreferencesStore.getState().setTheme("dark");
      render(<ThemeProvider><Mode /></ThemeProvider>);
      expect(screen.getByRole("status")).toHaveTextContent("dark");
      expect(document.documentElement).toHaveClass("dark");
    });
  });
});
