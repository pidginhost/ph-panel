// core/shared has no test runner, so the admin suite covers the shared
// preferences store.

import { waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

const prefsApi = vi.hoisted(() => ({ get: vi.fn(), set: vi.fn() }));
vi.mock("@phpanel/core-shared/lib/api/preferences", () => ({ preferences: prefsApi }));
const toast = vi.hoisted(() => ({ error: vi.fn() }));
vi.mock("sonner", () => ({ toast }));

import i18n from "@phpanel/core-shared/i18n";
import { ApiError } from "@phpanel/core-shared/lib/api/client";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import type { User } from "@phpanel/core-shared/lib/types";

function signIn(id: string) {
  useAuthStore.setState({ user: { id, username: id, role: "account" } as User, isAuthenticated: true });
}

function signOut() {
  useAuthStore.setState({ user: null, isAuthenticated: false });
}

const realStorage = Object.getOwnPropertyDescriptor(globalThis, "localStorage");

describe("preferences store", () => {
  afterEach(async () => {
    if (realStorage) Object.defineProperty(globalThis, "localStorage", realStorage);
    signOut();
    await i18n.changeLanguage("en");
    localStorage.clear();
    toast.error.mockClear();
    prefsApi.get.mockReset();
  });

  it("keeps <html lang> in step with the interface language", async () => {
    prefsApi.set.mockResolvedValue({});
    expect(document.documentElement.lang).toBe(i18n.language);

    usePreferencesStore.getState().setLanguage("ro");
    await waitFor(() => expect(document.documentElement.lang).toBe("ro"));

    prefsApi.get.mockResolvedValue({ data: { language: JSON.stringify("en"), theme: JSON.stringify("light") } });
    await usePreferencesStore.getState().load();
    await waitFor(() => expect(document.documentElement.lang).toBe("en"));
  });

  it("keeps the last applied theme when the saved preferences cannot be read", async () => {
    localStorage.setItem("phpanel-theme-mode", "dark");
    prefsApi.get.mockRejectedValue(new Error("forbidden"));
    await usePreferencesStore.getState().load();
    expect(usePreferencesStore.getState().theme).toBe("dark");
  });

  // The Settings picker only offers the languages the panel ships.
  it("falls back to English when the language is not one the panel ships", async () => {
    vi.spyOn(navigator, "language", "get").mockReturnValue("de-DE");
    prefsApi.get.mockResolvedValue({ data: { theme: JSON.stringify("light") } });
    await usePreferencesStore.getState().load();
    expect(usePreferencesStore.getState().language).toBe("en");

    prefsApi.get.mockResolvedValue({ data: { theme: JSON.stringify("light"), language: JSON.stringify("de") } });
    await usePreferencesStore.getState().load();
    expect(usePreferencesStore.getState().language).toBe("en");
    vi.restoreAllMocks();
  });

  // The login page and a panel that cannot reach the server start from this.
  it("remembers the language and interface mode in this browser", async () => {
    prefsApi.set.mockResolvedValue({});
    usePreferencesStore.getState().setLanguage("ro");
    usePreferencesStore.getState().setUiMode("simple");
    expect(localStorage.getItem("phpanel-language")).toBe("ro");

    usePreferencesStore.getState().reset();
    prefsApi.get.mockRejectedValue(new ApiError("Request failed (HTTP 502)", "", 502));
    await usePreferencesStore.getState().load();
    expect(usePreferencesStore.getState()).toMatchObject({ language: "ro", uiMode: "simple" });

    // A reload starts from the remembered language, before anyone signs in.
    vi.resetModules();
    const fresh = (await import("@phpanel/core-shared/i18n")).default;
    await fresh.changeLanguage("en");
    localStorage.setItem("phpanel-language", "ro");
    await import("@phpanel/core-shared/stores/preferences.store");
    expect(fresh.language).toBe("ro");
    expect(toast.error).not.toHaveBeenCalled();
  });

  it("says so when a preference could not be saved", async () => {
    prefsApi.set.mockRejectedValue(new ApiError("Request failed (HTTP 502)", "", 502));
    usePreferencesStore.getState().setTheme("dark");
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(
      "Could not save your preference. It may reset when you reload the page.",
    ));
  });

  // Every role saves on the server now, so a refusal is a failure like any other.
  it.each(["owner", "reseller"] as const)("saves the choices of a %s on the server", async (role) => {
    useAuthStore.setState({ user: { id: "u1", username: "u1", role } as User, isAuthenticated: true });
    prefsApi.set.mockRejectedValue(new ApiError("Forbidden", "forbidden", 403));
    usePreferencesStore.getState().setTheme("dark");
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(
      "Could not save your preference. It may reset when you reload the page.",
    ));

    prefsApi.set.mockResolvedValue({});
    usePreferencesStore.getState().setLanguage("ro");
    usePreferencesStore.getState().setUiMode("simple");
    expect(prefsApi.set).toHaveBeenCalledWith("phpanel", { language: JSON.stringify("ro") });
    expect(prefsApi.set).toHaveBeenCalledWith("phpanel", { ui_mode: JSON.stringify("simple") });
  });

  // A browser that blocks site data throws on every storage access.
  it("still applies a choice when the browser blocks storage", async () => {
    Object.defineProperty(globalThis, "localStorage", {
      configurable: true,
      get: () => {
        throw new DOMException("The operation is insecure.", "SecurityError");
      },
    });
    prefsApi.set.mockResolvedValue({});
    prefsApi.get.mockRejectedValue(new Error("forbidden"));
    // The panel starts in that browser: load the modules again, as a page load does.
    vi.resetModules();
    const fresh = (await import("@phpanel/core-shared/i18n")).default;
    const blocked = (await import("@phpanel/core-shared/stores/preferences.store")).usePreferencesStore;
    const store = blocked.getState();

    expect(() => store.setUiMode("simple")).not.toThrow();
    expect(() => store.setTheme("dark")).not.toThrow();
    expect(() => store.setLanguage("ro")).not.toThrow();
    await waitFor(() => expect(fresh.language).toBe("ro"));
    await expect(store.load()).resolves.toBeUndefined();
    expect(blocked.getState()).toMatchObject({ theme: "system", language: "ro", loaded: true });
  });

  it("asks the server once when two callers load at the same time", async () => {
    let answer!: (value: unknown) => void;
    prefsApi.get.mockReturnValue(new Promise((resolve) => { answer = resolve; }));

    const first = usePreferencesStore.getState().load();
    const second = usePreferencesStore.getState().load();
    expect(prefsApi.get).toHaveBeenCalledTimes(1);

    answer({ data: { ui_mode: JSON.stringify("simple") } });
    await Promise.all([first, second]);
    expect(usePreferencesStore.getState()).toMatchObject({ uiMode: "simple", loaded: true });

    // A later load asks again.
    prefsApi.get.mockResolvedValue({ data: { ui_mode: JSON.stringify("advanced") } });
    await usePreferencesStore.getState().load();
    expect(prefsApi.get).toHaveBeenCalledTimes(2);
    expect(usePreferencesStore.getState().uiMode).toBe("advanced");
  });

  it("forgets one user's preferences before the next one signs in", async () => {
    prefsApi.set.mockResolvedValue({});
    prefsApi.get.mockResolvedValue({ data: { ui_mode: JSON.stringify("simple") } });
    signIn("first");
    await waitFor(() => expect(usePreferencesStore.getState()).toMatchObject({ uiMode: "simple", loaded: true }));

    signOut();
    expect(usePreferencesStore.getState()).toMatchObject({ uiMode: "advanced", loaded: false });

    // The second user's own answer is still on its way: nothing of the first shows.
    let answer!: (value: unknown) => void;
    prefsApi.get.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    signIn("second");
    expect(usePreferencesStore.getState()).toMatchObject({ uiMode: "advanced", loaded: false });
    answer({ data: {} });
    await waitFor(() => expect(usePreferencesStore.getState().loaded).toBe(true));
  });

  it("drops an answer that arrives after its user signed out", async () => {
    let answerFirst!: (value: unknown) => void;
    prefsApi.get.mockReturnValueOnce(new Promise((resolve) => { answerFirst = resolve; }));
    signIn("first");
    await waitFor(() => expect(prefsApi.get).toHaveBeenCalledTimes(1));

    prefsApi.get.mockResolvedValue({ data: { ui_mode: JSON.stringify("advanced") } });
    signOut();
    signIn("second");
    await waitFor(() => expect(usePreferencesStore.getState().loaded).toBe(true));
    expect(prefsApi.get).toHaveBeenCalledTimes(2);

    answerFirst({ data: { ui_mode: JSON.stringify("simple") } });
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(usePreferencesStore.getState().uiMode).toBe("advanced");
  });

  it("drops a failure that arrives after its user signed out", async () => {
    let failFirst!: (reason: unknown) => void;
    prefsApi.get.mockReturnValueOnce(new Promise((_, reject) => { failFirst = reject; }));
    signIn("first");
    await waitFor(() => expect(prefsApi.get).toHaveBeenCalledTimes(1));

    // The second user's own answer is still on its way.
    prefsApi.get.mockReturnValue(new Promise(() => {}));
    signOut();
    signIn("second");
    expect(prefsApi.get).toHaveBeenCalledTimes(2);

    failFirst(new ApiError("Forbidden", "forbidden", 403));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(usePreferencesStore.getState().loaded).toBe(false);
  });

  it("uses the system theme when the saved theme is not one the panel knows", async () => {
    prefsApi.get.mockResolvedValue({ data: { theme: JSON.stringify("purple") } });
    await usePreferencesStore.getState().load();
    expect(usePreferencesStore.getState().theme).toBe("system");
  });

  // The copy in this browser is what a user gets while the server cannot be read.
  it("does not hand one user's remembered interface mode to another", async () => {
    prefsApi.set.mockResolvedValue({});
    prefsApi.get.mockRejectedValue(new ApiError("Request failed (HTTP 502)", "", 502));
    signIn("first");
    await waitFor(() => expect(usePreferencesStore.getState().loaded).toBe(true));
    usePreferencesStore.getState().setUiMode("advanced");

    signOut();
    signIn("second");
    await waitFor(() => expect(usePreferencesStore.getState().loaded).toBe(true));
    expect(usePreferencesStore.getState().uiMode).toBe("simple");

    signOut();
    signIn("first");
    await waitFor(() => expect(usePreferencesStore.getState().loaded).toBe(true));
    expect(usePreferencesStore.getState().uiMode).toBe("advanced");
  });
});
