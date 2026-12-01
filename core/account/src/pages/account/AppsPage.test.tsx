import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const { mockList, mockLaunch } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockLaunch: vi.fn(),
}));
vi.mock("../../lib/api/account", () => ({
  apps: { list: mockList },
}));
vi.mock("../../lib/launch-app", () => ({
  launchAppWindow: mockLaunch,
}));
vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { AppsPage } from "./AppsPage";

const fileManager = { app: "file-manager", enabled: true };

beforeEach(() => {
  vi.clearAllMocks();
  mockList.mockReset();
  mockLaunch.mockReset();
});

describe("AppsPage loading", () => {
  it("shows a failed load as an error with a retry, not as an account without apps", async () => {
    mockList.mockRejectedValueOnce(new Error(""));
    mockList.mockResolvedValueOnce({ data: [fileManager] });

    render(<AppsPage />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/could not load the apps/i);
    expect(screen.queryByText(/no apps are available/i)).not.toBeInTheDocument();

    await userEvent.click(within(alert).getByRole("button", { name: /retry/i }));

    expect(await screen.findByRole("button", { name: /file manager/i })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("does not claim the account has no apps while the list is still loading", async () => {
    let resolveList!: (value: { data: (typeof fileManager)[] }) => void;
    mockList.mockImplementation(() => new Promise((resolve) => {
      resolveList = resolve;
    }));

    render(<AppsPage />);

    expect(screen.queryByText(/no apps are available/i)).not.toBeInTheDocument();

    resolveList({ data: [] });

    expect(await screen.findByText(/no apps are available/i)).toBeInTheDocument();
  });
});

describe("AppsPage launch", () => {
  it("opens an app from the keyboard", async () => {
    mockList.mockResolvedValue({ data: [fileManager] });
    mockLaunch.mockResolvedValue({ ok: true });

    render(<AppsPage />);

    const tile = await screen.findByRole("button", { name: /file manager/i });
    await userEvent.tab();
    expect(tile).toHaveFocus();
    await userEvent.keyboard("{Enter}");

    await waitFor(() => expect(mockLaunch).toHaveBeenCalledWith("file-manager"));
  });

  it("does not open an app that is turned off", async () => {
    mockList.mockResolvedValue({ data: [{ app: "webmail", enabled: false }] });

    render(<AppsPage />);

    const tile = await screen.findByRole("button", { name: /webmail/i });
    expect(tile).toBeDisabled();
    await userEvent.click(tile);
    expect(mockLaunch).not.toHaveBeenCalled();
  });

  it("tells the user to allow pop-ups when the browser blocked the new tab", async () => {
    mockList.mockResolvedValue({ data: [fileManager] });
    mockLaunch.mockResolvedValue({ ok: false, reason: "popup_blocked" });

    render(<AppsPage />);

    await userEvent.click(await screen.findByRole("button", { name: /file manager/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(expect.stringMatching(/allow pop-ups/i)));
  });

  it("reports a launch that came back without a session", async () => {
    mockList.mockResolvedValue({ data: [fileManager] });
    mockLaunch.mockResolvedValue({ ok: false, reason: "no_session" });

    render(<AppsPage />);

    await userEvent.click(await screen.findByRole("button", { name: /file manager/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not open the app. Try again."));
  });

  it("never shows a bare error code when the launch is refused", async () => {
    mockList.mockResolvedValue({ data: [fileManager] });
    const refused = Object.assign(new Error("account_url_not_configured"), { code: "account_url_not_configured" });
    mockLaunch.mockResolvedValue({ ok: false, reason: "error", error: refused });

    render(<AppsPage />);

    await userEvent.click(await screen.findByRole("button", { name: /file manager/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not open the app. Try again."));
  });

  it("says an app without an address is unavailable and whom to contact", async () => {
    mockList.mockResolvedValue({ data: [fileManager] });
    mockLaunch.mockResolvedValue({ ok: false, reason: "no_url" });

    render(<AppsPage />);

    await userEvent.click(await screen.findByRole("button", { name: /file manager/i }));

    await waitFor(() =>
      expect(toast.error).toHaveBeenCalledWith(expect.stringMatching(/not available right now.*hosting provider/i)),
    );
  });
});

describe("AppsPage names", () => {
  it("colours the state of an app like the rest of the panel", async () => {
    mockList.mockResolvedValue({ data: [fileManager, { app: "webmail", enabled: false }] });

    render(<AppsPage />);

    expect(await screen.findByText("Enabled")).toHaveAttribute("data-variant", "default");
    expect(screen.getByText("Disabled")).toHaveAttribute("data-variant", "outline");
  });

  it("names each app in words, in the panel language", async () => {
    mockList.mockResolvedValue({
      data: [{ app: "db-manager", enabled: true }, { app: "dns-manager", enabled: false }, { app: "notes-app", enabled: true }],
    });
    await i18n.changeLanguage("ro");
    try {
      render(<AppsPage />);

      expect(await screen.findByRole("button", { name: /Manager de baze de date/ })).toBeEnabled();
      expect(screen.getByRole("heading", { level: 2, name: "Aplicații" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
      expect(screen.getByRole("button", { name: /Manager DNS.*Dezactivat/ })).toBeDisabled();
      // An app this build has no name for keeps its identifier.
      expect(screen.getByRole("button", { name: /notes app/ })).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
