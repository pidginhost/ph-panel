import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { launchAppWindow, parseAppURL } from "./launch-app";
import { apps as appsApi } from "./api/account";

vi.mock("./api/account", () => ({
  apps: { getSession: vi.fn() },
}));

const getSession = vi.mocked(appsApi.getSession);

// The launcher must never put the bootstrap JWT in a URL: the token
// rides in a hidden form POST body (query strings land in access
// logs, history, and Referer headers). These tests pin that contract
// for every caller (AppsPage, SimpleDashboardPage).
describe("launchAppWindow", () => {
  let openSpy: ReturnType<typeof vi.spyOn>;
  let submitSpy: ReturnType<typeof vi.spyOn>;
  let launchWin: {
    location: { href: string };
    opener: unknown;
    close: ReturnType<typeof vi.fn>;
  };

  beforeEach(() => {
    getSession.mockReset();
    launchWin = { location: { href: "about:blank" }, opener: window, close: vi.fn() };
    openSpy = vi.spyOn(window, "open").mockReturnValue(launchWin as unknown as Window);
    submitSpy = vi
      .spyOn(HTMLFormElement.prototype, "submit")
      .mockImplementation(() => {});
  });

  afterEach(() => {
    vi.restoreAllMocks();
    document.querySelectorAll("form").forEach((f) => f.remove());
  });

  it("form-POSTs the token to the app URL in a named window", async () => {
    getSession.mockResolvedValue({
      data: {
        token: "jwt-abc",
        app_url: "https://apps.example/file-manager",
        preferences: { theme: "dark", language: "ro", display_name: "Română" },
        credentials: {},
      },
    } as never);

    const result = await launchAppWindow("file-manager");

    expect(result.ok).toBe(true);
    expect(openSpy).toHaveBeenCalledWith("about:blank", "phpanel_app_file_manager");
    expect(launchWin.opener).toBeNull();
    const form = document.querySelector("form");
    expect(form).not.toBeNull();
    expect(form!.method.toLowerCase()).toBe("post");
    expect(form!.action).toBe("https://apps.example/file-manager");
    expect(form!.target).toBe("phpanel_app_file_manager");
    const tokenInput = form!.querySelector<HTMLInputElement>('input[name="token"]');
    expect(tokenInput?.type).toBe("hidden");
    expect(tokenInput?.value).toBe("jwt-abc");
    const prefsInput = form!.querySelector<HTMLInputElement>('input[name="prefs"]');
    expect(prefsInput?.value).toBe(JSON.stringify({ theme: "dark", language: "ro" }));
    expect(submitSpy).toHaveBeenCalledOnce();
  });

  it("navigates webmail directly without a token form", async () => {
    getSession.mockResolvedValue({
      data: { token: "unused", app_url: "https://apps.example/webmail", preferences: {}, credentials: {} },
    } as never);

    const result = await launchAppWindow("webmail");

    expect(result.ok).toBe(true);
    expect(launchWin.location.href).toBe("https://apps.example/webmail");
    expect(document.querySelector("form")).toBeNull();
    expect(submitSpy).not.toHaveBeenCalled();
  });

  it("reports a blocked popup without fetching a session", async () => {
    openSpy.mockReturnValue(null);

    const result = await launchAppWindow("file-manager");

    expect(result).toEqual({ ok: false, reason: "popup_blocked" });
    expect(getSession).not.toHaveBeenCalled();
  });

  it("closes the pre-opened window when the app has no URL", async () => {
    getSession.mockResolvedValue({
      data: { token: "jwt", app_url: "", preferences: {}, credentials: {} },
    } as never);

    const result = await launchAppWindow("file-manager");

    expect(result).toEqual({ ok: false, reason: "no_url" });
    expect(launchWin.close).toHaveBeenCalled();
  });

  it("rejects non-HTTP app URLs", async () => {
    getSession.mockResolvedValue({
      data: { token: "jwt", app_url: "javascript:alert(1)", preferences: {}, credentials: {} },
    } as never);

    const result = await launchAppWindow("file-manager");

    expect(result).toEqual({ ok: false, reason: "no_url" });
    expect(launchWin.close).toHaveBeenCalled();
    expect(submitSpy).not.toHaveBeenCalled();
  });

  it("rejects a plaintext app URL when the panel is HTTPS", () => {
    expect(
      parseAppURL("http://apps.example/file-manager", "https://panel.example/account"),
    ).toBeNull();
    expect(parseAppURL("http://localhost:5174", "http://localhost:5173/account")?.href).toBe(
      "http://localhost:5174/",
    );
  });

  it("resolves a relative app URL against the panel origin", () => {
    expect(parseAppURL("/file-manager", "https://panel.example/account")?.href).toBe(
      "https://panel.example/file-manager",
    );
    expect(parseAppURL("", "https://panel.example/account")).toBeNull();
  });

  it("does not submit a full-proxy launch without a token", async () => {
    getSession.mockResolvedValue({
      data: {
        token: "",
        app_url: "https://apps.example/file-manager",
        preferences: {},
        credentials: {},
      },
    } as never);

    const result = await launchAppWindow("file-manager");

    expect(result).toEqual({ ok: false, reason: "no_session" });
    expect(launchWin.close).toHaveBeenCalled();
    expect(submitSpy).not.toHaveBeenCalled();
  });

  it("closes the pre-opened window and reports errors", async () => {
    getSession.mockRejectedValue(new Error("boom"));

    const result = await launchAppWindow("file-manager");

    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.reason).toBe("error");
      expect(result.error).toBeInstanceOf(Error);
    }
    expect(launchWin.close).toHaveBeenCalled();
  });
});
